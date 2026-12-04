// Command baseveo is the developer CLI for Baseveo projects.
package main

import (
	"fmt"
	"os"

	"github.com/baseveo/baseveo-cli/internal/command"
)

// version is overwritten at release time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := command.Run(os.Args[1:], os.Stdout, version); err != nil {
		fmt.Fprintln(os.Stderr, "baseveo:", err)
		os.Exit(1)
	}
}
