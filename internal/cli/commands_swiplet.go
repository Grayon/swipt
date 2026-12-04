package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/proto"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	goproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

func deploySwipletArchive(ctx context.Context, client *clientConnection, archive string) (*proto.DeploySwipletResponse, error) {
	data, err := os.ReadFile(archive)
	if err != nil {
		return nil, err
	}
	return invokeClientStream[proto.DeploySwipletResponse](ctx, client, "/swipt.SwipletService/DeploySwiplet", func(push func(goproto.Message) error) error {
		for offset := 0; offset < len(data) || offset == 0; offset += uploadChunkSize {
			end := min(offset+uploadChunkSize, len(data))
			if err := push(&proto.DeploySwipletRequest{Chunk: data[offset:end]}); err != nil {
				return err
			}
			if len(data) == 0 {
				break
			}
		}
		return nil
	})
}

func printDeployedSwiplet(resp *proto.DeploySwipletResponse, toStdout bool) {
	sw := resp.GetSwiplet()
	var msg string
	if resp.GetReplaced() {
		msg = tr("deploy.replaced", vars{"id": sw.GetId(), "version": sw.GetVersion()})
	} else {
		msg = tr("deploy.installed", vars{"id": sw.GetId(), "version": sw.GetVersion()})
	}
	if toStdout {
		fmt.Println(msg)
	} else {
		fmt.Fprintln(os.Stderr, msg)
	}
}

func marshalJSONString(value any, indent string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent("", indent)
	}
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func indentedSchema(schema *structpb.Struct) string {
	formatted, err := marshalJSONString(schema.AsMap(), "  ")
	if err != nil {
		return "{}"
	}
	return strings.ReplaceAll(formatted, "\n", "\n  ")
}

func watchSwipletServices(ctx context.Context, client *clientConnection, id string) error {
	return invokeServerStream[proto.WatchServicesResponse](ctx, client, "/swipt.SwipletService/WatchServices", &proto.WatchServicesRequest{
		SwipletId: id,
	}, func(resp *proto.WatchServicesResponse) error {
		fmt.Printf("%s: %s\n", resp.SwipletId, serviceText(resp.Service))
		return nil
	})
}

func swipletServiceToggleCommand(use string, short string, deviceFlag *string, enabled bool) *cobra.Command {
	var watch bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  exactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), *deviceFlag)
			if err != nil {
				return err
			}
			id := args[0]
			resp, err := invokeUnary[proto.SetServiceEnabledResponse](c.Context(), client, "/swipt.SwipletService/SetServiceEnabled", &proto.SetServiceEnabledRequest{
				SwipletId: id,
				Enabled:   enabled,
			})
			if err != nil {
				return err
			}
			if watch {
				return watchSwipletServices(c.Context(), client, id)
			}
			fmt.Printf("%s: %s\n", id, serviceText(resp.Service))
			return nil
		},
	}
	cmd.Flags().BoolVar(&watch, "watch", false, t("commands.swiplet.service.watchState"))
	return cmd
}

