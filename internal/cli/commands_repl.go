package cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/swipt-automation/swipt/internal/proto"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/emptypb"
)

func isRegularFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Mode().IsRegular()
}

type replScript struct {
	code    string
	args    []string
	program bool
	file    string
}

func readREPLScript(args []string) (replScript, error) {
	if len(args) == 0 || args[0] == "-" {
		var scriptArgs []string
		if len(args) > 1 {
			scriptArgs = args[1:]
		}
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return replScript{}, err
		}
		return replScript{
			code:    string(data),
			args:    scriptArgs,
			program: true,
			file:    "[stdin]",
		}, nil
	}
	first := args[0]
	rest := args[1:]
	if isRegularFile(first) {
		data, err := os.ReadFile(first)
		if err != nil {
			return replScript{}, err
		}
		return replScript{
			code:    string(data),
			args:    rest,
			program: true,
			file:    first,
		}, nil
	}
	if len(rest) > 0 {
		return replScript{}, usageError(tr("commands.repl.run.extraArguments", vars{
			"argument": quoteJSON(first),
		}))
	}
	return replScript{
		code:    first,
		args:    nil,
		program: false,
		file:    "[eval]",
	}, nil
}

type imageSink struct {
	output    string
	directory string
}

func (s *imageSink) save(data []byte) (string, error) {
	if s.directory == "" {
		if s.output != "" {
			abs, err := filepath.Abs(s.output)
			if err != nil {
				return "", err
			}
			if err = os.MkdirAll(abs, 0o755); err != nil {
				return "", err
			}
			s.directory = abs
		} else {
			dir, err := os.MkdirTemp("", "swipt-repl-")
			if err != nil {
				return "", err
			}
			s.directory = dir
		}
	}
	var rnd [5]byte
	_, _ = rand.Read(rnd[:])
	name := filepath.Join(s.directory, "image-"+hex.EncodeToString(rnd[:])+".png")
	if err := os.WriteFile(name, data, 0o644); err != nil {
		return "", err
	}
	return name, nil
}

func replCommand() *cobra.Command {
	var device string
	cmd := &cobra.Command{
		Use:   "repl",
		Short: t("commands.repl.description"),
	}
	stringFlag(cmd.PersistentFlags(), &device, "device", "d", "NAME|URL", t("flags.device"))

	var runOutput string
	runCmd := &cobra.Command{
		Use:   "run [CODE | FILE [ARG...] | - [ARG...]]",
		Short: t("commands.repl.run.description"),
		Long:  strings.Join([]string{t("commands.repl.run.arguments"), t("commands.repl.run.details")}, "\n"),
		Args:  minArgs(0),
		RunE: func(c *cobra.Command, args []string) error {
			script, err := readREPLScript(args)
			if err != nil {
				return err
			}
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			images := &imageSink{output: runOutput}
			var failure *proto.ScriptError
			err = invokeServerStream[proto.ExecuteResponse](c.Context(), client, "/swipt.REPLService/Execute", &proto.ExecuteRequest{
				Code:    script.code,
				Args:    script.args,
				Program: script.program,
			}, func(resp *proto.ExecuteResponse) error {
				switch part := resp.Part.(type) {
				case *proto.ExecuteResponse_Console:
					out := part.Console
					if out.Level == proto.LogLevel_LOG_LEVEL_ERROR || out.Level == proto.LogLevel_LOG_LEVEL_WARN {
						fmt.Fprintln(os.Stderr, out.Text)
					} else {
						fmt.Println(out.Text)
					}
				case *proto.ExecuteResponse_Value:
					fmt.Println(part.Value.Text)
				case *proto.ExecuteResponse_Image:
					savedPath, saveErr := images.save(part.Image)
					if saveErr != nil {
						return saveErr
					}
					fmt.Printf("[image: %s]\n", savedPath)
				case *proto.ExecuteResponse_Error:
					failure = part.Error
				}
				return nil
			})
			if err != nil {
				return err
			}
			if failure != nil {
				rewritten := &proto.ScriptError{
					Name:    failure.Name,
					Message: failure.Message,
					Stack:   make([]*proto.StackFrame, len(failure.Stack)),
				}
				for i, frame := range failure.Stack {
					file := frame.File
					if file == "input.js" {
						file = script.file
					}
					rewritten.Stack[i] = &proto.StackFrame{
						Function: frame.Function,
						File:     file,
						Line:     frame.Line,
						Column:   frame.Column,
					}
				}
				return printScriptError(rewritten)
			}
			return nil
		},
	}
	stringFlag(runCmd.Flags(), &runOutput, "output", "", "DIRECTORY", t("commands.repl.run.images"))
	runCmd.Flags().SetInterspersed(false)

	resetCmd := &cobra.Command{
		Use:   "reset",
		Short: t("commands.repl.reset.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			_, err = invokeUnary[emptypb.Empty](c.Context(), client, "/swipt.REPLService/Reset", &emptypb.Empty{})
			return err
		},
	}

	apiCmd := &cobra.Command{
		Use:   "api",
		Short: t("commands.repl.api.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			resp, err := invokeUnary[proto.GetDeclarationsResponse](c.Context(), client, "/swipt.REPLService/GetDeclarations", &emptypb.Empty{})
			if err != nil {
				return err
			}
			printData([]byte(resp.Typescript))
			return nil
		},
	}

	replData := func(args []string) dataTarget {
		return dataTarget{
			id:             "@repl",
			wholeDirectory: func(name string) string { return tr("commands.repl.dataDirectory", vars{"path": name}) },
			subdirectory:   func(name string) string { return tr("commands.repl.directory", vars{"path": name}) },
			args:           args,
		}
	}

	cmd.AddCommand(runCmd, resetCmd, apiCmd, dataCommand(&device, "", replData))
	return cmd
}
