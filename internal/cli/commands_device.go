package cli

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"

	"github.com/swipt-automation/swipt/internal/proto"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var durationPartPattern = regexp.MustCompile(`^(\d+(?:\.\d*)?|\.\d+)([^\d.]+)`)

var durationUnits = map[string]float64{
	"ns": 1e-6,
	"us": 1e-3,
	"µs": 1e-3,
	"ms": 1,
	"s":  1000,
	"m":  60_000,
	"h":  3_600_000,
}

func parseLogDuration(text string, hasText bool, option string) (float64, error) {
	if !hasText {
		return 0, nil
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil && n == 0 {
		return 0, nil
	}
	var total float64
	rest := text
	for rest != "" {
		match := durationPartPattern.FindStringSubmatch(rest)
		if match == nil {
			return 0, usageError(tr("commands.device.logs.invalidDuration", vars{
				"value":  quoteJSON(text),
				"option": option,
			}))
		}
		unit, ok := durationUnits[match[2]]
		if !ok {
			return 0, usageError(tr("commands.device.logs.invalidDuration", vars{
				"value":  quoteJSON(text),
				"option": option,
			}))
		}
		val, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			return 0, usageError(tr("commands.device.logs.invalidDuration", vars{
				"value":  quoteJSON(text),
				"option": option,
			}))
		}
		total += val * unit
		rest = rest[len(match[0]):]
	}
	return total, nil
}

func parseLogCount(text string, hasText bool, option string) (uint32, bool, error) {
	if !hasText {
		return 0, false, nil
	}
	if text == "" {
		return 0, false, usageError(tr("commands.device.logs.invalidNumber", vars{
			"value":  quoteJSON(text),
			"option": option,
		}))
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false, usageError(tr("commands.device.logs.invalidNumber", vars{
				"value":  quoteJSON(text),
				"option": option,
			}))
		}
	}
	val, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return 0, false, usageError(tr("commands.device.logs.invalidNumber", vars{
			"value":  quoteJSON(text),
			"option": option,
		}))
	}
	return uint32(val), true, nil
}

func deviceCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "device",
		Short: t("commands.device.description"),
	}

	var listsAll bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: t("commands.device.list.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			return listDevicesCommand(c.Context(), listsAll)
		},
	}
	listCmd.Flags().BoolVarP(&listsAll, "all", "a", false, t("commands.device.list.all"))

	addCmd := &cobra.Command{
		Use:   "add URL",
		Short: t("commands.device.add.description"),
		Args:  exactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return addDeviceCommand(c.Context(), args[0])
		},
	}

	removeCmd := &cobra.Command{
		Use:   "remove NAME",
		Short: t("commands.device.remove.description"),
		Args:  exactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return removeDeviceCommand(args[0])
		},
	}

	var stopDevice string
	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: t("commands.device.stop.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := attachSession(c.Context(), stopDevice)
			if err != nil {
				return err
			}
			if _, err = invokeUnary[emptypb.Empty](c.Context(), client, "/swipt.SystemService/Shutdown", &emptypb.Empty{}); err != nil {
				return err
			}
			fmt.Println(t("commands.device.stop.stopped"))
			return nil
		},
	}
	stringFlag(stopCmd.Flags(), &stopDevice, "device", "d", "NAME|URL", t("flags.device"))

	var (
		logsDevice  string
		logsFollow  bool
		logsTail    string
		logsSince   string
		logsLevel   string
		logsSwiplet string
	)
	logsCmd := &cobra.Command{
		Use:   "logs",
		Short: t("commands.device.logs.description"),
		Args:  exactArgs(0),
		RunE: func(c *cobra.Command, _ []string) error {
			tail, hasTailCount, err := parseLogCount(logsTail, c.Flags().Changed("tail"), "--tail")
			if err != nil {
				return err
			}
			sinceMs, err := parseLogDuration(logsSince, c.Flags().Changed("since"), "--since")
			if err != nil {
				return err
			}
			levelStr := logsLevel
			if !c.Flags().Changed("level") {
				levelStr = "info"
			}
			var level proto.LogLevel
			switch levelStr {
			case "error":
				level = proto.LogLevel_LOG_LEVEL_ERROR
			case "warn":
				level = proto.LogLevel_LOG_LEVEL_WARN
			case "info":
				level = proto.LogLevel_LOG_LEVEL_INFO
			case "debug":
				level = proto.LogLevel_LOG_LEVEL_DEBUG
			default:
				return usageError(t("commands.device.logs.invalidLevel"))
			}
			if !hasTailCount {
				if sinceMs > 0 {
					tail = math.MaxUint32
				} else {
					tail = 100
				}
			}
			var since *timestamppb.Timestamp
			if sinceMs > 0 {
				since = timestamppb.New(time.Now().Add(-time.Duration(sinceMs * float64(time.Millisecond))))
			}
			client, err := attachSession(c.Context(), logsDevice)
			if err != nil {
				return err
			}
			return invokeServerStream[proto.ReadLogsResponse](c.Context(), client, "/swipt.LogService/ReadLogs", &proto.ReadLogsRequest{
				Follow:    logsFollow,
				Tail:      tail,
				SwipletId: logsSwiplet,
				Level:     level,
				Since:     since,
			}, func(resp *proto.ReadLogsResponse) error {
				printLog(resp.Entry, true)
				return nil
			})
		},
	}
	stringFlag(logsCmd.Flags(), &logsDevice, "device", "d", "NAME|URL", t("flags.device"))
	logsCmd.Flags().BoolVar(&logsFollow, "follow", false, t("commands.device.logs.follow"))
	stringFlag(logsCmd.Flags(), &logsTail, "tail", "", "COUNT", t("commands.device.logs.count"))
	stringFlag(logsCmd.Flags(), &logsSince, "since", "", "DURATION", t("commands.device.logs.since"))
	stringFlag(logsCmd.Flags(), &logsLevel, "level", "", "LEVEL", t("commands.device.logs.level"))
	stringFlag(logsCmd.Flags(), &logsSwiplet, "swiplet", "", "ID", t("commands.device.logs.swiplet"))

	var jitDevice string
	jitCmd := &cobra.Command{
		Use:   "jit BUNDLE_ID",
		Short: t("commands.device.jit.description"),
		Args:  exactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := attachSession(c.Context(), jitDevice)
			if err != nil {
				return err
			}
			bundleID := args[0]
			if _, err = invokeUnary[emptypb.Empty](c.Context(), client, "/swipt.DeviceService/EnableJIT", &proto.EnableJITRequest{BundleId: bundleID}); err != nil {
				return err
			}
			fmt.Println(tr("commands.device.jit.enabled", vars{"bundleId": bundleID}))
			return nil
		},
	}
	stringFlag(jitCmd.Flags(), &jitDevice, "device", "d", "NAME|URL", t("flags.device"))

	cmd.AddCommand(listCmd, addCmd, removeCmd, stopCmd, logsCmd, jitCmd)
	return cmd
}
