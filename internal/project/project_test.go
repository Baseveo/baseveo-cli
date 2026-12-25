package project_test

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
	basetoken "github.com/baseveo/baseveo-go/accesstoken"
)

// predictable is a random source that always gives the same bytes.
func predictable() *bytes.Reader {
	return bytes.NewReader(bytes.Repeat([]byte{0xab}, 1024))
}

// counting is a random source whose bytes count up, so that every draw differs.
type counting struct{ next byte }

func (source *counting) Read(buffer []byte) (int, error) {
	for index := range buffer {
		buffer[index] = source.next
		source.next++
	}
	return len(buffer), nil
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
		{name: "database on Studio's port", yaml: "project_id: notes\napi:\n  port: 5000\ndb:\n  port: 5002\n", wantError: "Studio takes"},
		{name: "no room for Studio", yaml: "project_id: notes\napi:\n  port: 65534\n", wantError: "at most 65533"},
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
	for _, password := range []string{secrets.PostgresPassword, secrets.APIDatabasePassword, secrets.AuthDatabasePassword, secrets.RealtimeDatabasePassword} {
		assert.Regexp(t, `^[0-9a-f]{48}$`, password)
	}
	for _, key := range []string{
		secrets.AnonKey, secrets.ServiceRoleKey,
		secrets.AuthServiceSecret, secrets.RestServiceSecret, secrets.RealtimeServiceSecret, secrets.StorageServiceSecret, secrets.MetaServiceSecret,
	} {
		assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, key)
	}
}

func TestNewSecretsHoldASigningKeyAndItsPublicKey(t *testing.T) {
	secrets, err := project.NewSecrets(predictable())

	require.NoError(t, err)
	signingKey, err := basetoken.ParsePrivateKey(secrets.JWTSigningKey)
	require.NoError(t, err)
	assert.Equal(t, signingKey.Public().Encode(), secrets.JWTPublicKeys)
}

func TestNewSecretsAreAllDifferentSoTheGatewayAcceptsThem(t *testing.T) {
	secrets, err := project.NewSecrets(&counting{})

	require.NoError(t, err)
	distinct := map[string]bool{
		secrets.PostgresPassword: true, secrets.APIDatabasePassword: true, secrets.AuthDatabasePassword: true,
		secrets.RealtimeDatabasePassword: true, secrets.JWTSigningKey: true, secrets.JWTPublicKeys: true,
		secrets.AnonKey: true, secrets.ServiceRoleKey: true,
		secrets.AuthServiceSecret: true, secrets.RestServiceSecret: true, secrets.RealtimeServiceSecret: true,
		secrets.StorageServiceSecret: true, secrets.MetaServiceSecret: true, secrets.MFAEncryptionKey: true,
	}
	assert.Len(t, distinct, 14)
}

func TestNewSecretsHoldAnAES256KeyForSecondFactors(t *testing.T) {
	secrets, err := project.NewSecrets(predictable())

	require.NoError(t, err)
	key, err := base64.StdEncoding.DecodeString(secrets.MFAEncryptionKey)
	require.NoError(t, err)
	assert.Len(t, key, 32)
}

func TestNewSecretsFailsWithoutRandomness(t *testing.T) {
	_, err := project.NewSecrets(bytes.NewReader(nil))

	assert.ErrorContains(t, err, "generate secret")
}

// complete holds a value for every secret.
var complete = project.Secrets{
	PostgresPassword: "p", APIDatabasePassword: "api", AuthDatabasePassword: "auth", RealtimeDatabasePassword: "realtime",
	AuthenticatorDatabasePassword: "authenticator", PlatformDatabasePassword: "platform",
	JWTSigningKey: "signing", JWTPublicKeys: "public", AnonKey: "a", ServiceRoleKey: "s",
	AuthServiceSecret: "auth-gateway", RestServiceSecret: "rest-gateway", RealtimeServiceSecret: "realtime-gateway",
	StorageServiceSecret: "storage-gateway", MetaServiceSecret: "meta-gateway", MFAEncryptionKey: "mfa", SSRApplicationKey: "ssr",
	FunctionsDatabasePassword: "functions", FunctionsServiceSecret: "functions-gateway", FunctionsEncryptionKey: "functions-key",
}

// addedLater are the secrets that projects created by the first CLI releases lack.
var addedLater = []string{
	"API_DB_PASSWORD", "AUTH_DB_PASSWORD", "REALTIME_DB_PASSWORD", "AUTHENTICATOR_DB_PASSWORD", "PLATFORM_DB_PASSWORD", "JWT_SIGNING_KEY", "JWT_PUBLIC_KEYS",
	"AUTH_SERVICE_SECRET", "REST_SERVICE_SECRET", "REALTIME_SERVICE_SECRET", "STORAGE_SERVICE_SECRET", "META_SERVICE_SECRET",
	"MFA_ENCRYPTION_KEY", "SSR_APPLICATION_KEY", "FUNCTIONS_DB_PASSWORD", "FUNCTIONS_SERVICE_SECRET", "FUNCTIONS_ENCRYPTION_KEY",
}

func TestSecretsSurviveAnEncodeParseRoundTrip(t *testing.T) {
	secrets := complete

	parsed, err := project.ParseSecrets(project.EncodeSecrets(secrets))

	require.NoError(t, err)
	assert.Equal(t, secrets, parsed)
}

