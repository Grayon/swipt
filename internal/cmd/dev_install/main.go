package main

import (
	"os"

	"github.com/swipt-automation/swipt/internal/cli"
)

func main() {
	os.Exit(cli.RunDevInstall(".", os.Args[1:]))
}
