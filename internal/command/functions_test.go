package command

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSecrets(t *testing.T) {
	got, err := parseSecrets("# comment\r\nA=1\nexport B = two words \nC=\"x\\ny\"\nD='a\\nb'\nE=a=b#c\n")

	require.NoError(t, err)
	values := map[string]string{}
	for name, value := range got {
		values[name] = *value
	}
	assert.Equal(t, map[string]string{"A": "1", "B": "two words", "C": "x\ny", "D": `a\nb`, "E": "a=b#c"}, values)
	for _, content := range []string{"A=1\nsecret-value", "A="} {
		_, err := parseSecrets(content)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret-value")
	}
}

func TestTheServerNeedsAnEncryptedAddressAndAKey(t *testing.T) {
	tests := []struct {
		name, address, key, deployKey string
		want                          error
	}{
		{name: "https", address: "https://api.example.com", key: "k"},
		{name: "a tunnel", address: "http://127.0.0.1:8000", key: "k"},
		{name: "a deploy key", address: "https://api.example.com", deployKey: "d"},
		{name: "no key", address: "https://api.example.com", want: errNoServer},
		{name: "no address", key: "k", want: errNoServer},
		{name: "in clear", address: "http://api.example.com", key: "k", want: errServerNotEncrypted},
		{name: "a password in the address", address: "https://u:p@api.example.com", key: "k", want: errInvalidServerURL}, //nolint:gosec // G101: not a credential, the case to refuse
		{name: "not an address", address: "api.example.com", key: "k", want: errInvalidServerURL},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cli := &cli{environment: Environment{Getenv: func(name string) string {
				return map[string]string{serverURLVariable: test.address, serverKeyVariable: test.key, deployKeyVariable: test.deployKey}[name]
			}}}

			client, err := cli.serverClient()

			if test.want != nil {
				require.ErrorIs(t, err, test.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.address, client.URL)
			assert.Equal(t, test.key+test.deployKey, client.Key)
		})
	}
}

func TestReadSecretKeepsAValueOfSeveralLines(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{name: "echo", input: "value\n", want: "value"},
		{name: "a key file", input: "-----BEGIN\nabc\n-----END\n\n", want: "-----BEGIN\nabc\n-----END\n"},
		{name: "windows", input: "value\r\n", want: "value"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cli := &cli{environment: Environment{Stdin: bytes.NewBufferString(test.input), Stdout: &bytes.Buffer{}}}

			got, err := cli.readSecret("KEY")

			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
	_, err := (&cli{environment: Environment{Stdin: &bytes.Buffer{}}}).readSecret("KEY")
	require.ErrorContains(t, err, "is empty")
}

func TestASecretIsNeverAnArgument(t *testing.T) {
	var output bytes.Buffer
	err := Run(context.Background(), Environment{Stdin: &bytes.Buffer{}, Stdout: &output, Stderr: &output, WorkingDirectory: "/nonexistent"},
		[]string{"functions", "secrets", "set", "hello", "KEY=hidden"})

	require.ErrorContains(t, err, "give the name only")
	assert.NotContains(t, err.Error()+output.String(), "hidden")
}