func TestParseSecretsRefusesAMissingSecret(t *testing.T) {
	_, err := project.ParseSecrets([]byte("POSTGRES_PASSWORD=p\nJWT_SECRET=j\nANON_KEY=a\n"))

	assert.ErrorContains(t, err, "SERVICE_ROLE_KEY")
}

func TestParseSecretsAcceptsAProjectCreatedByAnOlderCLI(t *testing.T) {
	secrets, err := project.ParseSecrets([]byte("POSTGRES_PASSWORD=p\nJWT_SECRET=j\nANON_KEY=a\nSERVICE_ROLE_KEY=s\n"))

	require.NoError(t, err)
	assert.Equal(t, project.Secrets{PostgresPassword: "p", AnonKey: "a", ServiceRoleKey: "s"}, secrets)
}

func TestCompleteSecretsDrawsOnlyTheMissingSecrets(t *testing.T) {
	older := project.Secrets{
		PostgresPassword: "p", APIDatabasePassword: "api", AuthDatabasePassword: "auth", RealtimeDatabasePassword: "realtime",
		AnonKey: "a", ServiceRoleKey: "s", RestServiceSecret: "rest-gateway",
	}

	completed, added, err := project.CompleteSecrets(older, predictable())

	require.NoError(t, err)
	assert.Equal(t, []string{
		"AUTHENTICATOR_DB_PASSWORD", "PLATFORM_DB_PASSWORD", "JWT_SIGNING_KEY", "JWT_PUBLIC_KEYS", "AUTH_SERVICE_SECRET", "REALTIME_SERVICE_SECRET", "STORAGE_SERVICE_SECRET",
		"META_SERVICE_SECRET", "MFA_ENCRYPTION_KEY", "SSR_APPLICATION_KEY", "FUNCTIONS_DB_PASSWORD", "FUNCTIONS_SERVICE_SECRET", "FUNCTIONS_ENCRYPTION_KEY",
	}, added)
	assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, completed.AuthServiceSecret)
	assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, completed.MetaServiceSecret)
	assert.Regexp(t, `^[A-Za-z0-9_-]{64}$`, completed.SSRApplicationKey)
	assert.Equal(t, "rest-gateway", completed.RestServiceSecret)
	assert.Equal(t, "auth", completed.AuthDatabasePassword)
	assert.Equal(t, "p", completed.PostgresPassword)
	assert.Equal(t, "s", completed.ServiceRoleKey)
}

// Projects created before hybrid signing keys have a JWT_SECRET and no signing key: they get a key
// pair whose public half matches, or no token would verify.
func TestCompleteSecretsGivesAnOlderProjectAMatchingKeyPair(t *testing.T) {
	older := project.Secrets{PostgresPassword: "p", AnonKey: "a", ServiceRoleKey: "s"}

	completed, _, err := project.CompleteSecrets(older, predictable())

	require.NoError(t, err)
	signingKey, err := basetoken.ParsePrivateKey(completed.JWTSigningKey)
	require.NoError(t, err)
	assert.Equal(t, signingKey.Public().Encode(), completed.JWTPublicKeys)
}

func TestCompleteSecretsLeavesACompleteProjectAlone(t *testing.T) {
	completed, added, err := project.CompleteSecrets(complete, bytes.NewReader(nil))

	require.NoError(t, err)
	assert.Empty(t, added)
	assert.Equal(t, complete, completed)
}

func TestCompleteSecretsFailsWithoutRandomness(t *testing.T) {
	_, _, err := project.CompleteSecrets(project.Secrets{PostgresPassword: "p"}, bytes.NewReader(nil))

	assert.ErrorContains(t, err, "generate secret")
}

func TestAddedSecretsParseBackAfterAnOlderSecretsFile(t *testing.T) {
	older := []byte("POSTGRES_PASSWORD=p\nJWT_SECRET=j\nANON_KEY=a\nSERVICE_ROLE_KEY=s")
	parsed, err := project.ParseSecrets(append(older, project.EncodeAddedSecrets(complete, addedLater)...))

	require.NoError(t, err)
	assert.Equal(t, complete, parsed)
}

func TestLocalURLsPointAtTheLoopback(t *testing.T) {
	config := project.NewConfig("notes")

	assert.Equal(t, "http://127.0.0.1:54400", project.LocalAPIURL(config))
	assert.Equal(t, "postgres://baseveo_api:api@127.0.0.1:54401/baseveo?sslmode=disable", project.LocalDatabaseURL(config, complete))
}

func TestScaffoldKeepsSecretsPrivateAndOutOfGit(t *testing.T) {
	files, err := project.Scaffold(project.NewConfig("notes"), complete)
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

func TestScaffoldWritesASeedFileThatOnlyHoldsComments(t *testing.T) {
	files, err := project.Scaffold(project.NewConfig("notes"), complete)
	require.NoError(t, err)

	var seed *project.File
	for index := range files {
		if files[index].Path == project.SeedFile {
			seed = &files[index]
		}
	}

	require.NotNil(t, seed)
	for line := range strings.Lines(string(seed.Content)) {
		assert.True(t, strings.HasPrefix(line, "--"), "not a comment: %q", line)
	}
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
