package stack

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// ErrDockerMissing reports that the docker command cannot be found.
var ErrDockerMissing = errors.New("docker not found: install Docker Desktop or Docker Engine with the compose plugin")

// ExecDocker runs the docker command line, showing its progress on Output.
type ExecDocker struct {
	Output io.Writer
}

// Run executes docker with its output shown to the user.
func (docker ExecDocker) Run(ctx context.Context, arguments ...string) error {
	command := exec.CommandContext(ctx, "docker", arguments...) //nolint:gosec // fixed program; arguments are built by the CLI, never passed to a shell
	command.Stdout = docker.Output
	command.Stderr = docker.Output
	return explain(command.Run(), arguments)
}

// Capture executes docker and returns its standard output; errors still reach the user.
func (docker ExecDocker) Capture(ctx context.Context, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "docker", arguments...) //nolint:gosec // fixed program; arguments are built by the CLI, never passed to a shell
	command.Stderr = docker.Output
	output, err := command.Output()
	return output, explain(err, arguments)
}

func explain(err error, arguments []string) error {
	if errors.Is(err, exec.ErrNotFound) {
		return ErrDockerMissing
	}
	if err != nil {
		return fmt.Errorf("docker %s: %w", strings.Join(firstWords(arguments), " "), err)
	}
	return nil
}

// firstWords keeps the subcommand for messages, without the paths that follow the flags.
func firstWords(arguments []string) []string {
	for index, argument := range arguments {
		if argument == "up" || argument == "down" || argument == "ps" || argument == "exec" {
			return []string{"compose", arguments[index]}
		}
	}
	return arguments[:min(len(arguments), 1)]
}
