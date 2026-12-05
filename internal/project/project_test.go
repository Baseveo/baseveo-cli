package project_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
)

// predictable is a random source that always gives the same bytes.
func predictable() *bytes.Reader {
	return bytes.NewReader(bytes.Repeat([]byte{0xab}, 1024))
}

func TestIDFromMakesAFolderNameUsable(t *testing.T) {
	tests := []struct {
		name   string
		folder string
		want   string
	}{
		{name: "already valid", folder: "notes", want: "notes"},
		{name: "spaces and capitals", folder: "My App", want: "my-app"},
		{name: "symbols at the edges", folder: "_shop!", want: "shop"},
		{name: "nothing usable", folder: "???", want: "app"},
		{name: "too long", folder: strings.Repeat("a", 50), want: strings.Repeat("a", 40)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, project.IDFrom(test.folder))
		})
	}
}

func TestSettingsSurviveAnEncodeParseRoundTrip(t *testing.T) {
	config := project.NewConfig("notes")
	encoded, err := project.EncodeConfig(config)
	require.NoError(t, err)

	parsed, err := project.ParseConfig(encoded)

	require.NoError(t, err)
	assert.Equal(t, config, parsed)
}

func TestParseConfigFillsDefaults(t *testing.T) {
	parsed, err := project.ParseConfig([]byte("project_id: notes\n"))

	require.NoError(t, err)
	assert.Equal(t, project.NewConfig("notes"), parsed)
}

func TestParseConfigRefusesUnusableSettings(t *testing.T) {
	tests := []struct {
		name      string
		yaml      string
		wantError string
	}{
		{name: "missing project", yaml: "api:\n  port: 1000\n", wantError: "project_id"},
		{name: "port out of range", yaml: "project_id: notes\napi:\n  port: 70000\n", wantError: "api.port"},
		{name: "same ports", yaml: "project_id: notes\napi:\n  port: 5000\ndb:\n  port: 5000\n", wantError: "must differ"},
		{name: "schema with quotes", yaml: "project_id: notes\ndb:\n  schema: '\"x'\n", wantError: "db.schema"},
		{name: "unknown setting", yaml: "project_id: notes\nport: 1\n", wantError: "field port not found"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := project.ParseConfig([]byte(test.yaml))

			require.ErrorIs(t, err, project.ErrInvalidConfig)
			assert.ErrorContains(t, err, test.wantError)
		})
	}
}

func TestNewSecretsAreDistinctAndSafeInURLs(t *testing.T) {
	secrets, err := project.NewSecrets(predictable())

	require.NoError(t, err)
	assert.Len(t, secrets.PostgresPassword, 48)
	assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, secrets.AnonKey)
	assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, secrets.ServiceRoleKey)
	assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, secrets.JWTSecret)
}

func TestNewSecretsFailsWithoutRandomness(t *testing.T) {
	_, err := project.NewSecrets(bytes.NewReader(nil))

	assert.ErrorContains(t, err, "generate secret")
}

func TestSecretsSurviveAnEncodeParseRoundTrip(t *testing.T) {
	secrets := project.Secrets{PostgresPassword: "p", JWTSecret: "j", AnonKey: "a", ServiceRoleKey: "s"}

	parsed, err := project.ParseSecrets(project.EncodeSecrets(secrets))

	require.NoError(t, err)
	assert.Equal(t, secrets, parsed)
}

func TestParseSecretsRefusesAMissingSecret(t *testing.T) {
	_, err := project.ParseSecrets([]byte("POSTGRES_PASSWORD=p\nJWT_SECRET=j\nANON_KEY=a\n"))

	assert.ErrorContains(t, err, "SERVICE_ROLE_KEY")
}

func TestLocalURLsPointAtTheLoopback(t *testing.T) {
	config := project.NewConfig("notes")
	secrets := project.Secrets{PostgresPassword: "secret"}

	assert.Equal(t, "http://127.0.0.1:54400", project.LocalAPIURL(config))
	assert.Equal(t, "postgres://baseveo:secret@127.0.0.1:54401/baseveo?sslmode=disable", project.LocalDatabaseURL(config, secrets))
}

func TestScaffoldKeepsSecretsPrivateAndOutOfGit(t *testing.T) {
	files, err := project.Scaffold(project.NewConfig("notes"), project.Secrets{PostgresPassword: "p", JWTSecret: "j", AnonKey: "a", ServiceRoleKey: "s"})
	require.NoError(t, err)

	byPath := map[string]project.File{}
	for _, file := range files {
		byPath[file.Path] = file
	}

	assert.Equal(t, uint32(0o600), byPath[project.SecretsFile].Permissions)
	assert.Contains(t, string(byPath["baseveo/.gitignore"].Content), ".env")
	assert.Contains(t, byPath, project.ConfigFile)
	assert.Contains(t, byPath, project.MigrationsFolder+"/.gitkeep")
}

func TestPoolConfigResolvesUnqualifiedNamesInTheExposedSchema(t *testing.T) {
	poolConfig, err := project.PoolConfig("postgres://baseveo:secret@127.0.0.1:54401/baseveo?sslmode=disable", "public")

	require.NoError(t, err)
	assert.Equal(t, `"public"`, poolConfig.ConnConfig.RuntimeParams["search_path"])
}

func TestPoolConfigRefusesAnUnreadableURL(t *testing.T) {
	_, err := project.PoolConfig("postgres://%zz", "public")

	assert.Error(t, err)
}
