// Package command dispatches the baseforge CLI subcommands.
package command

import (
	"errors"
	"fmt"
	"io"
)

// ErrUnknownCommand is returned when the first argument names no known subcommand.
var ErrUnknownCommand = errors.New("unknown command")

const usage = `Usage: baseforge <command>

Commands:
  version   Print the CLI version
  help      Show this message
`

// Run executes the subcommand named by the first argument and writes its output to output.
func Run(arguments []string, output io.Writer, version string) error {
	if len(arguments) == 0 {
		return write(output, usage)
	}

	switch arguments[0] {
	case "help", "-h", "--help":
		return write(output, usage)
	case "version", "--version":
		return write(output, "baseforge "+version+"\n")
	default:
		return fmt.Errorf("%w %q, run \"baseforge help\"", ErrUnknownCommand, arguments[0])
	}
}

func write(output io.Writer, text string) error {
	if _, err := io.WriteString(output, text); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}
