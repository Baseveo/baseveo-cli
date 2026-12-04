// Command baseforge is the developer CLI for Baseforge projects.
package main

import (
	"fmt"
	"os"

	"github.com/marcforlacroix/baseforge-cli/internal/command"
)

// version is overwritten at release time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := command.Run(os.Args[1:], os.Stdout, version); err != nil {
		fmt.Fprintln(os.Stderr, "baseforge:", err)
		os.Exit(1)
	}
}
