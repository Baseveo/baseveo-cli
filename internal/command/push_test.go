package command

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/migrate"

	"github.com/baseveo/baseveo-cli/internal/project"
)

// runPush runs db push in a project that has its config.yaml and no baseveo/.env, as in CI.
func runPush(t *testing.T, databaseURL string, arguments ...string) (string, error) {
	t.Helper()
	root := t.TempDir()
	files, err := project.Scaffold(project.NewConfig("shop"), project.Secrets{})
	require.NoError(t, err)
	require.NoError(t, project.Write(root, files))
	require.NoError(t, os.Remove(filepath.Join(root, project.SecretsFile)))
	var output bytes.Buffer
	err = Run(t.Context(), Environment{
		Stdin:  strings.NewReader(""),
		Stdout: &output,
		Stderr: &output,
		Getenv: func(name string) string {
			if name == "BASEVEO_DB_URL" {
				return databaseURL
			}
			return ""
		},
		WorkingDirectory: root,
	}, append([]string{"db", "push"}, arguments...))
	return output.String(), err
}

func TestRemotePushChecksTheURLBeforeConnecting(t *testing.T) {
	tests := map[string]struct {
		url  string
		want error
	}{
		"missing":                       {"", errNoDatabaseURL},
		"not a URL":                     {"host=127.0.0.1 user=baseveo_api password=s3cret", errInvalidDatabaseURL},
		"unreadable port":               {"postgres://baseveo_api:s3cret@127.0.0.1:port/baseveo", errInvalidDatabaseURL},
		"password with a raw @":         {"postgres://baseveo_api:s3@cret@127.0.0.1/baseveo", errInvalidDatabaseURL},
		"password with a raw /":         {"postgres://baseveo_api:s3/cret@127.0.0.1/baseveo", errInvalidDatabaseURL},
		"several hosts":                 {"postgres://baseveo_api:s3cret@127.0.0.1:1,127.0.0.1:2/baseveo", errSeveralHosts},
		"other machine, disable":        {"postgres://baseveo_api:s3cret@db.example.com/baseveo?sslmode=disable", errNotEncrypted},
		"other machine, allow":          {"postgres://baseveo_api:s3cret@db.example.com/baseveo?sslmode=allow", errNotEncrypted},
		"other machine, prefer":         {"postgres://baseveo_api:s3cret@db.example.com/baseveo?sslmode=prefer", errNotEncrypted},
		"other machine, no sslmode":     {"postgres://baseveo_api:s3cret@10.0.0.5/baseveo", errNotEncrypted},
		"name that starts like a local": {"postgres://baseveo_api:s3cret@localhost.example.com/baseveo", errNotEncrypted},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PGSSLMODE", "")

			output, err := runPush(t, test.url, "--remote", "--yes")

			require.ErrorIs(t, err, test.want)
			assert.Empty(t, output)
			assert.NotContains(t, err.Error(), "cret")
		})
	}
}

func TestRemoteDatabaseAcceptsLoopbackOrEncryption(t *testing.T) {
	tests := map[string]string{
		"postgres://api:s3cret@127.0.0.1:54329/baseveo":                         "api@127.0.0.1:54329",
		"postgresql://api:s3cret@localhost:54329/baseveo?sslmode=disable":       "api@localhost:54329",
		"postgres://api:s3cret@127.1.2.3/baseveo?sslmode=disable":               "api@127.1.2.3:5432",
		"postgres://api:s3cret@[::1]:54329/baseveo?sslmode=disable":             "api@[::1]:54329",
		"postgres://api:s3cret@db.example.com/baseveo?sslmode=require":          "api@db.example.com:5432",
		"postgres://api:s3cret@db.example.com/baseveo?sslmode=verify-ca":        "api@db.example.com:5432",
		"postgres://api:s3cret@db.example.com:6543/baseveo?sslmode=verify-full": "api@db.example.com:6543",
	}
	for databaseURL, address := range tests {
		t.Run(databaseURL, func(t *testing.T) {
			remote, err := parseRemoteDatabase(databaseURL, "api")

			require.NoError(t, err)
			assert.Equal(t, address, remote.address())
			assert.Equal(t, `"api"`, remote.pool.ConnConfig.RuntimeParams["search_path"])
		})
	}
}

