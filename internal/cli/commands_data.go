package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/proto"

	"github.com/spf13/cobra"
	goproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

const uploadChunkSize = 256 << 10

type dataTarget struct {
	id             string
	wholeDirectory func(string) string
	subdirectory   func(string) string
	args           []string
}

type resolveDataTarget func([]string) dataTarget

type fileSink struct {
	root  string
	files map[string]*os.File
	saved int
}

func newFileSink(root string) *fileSink {
	return &fileSink{
		root:  root,
		files: make(map[string]*os.File),
	}
}

func (s *fileSink) targetPath(name string) (string, error) {
	absRoot, err := filepath.Abs(s.root)
	if err != nil {
		return "", err
	}
	parts := append([]string{absRoot}, strings.Split(name, "/")...)
	target := filepath.Clean(filepath.Join(parts...))
	rel, err := filepath.Rel(absRoot, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", E.New("the server sent the path ", name, ", which leaves the output directory")
	}
	return target, nil
}

func (s *fileSink) begin(name string, directory bool) error {
	target, err := s.targetPath(name)
	if err != nil {
		return err
	}
	if directory {
		return os.MkdirAll(target, 0o755)
	}
	if err = os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if prev := s.files[name]; prev != nil {
		_ = prev.Close()
	}
	f, err := os.Create(target)
	if err != nil {
		return err
	}
	s.files[name] = f
	s.saved++
	return nil
}

func (s *fileSink) write(name string, offset int64, data []byte) error {
	f := s.files[name]
	if f == nil {
		return E.New("the server sent data for ", name, " before announcing it")
	}
	_, err := f.WriteAt(data, offset)
	return err
}

func (s *fileSink) close() {
	for _, f := range s.files {
		_ = f.Close()
	}
}

