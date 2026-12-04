package cli

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

func versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: t("commands.version.description"),
		Args:  exactArgs(0),
		Run: func(*cobra.Command, []string) {
			goVer := strings.TrimPrefix(runtime.Version(), "go")
			fmt.Printf("swipt %s go %s %s/%s\n", packageVersion(), goVer, runtime.GOOS, runtime.GOARCH)
		},
	}
}
