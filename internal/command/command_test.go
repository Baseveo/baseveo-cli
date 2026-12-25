package command_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/command"
)

func run(arguments ...string) (string, error) {
	var output bytes.Buffer
	err := command.Run(context.Background(), command.Environment{
		Version:          "1.2.3",
		Stdin:            strings.NewReader(""),
		Stdout:           &output,
		Stderr:           &output,
		Now:              func() time.Time { return time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC) },
		Random:           bytes.NewReader(nil),
		WorkingDirectory: "/nonexistent",
	}, arguments)
	return output.String(), err
}

func TestVersionPrintsTheCLIVersion(t *testing.T) {
	output, err := run("--version")

	require.NoError(t, err)
	assert.Contains(t, output, "1.2.3")
}

func TestHelpListsTheCommands(t *testing.T) {
	output, err := run("--help")

	require.NoError(t, err)
	for _, name := range []string{"init", "start", "stop", "status", "migration", "db", "gen", "functions", "doctor", "licenses"} {
		assert.Contains(t, output, name)
	}
}

func TestLicensesPrintsTheLicenseTexts(t *testing.T) {
	output, err := run("licenses")

	require.NoError(t, err)
	assert.Contains(t, output, "==== Go standard library ====")
	assert.Contains(t, output, "==== github.com/spf13/cobra/LICENSE.txt ====")
}

func TestAnUnknownCommandIsAnError(t *testing.T) {
	_, err := run("deploy")

	assert.ErrorContains(t, err, `unknown command "deploy"`)
}

func TestDbListsDump(t *testing.T) {
	output, err := run("db", "--help")

	require.NoError(t, err)
	assert.Contains(t, output, "dump")
}

func TestMigrationNewNeedsAName(t *testing.T) {
	_, err := run("migration", "new")

	assert.ErrorContains(t, err, "accepts 1 arg")
}

func TestStartRefusesAnUnknownProfileBeforeReadingTheProject(t *testing.T) {
	_, err := run("start", "--profile", "small")

	assert.ErrorContains(t, err, `unknown profile "small": use one of auth, api, backend, full`)
}