func TestRemotePushNamesTheDatabaseItCannotReach(t *testing.T) {
	output, err := runPush(t, "postgres://baseveo_api:s3cret@127.0.0.1:1/baseveo?sslmode=disable", "--remote")

	require.ErrorContains(t, err, "reach the database at baseveo_api@127.0.0.1:1 (is the SSH tunnel open?): ")
	assert.NotContains(t, output+err.Error(), "s3cret")
}

func TestErrorsLoseThePasswordAndTheURL(t *testing.T) {
	const databaseURL = "postgres://api:p%26ss%2Fword@127.0.0.1/baseveo" //nolint:gosec // made-up password
	remote, err := parseRemoteDatabase(databaseURL, "public")
	require.NoError(t, err)

	redacted := remote.redact(errors.New("dial " + databaseURL + ": bad password p&ss/word, sent as p%26ss%2Fword"))

	require.EqualError(t, redacted, "dial BASEVEO_DB_URL: bad password xxxxx, sent as xxxxx")
	require.ErrorIs(t, remote.redact(ErrCancelled), ErrCancelled)
	assert.NoError(t, remote.redact(nil))
}

func TestPendingMigrationsAreConfirmedOnlyForARemoteDatabase(t *testing.T) {
	const (
		target   = "api@127.0.0.1:54329/baseveo"
		list     = "Pending migrations:\n  1_create.sql  sha256 aaaaaaaaaaaa\n  2_add.sql  sha256 bbbbbbbbbbbb\n"
		question = "Type yes to apply them: "
		applied  = "Applied 1_create.sql\nApplied 2_add.sql\n"
	)
	pending := []migrate.Migration{
		{Version: "1_create.sql", Digest: strings.Repeat("a", 64)},
		{Version: "2_add.sql", Digest: strings.Repeat("b", 64)},
	}
	tests := map[string]struct {
		pending []migrate.Migration
		options pushOptions
		answer  string
		output  string
		applies bool
		err     error
	}{
		"local":                   {pending: pending, output: applied, applies: true},
		"local, --yes":            {pending: pending, options: pushOptions{confirmed: true}, output: applied, applies: true},
		"local, --dry-run":        {pending: pending, options: pushOptions{dryRun: true}, output: list},
		"remote, yes":             {pending: pending, options: pushOptions{target: target}, answer: "yes\n", output: "Database: " + target + "\n" + list + question + applied, applies: true},
		"remote, y":               {pending: pending, options: pushOptions{target: target}, answer: "y\n", output: "Database: " + target + "\n" + list + question, err: ErrCancelled},
		"remote, no answer":       {pending: pending, options: pushOptions{target: target}, output: "Database: " + target + "\n" + list + question, err: ErrCancelled},
		"remote, --yes":           {pending: pending, options: pushOptions{target: target, confirmed: true}, output: "Database: " + target + "\n" + list + applied, applies: true},
		"remote, --dry-run --yes": {pending: pending, options: pushOptions{target: target, dryRun: true, confirmed: true}, output: "Database: " + target + "\n" + list},
		"remote, nothing pending": {options: pushOptions{target: target}, output: "No pending migration.\n"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			cli := &cli{environment: Environment{Stdin: strings.NewReader(test.answer), Stdout: &output}}
			applies := false

			err := cli.applyPending(test.pending, test.options, func() error { applies = true; return nil })

			require.ErrorIs(t, err, test.err)
			assert.Equal(t, test.applies, applies)
			assert.Equal(t, test.output, output.String())
		})
	}
}

func TestABatchChangedAfterItsConfirmationIsNeverAnnouncedAsApplied(t *testing.T) {
	var output bytes.Buffer
	cli := &cli{environment: Environment{Stdin: strings.NewReader("yes\n"), Stdout: &output}}
	pending := []migrate.Migration{{Version: "1_create.sql", Digest: strings.Repeat("a", 64)}}
	changed := fmt.Errorf("%w: 2_add.sql was not confirmed", migrate.ErrPlanChanged)

	err := cli.applyPending(pending, pushOptions{target: "api@127.0.0.1:54329/baseveo"}, func() error { return changed })

	require.ErrorIs(t, err, migrate.ErrPlanChanged)
	require.ErrorContains(t, err, "none was applied")
	require.ErrorContains(t, err, "2_add.sql was not confirmed")
	require.ErrorContains(t, err, "db push --dry-run")
	assert.NotContains(t, output.String(), "Applied")
}