func dataCommand(deviceFlag *string, operand string, resolve resolveDataTarget) *cobra.Command {
	before := 0
	if operand != "" {
		before = 1
	}
	short := t("commands.data.swipletDescription")
	if operand == "" {
		short = t("commands.data.replDescription")
	}
	cmd := &cobra.Command{
		Use:   "data",
		Short: short,
	}

	var listRecursive bool
	listCmd := &cobra.Command{
		Use:   "list " + operand + "[PATH]",
		Short: t("commands.data.list.description"),
		Args:  rangeArgs(before, before+1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), *deviceFlag)
			if err != nil {
				return err
			}
			tgt := resolve(args)
			directory := ""
			if len(tgt.args) > 0 {
				directory = tgt.args[0]
			}
			resp, err := invokeUnary[proto.ListDataFilesResponse](c.Context(), client, "/swipt.SwipletService/ListDataFiles", &proto.ListDataFilesRequest{
				SwipletId: tgt.id,
				Path:      directory,
				Recursive: listRecursive,
			})
			if err != nil {
				return err
			}
			if len(resp.Files) == 0 {
				return nil
			}
			rows := make([][]string, len(resp.Files))
			for i, file := range resp.Files {
				sizeText := strconv.FormatInt(file.Size, 10)
				displayPath := file.Path
				if file.Directory {
					sizeText = "-"
					displayPath += "/"
				}
				rows[i] = []string{sizeText, dateTime(file.Modified), displayPath}
			}
			fmt.Println(columns(rows))
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listRecursive, "recursive", false, t("commands.data.list.recursive"))

	var readOutput string
	readCmd := &cobra.Command{
		Use:   "read " + operand + "PATH",
		Short: t("commands.data.read.description"),
		Args:  exactArgs(before + 1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), *deviceFlag)
			if err != nil {
				return err
			}
			tgt := resolve(args)
			given := tgt.args[0]
			requested := strings.Trim(path.Clean("/"+given), "/")
			printing := readOutput == "" || readOutput == "-"
			directoryErr := func() error {
				if requested == "" {
					return usageError(tgt.wholeDirectory(quoteJSON(given)))
				}
				return usageError(tgt.subdirectory(quoteJSON(requested)))
			}
			relativeTo := func(name string) string {
				if len(name) >= len(requested) {
					return strings.TrimPrefix(name[len(requested):], "/")
				}
				return strings.TrimPrefix(name, "/")
			}

			var sink *fileSink
			var single *proto.FileInfo
			var contents bytes.Buffer
			defer func() {
				if sink != nil {
					sink.close()
				}
			}()

			err = invokeServerStream[proto.ReadDataFileResponse](c.Context(), client, "/swipt.SwipletService/ReadDataFile", &proto.ReadDataFileRequest{
				SwipletId: tgt.id,
				Path:      given,
			}, func(resp *proto.ReadDataFileResponse) error {
				switch part := resp.Part.(type) {
				case *proto.ReadDataFileResponse_File:
					file := part.File
					if file.Path == requested && !file.Directory {
						single = file
						return nil
					}
					if sink == nil {
						if printing {
							return directoryErr()
						}
						sink = newFileSink(readOutput)
					}
					return sink.begin(relativeTo(file.Path), file.Directory)
				case *proto.ReadDataFileResponse_Chunk:
					chunk := part.Chunk
					if single != nil && chunk.Path == single.Path {
						_, _ = contents.Write(chunk.Data)
						return nil
					}
					if sink == nil {
						return E.New("the server sent data for ", chunk.Path, " before announcing it")
					}
					return sink.write(relativeTo(chunk.Path), chunk.Offset, chunk.Data)
				}
				return nil
			})
			if err != nil {
				return err
			}
			printSaved := func(dest string, count int) {
				fmt.Fprintln(os.Stderr, tr("commands.data.read.saved", vars{"count": count, "path": dest}))
			}
			if sink != nil {
				saved := sink.saved
				root := sink.root
				sink.close()
				sink = nil
				printSaved(root, saved)
				return nil
			}
			if single == nil {
				if printing {
					return directoryErr()
				}
				if err = os.MkdirAll(readOutput, 0o755); err != nil {
					return err
				}
				printSaved(readOutput, 0)
				return nil
			}
			data := contents.Bytes()
			if printing {
				printData(data)
				return nil
			}
			destination := readOutput
			if info, statErr := os.Stat(destination); statErr == nil && info.IsDir() {
				destination = filepath.Join(destination, path.Base(single.Path))
			}
			if err = os.WriteFile(destination, data, 0o644); err != nil {
				return err
			}
			printSaved(destination, 1)
			return nil
		},
	}
	stringFlag(readCmd.Flags(), &readOutput, "output", "", "PATH", t("commands.data.read.output"))

	writeCmd := &cobra.Command{
		Use:   "write " + operand + "PATH [FILE | -]",
		Short: t("commands.data.write.description"),
		Args:  rangeArgs(before+1, before+2),
		RunE: func(c *cobra.Command, args []string) error {
			tgt := resolve(args)
			name := tgt.args[0]
			var data []byte
			var err error
			if len(tgt.args) < 2 || tgt.args[1] == "-" {
				data, err = io.ReadAll(os.Stdin)
			} else {
				data, err = os.ReadFile(tgt.args[1])
			}
			if err != nil {
				return err
			}
			client, err := attachSession(c.Context(), *deviceFlag)
			if err != nil {
				return err
			}
			_, err = invokeClientStream[proto.WriteDataFileResponse](c.Context(), client, "/swipt.SwipletService/WriteDataFile", func(push func(goproto.Message) error) error {
				if err := push(&proto.WriteDataFileRequest{
					Part: &proto.WriteDataFileRequest_Header{
						Header: &proto.WriteDataFileHeader{
							SwipletId: tgt.id,
							Path:      name,
						},
					},
				}); err != nil {
					return err
				}
				for offset := 0; offset < len(data); offset += uploadChunkSize {
					end := min(offset+uploadChunkSize, len(data))
					if err := push(&proto.WriteDataFileRequest{
						Part: &proto.WriteDataFileRequest_Data{
							Data: data[offset:end],
						},
					}); err != nil {
						return err
					}
				}
				return nil
			})
			return err
		},
	}

	var removeRecursive bool
	removeCmd := &cobra.Command{
		Use:   "remove " + operand + "PATH",
		Short: t("commands.data.remove.description"),
		Args:  exactArgs(before + 1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), *deviceFlag)
			if err != nil {
				return err
			}
			tgt := resolve(args)
			_, err = invokeUnary[emptypb.Empty](c.Context(), client, "/swipt.SwipletService/RemoveDataFile", &proto.RemoveDataFileRequest{
				SwipletId: tgt.id,
				Path:      tgt.args[0],
				Recursive: removeRecursive,
			})
			return err
		},
	}
	removeCmd.Flags().BoolVar(&removeRecursive, "recursive", false, t("commands.data.remove.recursive"))

	clearCmd := &cobra.Command{
		Use:   strings.TrimRight("clear "+operand, " "),
		Short: t("commands.data.clear.description"),
		Args:  exactArgs(before),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), *deviceFlag)
			if err != nil {
				return err
			}
			tgt := resolve(args)
			resp, err := invokeUnary[proto.ListDataFilesResponse](c.Context(), client, "/swipt.SwipletService/ListDataFiles", &proto.ListDataFilesRequest{
				SwipletId: tgt.id,
			})
			if err != nil {
				return err
			}
			for _, file := range resp.Files {
				if _, err = invokeUnary[emptypb.Empty](c.Context(), client, "/swipt.SwipletService/RemoveDataFile", &proto.RemoveDataFileRequest{
					SwipletId: tgt.id,
					Path:      file.Path,
					Recursive: true,
				}); err != nil {
					return err
				}
			}
			return nil
		},
	}

	cmd.AddCommand(listCmd, readCmd, writeCmd, removeCmd, clearCmd)
	return cmd
}
