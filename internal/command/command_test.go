package command_test

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/command"
)

func TestRunPrintsExpectedOutput(t *testing.T) {
	tests := []struct {
		name           string
		arguments      []string
		expectedPrefix string
	}{
		{name: "no command shows usage", arguments: nil, expectedPrefix: "Usage: baseveo"},
		{name: "help shows usage", arguments: []string{"help"}, expectedPrefix: "Usage: baseveo"},
		{name: "version shows the version", arguments: []string{"version"}, expectedPrefix: "baseveo 1.2.3"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer

			err := command.Run(test.arguments, &output, "1.2.3")

			require.NoError(t, err)
			assert.True(t, bytes.HasPrefix(output.Bytes(), []byte(test.expectedPrefix)), output.String())
		})
	}
}

func TestRunRejectsUnknownCommand(t *testing.T) {
	var output bytes.Buffer

	err := command.Run([]string{"deploy"}, &output, "1.2.3")

	require.ErrorIs(t, err, command.ErrUnknownCommand)
	assert.Empty(t, output.String())
}
