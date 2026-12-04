package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const brokenPipeExit = 128 + 13

type targetURLKey struct{}

func withTargetTracker(ctx context.Context, dst *string) context.Context {
	return context.WithValue(ctx, targetURLKey{}, dst)
}

func recordTargetURL(ctx context.Context, rawURL string) {
	if dst, ok := ctx.Value(targetURLKey{}).(*string); ok && dst != nil {
		*dst = rawURL
	}
}

func targetURLFrom(ctx context.Context) string {
	if dst, ok := ctx.Value(targetURLKey{}).(*string); ok && dst != nil {
		return *dst
	}
	return ""
}

func exactArgs(n int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != n {
			return usageError(tr("cli.exactArgs", vars{"count": n, "received": len(args)}))
		}
		return nil
	}
}

func rangeArgs(least int, most int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) < least || len(args) > most {
			return usageError(tr("cli.rangeArgs", vars{"least": least, "count": most, "received": len(args)}))
		}
		return nil
	}
}

func minArgs(least int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) < least {
			return usageError(tr("cli.minimumArgs", vars{"count": least, "received": len(args)}))
		}
		return nil
	}
}

func setMetavar(fs *pflag.FlagSet, name string, metavar string) {
	if f := fs.Lookup(name); f != nil {
		if f.Annotations == nil {
			f.Annotations = make(map[string][]string)
		}
		f.Annotations["metavar"] = []string{metavar}
	}
}

func stringFlag(fs *pflag.FlagSet, dst *string, name string, short string, metavar string, help string) {
	if short != "" {
		fs.StringVarP(dst, name, short, "", help)
	} else {
		fs.StringVar(dst, name, "", help)
	}
	if metavar != "" {
		setMetavar(fs, name, metavar)
	}
}

func formatUsage(cmd *cobra.Command) string {
	lines := []string{cmd.Short, ""}
	if cmd.HasSubCommands() {
		lines = append(lines,
			tr("cli.usage", vars{"usage": cmd.CommandPath() + " COMMAND"}),
			"",
			t("cli.commands"),
		)
		var rows [][]string
		for _, child := range cmd.Commands() {
			if child.Hidden {
				continue
			}
			rows = append(rows, []string{"  " + child.Use, child.Short})
		}
		lines = append(lines, strings.Split(columns(rows), "\n")...)
	} else {
		var useLine string
		if cmd.HasParent() {
			useLine = strings.TrimSpace(cmd.Parent().CommandPath() + " " + cmd.Use)
		} else {
			useLine = cmd.Use
		}
		lines = append(lines, tr("cli.usage", vars{"usage": strings.Join(strings.Fields(useLine), " ")}))
	}
	if cmd.Long != "" {
		lines = append(lines, "", cmd.Long)
	}

	var ordered []*pflag.Flag
	seen := make(map[string]int)
	addFlag := func(f *pflag.Flag) {
		if f == nil || f.Hidden || f.Name == "help" {
			return
		}
		if idx, exists := seen[f.Name]; exists {
			ordered[idx] = f
		} else {
			seen[f.Name] = len(ordered)
			ordered = append(ordered, f)
		}
	}
	var chain []*cobra.Command
	for cur := cmd; cur != nil; cur = cur.Parent() {
		chain = append([]*cobra.Command{cur}, chain...)
	}
	for _, item := range chain {
		item.PersistentFlags().VisitAll(addFlag)
		if item == cmd {
			item.Flags().VisitAll(addFlag)
		}
	}
	if helpFlag := cmd.Flags().Lookup("help"); helpFlag != nil {
		ordered = append(ordered, helpFlag)
	} else if helpFlag := cmd.InheritedFlags().Lookup("help"); helpFlag != nil {
		ordered = append(ordered, helpFlag)
	}

	lines = append(lines, "", t("cli.options"))
	optRows := make([][]string, len(ordered))
	for i, f := range ordered {
		left := "  "
		if f.Shorthand != "" {
			left += "-" + f.Shorthand + ", "
		}
		left += "--" + f.Name
		if mv := f.Annotations["metavar"]; len(mv) > 0 && mv[0] != "" {
			left += " " + mv[0]
		}
		optRows[i] = []string{left, f.Usage}
	}
	lines = append(lines, strings.Split(columns(optRows), "\n")...)
	return strings.Join(lines, "\n")
}