func swipletCommand() *cobra.Command {
	var device string
	cmd := &cobra.Command{
		Use:   "swiplet",
		Short: t("commands.swiplet.description"),
	}
	stringFlag(cmd.PersistentFlags(), &device, "device", "d", "NAME|URL", t("flags.device"))

	listCmd := &cobra.Command{
		Use:   "list",
		Short: t("commands.swiplet.list.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			resp, err := invokeUnary[proto.ListSwipletsResponse](c.Context(), client, "/swipt.SwipletService/ListSwiplets", &emptypb.Empty{})
			if err != nil {
				return err
			}
			rows := make([][]string, 0, 1+len(resp.Swiplets))
			rows = append(rows, []string{
				t("commands.swiplet.list.id"),
				t("commands.swiplet.list.title"),
				t("commands.swiplet.list.version"),
				t("commands.swiplet.list.actions"),
				t("commands.swiplet.list.service"),
				t("commands.swiplet.list.status"),
			})
			for _, sw := range resp.Swiplets {
				var svc, status string
				if sw.Service != nil {
					svc = serviceEnabledText(sw.Service.Enabled)
					status = serviceStatusText(sw.Service.Status)
					if sw.Service.Error != nil {
						status += ": " + sw.Service.Error.Name + ": " + sw.Service.Error.Message
					}
				}
				actionNames := common.Map(sw.Actions, func(a *proto.SwipletAction) string { return a.Name })
				rows = append(rows, []string{
					sw.Id,
					sw.Title,
					sw.Version,
					strings.Join(actionNames, ","),
					svc,
					status,
				})
			}
			fmt.Println(columns(rows))
			return nil
		},
	}

	showCmd := &cobra.Command{
		Use:   "show ID",
		Short: t("commands.swiplet.show.description"),
		Args:  exactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			resp, err := invokeUnary[proto.ListSwipletsResponse](c.Context(), client, "/swipt.SwipletService/ListSwiplets", &emptypb.Empty{})
			if err != nil {
				return err
			}
			id := args[0]
			sw := common.Find(resp.Swiplets, func(it *proto.Swiplet) bool { return it.Id == id })
			if sw == nil {
				return E.New(tr("commands.swiplet.show.notFound", vars{"id": quoteJSON(id)}))
			}
			fmt.Println(sw.Id, quoteJSON(sw.Title), sw.Version)
			if sw.Service != nil {
				fmt.Println(tr("commands.swiplet.show.service", vars{"status": serviceText(sw.Service)}))
			}
			for _, action := range sw.Actions {
				fmt.Println()
				fmt.Println(action.Name, quoteJSON(action.Title))
				if action.Description != "" {
					fmt.Printf("  %s\n", action.Description)
				}
				if action.InputSchema != nil {
					fmt.Printf("  %s\n", tr("commands.swiplet.show.input", vars{"schema": indentedSchema(action.InputSchema)}))
				}
				if action.OutputSchema != nil {
					fmt.Printf("  %s\n", tr("commands.swiplet.show.output", vars{"schema": indentedSchema(action.OutputSchema)}))
				}
			}
			return nil
		},
	}

	installCmd := &cobra.Command{
		Use:   "install ARCHIVE",
		Short: t("commands.swiplet.install.description"),
		Args:  exactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			archive := args[0]
			if _, err := os.Stat(archive); err != nil {
				return E.New(tr("commands.swiplet.install.notFound", vars{"path": archive}))
			}
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			resp, err := deploySwipletArchive(c.Context(), client, archive)
			if err != nil {
				return err
			}
			printDeployedSwiplet(resp, true)
			return nil
		},
	}

	removeCmd := &cobra.Command{
		Use:   "remove ID",
		Short: t("commands.swiplet.remove.description"),
		Args:  exactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			id := args[0]
			if _, err = invokeUnary[emptypb.Empty](c.Context(), client, "/swipt.SwipletService/RemoveSwiplet", &proto.RemoveSwipletRequest{
				SwipletId: id,
			}); err != nil {
				return err
			}
			fmt.Println(tr("commands.swiplet.remove.removed", vars{"name": id}))
			return nil
		},
	}

	var callInput string
	callCmd := &cobra.Command{
		Use:   "call ID ACTION",
		Short: t("commands.swiplet.call.description"),
		Args:  exactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			var inputValue *structpb.Value
			if c.Flags().Changed("input") && callInput != "" {
				var data []byte
				var readErr error
				switch {
				case callInput == "-":
					data, readErr = io.ReadAll(os.Stdin)
				case strings.HasPrefix(callInput, "@"):
					data, readErr = os.ReadFile(callInput[1:])
				default:
					data = []byte(callInput)
				}
				if readErr != nil {
					return E.Cause(readErr, "read --input")
				}
				var parsed structpb.Value
				if unmarshalErr := protojson.Unmarshal(data, &parsed); unmarshalErr != nil {
					return usageError(tr("commands.swiplet.call.invalidInput", vars{"error": unmarshalErr.Error()}))
				}
				inputValue = &parsed
			}
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			id, action := args[0], args[1]
			var result *proto.ActionResult
			err = invokeServerStream[proto.CallActionResponse](c.Context(), client, "/swipt.SwipletService/CallAction", &proto.CallActionRequest{
				SwipletId: id,
				Action:    action,
				Input:     inputValue,
			}, func(resp *proto.CallActionResponse) error {
				switch part := resp.Part.(type) {
				case *proto.CallActionResponse_Log:
					printLog(part.Log, false)
				case *proto.CallActionResponse_Value:
					line, encErr := marshalJSONString(part.Value.AsInterface(), "")
					if encErr != nil {
						return encErr
					}
					fmt.Println(line)
				case *proto.CallActionResponse_Result:
					result = part.Result
				}
				return nil
			})
			if err != nil {
				return err
			}
			if result == nil {
				return E.New("the server sent no result")
			}
			switch outcome := result.Outcome.(type) {
			case *proto.ActionResult_Output:
				formatted, encErr := marshalJSONString(outcome.Output.AsInterface(), "  ")
				if encErr != nil {
					return encErr
				}
				fmt.Println(formatted)
				return nil
			case *proto.ActionResult_Error:
				return printScriptError(outcome.Error)
			default:
				return E.New("the server sent no result")
			}
		},
	}
	stringFlag(callCmd.Flags(), &callInput, "input", "", "JSON", t("commands.swiplet.call.input"))

	serviceCmd := &cobra.Command{
		Use:   "service",
		Short: t("commands.swiplet.service.description"),
	}
	watchCmd := &cobra.Command{
		Use:   "watch [ID]",
		Short: t("commands.swiplet.service.watch.description"),
		Args:  rangeArgs(0, 1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), device)
			if err != nil {
				return err
			}
			id := ""
			if len(args) > 0 {
				id = args[0]
			}
			return watchSwipletServices(c.Context(), client, id)
		},
	}
	serviceCmd.AddCommand(
		swipletServiceToggleCommand("enable ID", t("commands.swiplet.service.enable.description"), &device, true),
		swipletServiceToggleCommand("disable ID", t("commands.swiplet.service.disable.description"), &device, false),
		watchCmd,
	)

	swipletData := func(args []string) dataTarget {
		id := args[0]
		return dataTarget{
			id: id,
			wholeDirectory: func(name string) string {
				return tr("commands.swiplet.dataDirectory", vars{"path": name, "swiplet": id})
			},
			subdirectory: func(name string) string { return tr("commands.swiplet.directory", vars{"path": name, "swiplet": id}) },
			args:         args[1:],
		}
	}

	cmd.AddCommand(listCmd, showCmd, installCmd, removeCmd, callCmd, serviceCmd, dataCommand(&device, "ID ", swipletData))
	return cmd
}