func configureCobraTree(cmd *cobra.Command) {
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.DisableFlagsInUseLine = true
	cmd.Flags().SortFlags = false
	cmd.PersistentFlags().SortFlags = false
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		msg := err.Error()
		if after, ok := strings.CutPrefix(msg, "unknown flag: "); ok {
			return usageError(tr("cli.unknownOption", vars{"option": after, "command": quoteJSON(c.CommandPath())}))
		}
		if after, ok := strings.CutPrefix(msg, "unknown shorthand flag: "); ok {
			if idx := strings.Index(after, " in -"); idx >= 0 {
				short := after[idx+4:]
				if len(short) >= 2 {
					return usageError(tr("cli.unknownOption", vars{"option": short[:2], "command": quoteJSON(c.CommandPath())}))
				}
			}
		}
		return usageError(msg)
	})
	if cmd.HasSubCommands() {
		cmd.Args = func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError(tr("cli.unknownCommand", vars{
					"name":   quoteJSON(args[0]),
					"parent": quoteJSON(c.CommandPath()),
				}))
			}
			return nil
		}
		cmd.RunE = func(c *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(os.Stdout, formatUsage(c))
			return err
		}
	}
	for _, child := range cmd.Commands() {
		configureCobraTree(child)
	}
}

func newRootCommand() *cobra.Command {
	cobra.EnableCommandSorting = false
	root := &cobra.Command{
		Use:               "swipt",
		Short:             t("commands.description"),
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	root.PersistentFlags().BoolP("help", "h", false, t("cli.help"))
	root.AddCommand(
		projectCommand(),
		deviceCommand(),
		swipletCommand(),
		replCommand(),
		driverCommand(),
		sideloadCommand(),
		versionCommand(),
	)
	root.SetHelpCommand(&cobra.Command{
		Use:    "help [command]",
		Hidden: true,
		RunE: func(c *cobra.Command, args []string) error {
			target, rest, err := c.Root().Find(args)
			if err != nil || target == nil {
				target = c.Root()
			}
			if len(rest) > 0 && target.HasSubCommands() {
				return usageError(tr("cli.unknownCommand", vars{
					"name":   quoteJSON(rest[0]),
					"parent": quoteJSON(target.CommandPath()),
				}))
			}
			_, writeErr := fmt.Fprintln(os.Stdout, formatUsage(target))
			return writeErr
		},
	})
	configureCobraTree(root)
	root.SetHelpFunc(func(c *cobra.Command, _ []string) {
		_, _ = fmt.Fprintln(os.Stdout, formatUsage(c))
	})
	return root
}

func printCLIError(err error, targetURL string, operation string) int {
	exit := 1
	message := err.Error()
	var usage usageError
	var rpc *rpcError
	switch {
	case errors.As(err, &usage):
		exit = 2
	case errors.As(err, &rpc):
		switch rpc.code {
		case codeUnavailable:
			exit = 5
			message = tr("cli.unreachable", vars{
				"url":     targetURL,
				"message": message,
			})
		case codeUnauthenticated:
			message = tr("cli.unauthenticated", vars{
				"message": message,
				"url":     withToken(targetURL, "TOKEN"),
			})
		case codeUnimplemented:
			message = tr("cli.unimplemented", vars{"url": targetURL})
		}
	}
	if operation != "" {
		message = operation + ": " + message
	}
	fmt.Fprintln(os.Stderr, tr("error", vars{"message": message}))
	if exit == 2 {
		fmt.Fprintln(os.Stderr, t("cli.helpHint"))
	}
	return exit
}

func Main() int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	stopSignal := context.AfterFunc(ctx, cancel)
	defer stopSignal()

	var targetURL string
	ctx = withTargetTracker(ctx, &targetURL)

	root := newRootCommand()
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	if errors.Is(err, syscall.EPIPE) {
		return brokenPipeExit
	}
	if _, ok := errors.AsType[falseResult](err); ok {
		return 1
	}
	var pa promptAborted
	if ctx.Err() != nil || errors.As(err, &pa) {
		return 130
	}
	if after, ok := strings.CutPrefix(err.Error(), `unknown command "`); ok {
		if name, _, cutOK := strings.Cut(after, `" for "`); cutOK {
			parent := strings.TrimSuffix(after[len(name)+len(`" for "`):], `"`)
			err = usageError(tr("cli.unknownCommand", vars{"name": quoteJSON(name), "parent": quoteJSON(parent)}))
		}
	}
	return printCLIError(err, targetURL, "")
}
