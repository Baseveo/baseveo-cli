// Package project reads and writes the baseveo/ folder of an application: its settings, its
// local secrets and its migrations.
package project

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.yaml.in/yaml/v3"

	basetoken "github.com/baseveo/baseveo-go/accesstoken"
)

// Paths inside the application, relative to its root.
const (
	Folder           = "baseveo"
	ConfigFile       = "baseveo/config.yaml"
	SecretsFile      = "baseveo/.env" //nolint:gosec // a path, not a credential
	MigrationsFolder = "baseveo/migrations"
	// SeedFile holds sample rows that baseveo db reset loads after the migrations.
	SeedFile = "baseveo/seed.sql"
	// TemporaryFolder holds files the CLI regenerates, such as the Compose file.
	TemporaryFolder = "baseveo/.temp"
)

// Default ports of the local stack, published on 127.0.0.1 only.
const (
	DefaultAPIPort      = 54400
	DefaultDatabasePort = 54401
	DefaultSchema       = "public"
)

// ErrInvalidConfig reports settings that cannot be used.
var ErrInvalidConfig = errors.New("invalid baseveo/config.yaml")

var (
	projectIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	schemaPattern    = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	unsafeCharacters = regexp.MustCompile(`[^a-z0-9-]+`)
)

// Config holds the project settings, safe to commit.
type Config struct {
	// ProjectID names the local stack, so that several projects can run side by side.
	ProjectID string         `yaml:"project_id"`
	API       APIConfig      `yaml:"api"`
	Database  DatabaseConfig `yaml:"db"`
	Auth      AuthConfig     `yaml:"auth"`
}

// AuthConfig configures the auth service of the local stack.
type AuthConfig struct {
	// AnonymousSignIn opens POST /auth/v1/anonymous; off by default.
	AnonymousSignIn bool `yaml:"anonymous_sign_in"`
}

// APIConfig configures the gateway of the local stack.
type APIConfig struct {
	Port int `yaml:"port"`
}

// DatabaseConfig configures the Postgres of the local stack.
type DatabaseConfig struct {
	Port int `yaml:"port"`
	// Schema is the schema exposed by the API and described by gen types.
	Schema string `yaml:"schema"`
}

// NewConfig returns the default settings for a project.
func NewConfig(projectID string) Config {
	return Config{
		ProjectID: projectID,
		API:       APIConfig{Port: DefaultAPIPort},
		Database:  DatabaseConfig{Port: DefaultDatabasePort, Schema: DefaultSchema},
	}
}

// IDFrom turns a folder name into a valid project ID, such as "My App" into "my-app".
func IDFrom(name string) string {
	id := strings.Trim(unsafeCharacters.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(id) > 40 {
		id = strings.TrimRight(id[:40], "-")
	}
	if id == "" {
		return "app"
	}
	return id
}

// Validate reports every problem in the settings at once.
func (config Config) Validate() error {
	var problems []error
	if !projectIDPattern.MatchString(config.ProjectID) {
		problems = append(problems, errors.New("project_id must be 1 to 40 lowercase letters, digits or dashes, starting with a letter or digit"))
	}
	for name, port := range map[string]int{"api.port": config.API.Port, "db.port": config.Database.Port} {
		if port < 1 || port > 65535 {
			problems = append(problems, fmt.Errorf("%s must be between 1 and 65535", name))
		}
	}
	if config.API.Port == config.Database.Port {
		problems = append(problems, errors.New("api.port and db.port must differ"))
	}
	if config.API.Port > 65533 {
		problems = append(problems, errors.New("api.port must be at most 65533: Studio takes api.port + 2"))
	}
	if StudioPort(config) == config.Database.Port {
		problems = append(problems, errors.New("db.port must not be api.port + 2, which Studio takes"))
	}
	if !schemaPattern.MatchString(config.Database.Schema) {
		problems = append(problems, errors.New("db.schema must be lowercase letters, digits and underscores"))
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, errors.Join(problems...))
	}
	return nil
}

const configHeader = `# Baseveo project settings, safe to commit. Secrets live in baseveo/.env, which is not.
`

// EncodeConfig writes the settings as YAML.
func EncodeConfig(config Config) ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteString(configHeader)
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(config); err != nil {
		return nil, fmt.Errorf("encode settings: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("encode settings: %w", err)
	}
	return buffer.Bytes(), nil
}

// ParseConfig reads and checks the settings. Missing ports and schema take their defaults.
func ParseConfig(data []byte) (Config, error) {
	config := NewConfig("")
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&config); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return config, config.Validate()
}

// Secrets are the local stack's passwords and keys. They are generated per project and never
// committed: anyone with the service role key bypasses row level security.
type Secrets struct {
	// PostgresPassword is the superuser's, which only creates the users below.
	PostgresPassword string
	// Passwords of the users the services connect as, none of them a superuser: baseveo_api
	// (meta and this CLI), baseveo_auth, baseveo_realtime, baseveo_authenticator, the login role
	// the requests of rest, storage and realtime run from, and baseveo_platform, owner of the
	// internal schemas, for the migrations of rest and storage.
	APIDatabasePassword           string
	AuthDatabasePassword          string
	RealtimeDatabasePassword      string
	AuthenticatorDatabasePassword string
	PlatformDatabasePassword      string
	// JWTSigningKey signs access tokens and only auth gets it; JWTPublicKeys, derived from it,
	// lets the gateway and realtime verify them.
	JWTSigningKey  string
	JWTPublicKeys  string
	AnonKey        string
	ServiceRoleKey string
	// What the gateway sends each service to show a request comes from it. The gateway knows
	// all five, each service only its own.
	AuthServiceSecret     string
	RestServiceSecret     string
	RealtimeServiceSecret string
	StorageServiceSecret  string
	MetaServiceSecret     string
	// MFAEncryptionKey encrypts the TOTP secrets of second factors; only auth gets it.
	MFAEncryptionKey string
	// SSRApplicationKey names a server-rendered application to the gateway, which then opens
	// sessions kept in a cookie for it. For the application's server only.
	SSRApplicationKey string
	// For edge functions, which only run in a project that has some: the password of their own
	// database user, what the gateway sends their service, and what encrypts their secrets.
	FunctionsDatabasePassword string
	FunctionsServiceSecret    string
	FunctionsEncryptionKey    string
}

// secretKind says how a secret is drawn.
type secretKind int

const (
	// password: 24 random bytes in hex, safe inside a database URL.
	password secretKind = iota
	// key: 48 random bytes in URL-safe base64, since the anon key travels in the realtime
	// WebSocket's query string.
	key
	// signingKey: a hybrid ML-DSA-65 + Ed25519 access token key, drawn by baseveo-go.
	signingKey
	// publicKeys: the public half of JWT_SIGNING_KEY, drawn nothing of its own. Its spec comes
	// right after the signing key's, so the two always match.
	publicKeys
	// encryptionKey: 32 random bytes in standard base64, an AES-256 key as auth reads it.
	encryptionKey
)

type secretSpec struct {
	name string
	kind secretKind
	// addedLater marks a secret that projects created by an older CLI lack: CompleteSecrets
	// draws it instead of ParseSecrets refusing the file.
	addedLater bool
}

// secretSpecs lists every secret, in the order of baseveo/.env.
var secretSpecs = []secretSpec{
	{name: "POSTGRES_PASSWORD", kind: password},
	{name: "API_DB_PASSWORD", kind: password, addedLater: true},
	{name: "AUTH_DB_PASSWORD", kind: password, addedLater: true},
	{name: "REALTIME_DB_PASSWORD", kind: password, addedLater: true},
	{name: "AUTHENTICATOR_DB_PASSWORD", kind: password, addedLater: true},
	{name: "PLATFORM_DB_PASSWORD", kind: password, addedLater: true},
	// They replaced JWT_SECRET, which projects created before hybrid signing keys still hold unused.
	// JWT_PUBLIC_KEYS is derived from JWT_SIGNING_KEY, so it must come after it.
	{name: "JWT_SIGNING_KEY", kind: signingKey, addedLater: true},
	{name: "JWT_PUBLIC_KEYS", kind: publicKeys, addedLater: true},
	{name: "ANON_KEY", kind: key},
	{name: "SERVICE_ROLE_KEY", kind: key},
	{name: "AUTH_SERVICE_SECRET", kind: key, addedLater: true},
	{name: "REST_SERVICE_SECRET", kind: key, addedLater: true},
	{name: "REALTIME_SERVICE_SECRET", kind: key, addedLater: true},
	{name: "STORAGE_SERVICE_SECRET", kind: key, addedLater: true},
	{name: "META_SERVICE_SECRET", kind: key, addedLater: true},
	{name: "MFA_ENCRYPTION_KEY", kind: encryptionKey, addedLater: true},
	{name: "SSR_APPLICATION_KEY", kind: key, addedLater: true},
	{name: "FUNCTIONS_DB_PASSWORD", kind: password, addedLater: true},
	{name: "FUNCTIONS_SERVICE_SECRET", kind: key, addedLater: true},
	{name: "FUNCTIONS_ENCRYPTION_KEY", kind: encryptionKey, addedLater: true},
}

func (secrets *Secrets) byName() map[string]*string {
	return map[string]*string{
		"POSTGRES_PASSWORD":         &secrets.PostgresPassword,
		"API_DB_PASSWORD":           &secrets.APIDatabasePassword,
		"AUTH_DB_PASSWORD":          &secrets.AuthDatabasePassword,
		"REALTIME_DB_PASSWORD":      &secrets.RealtimeDatabasePassword,
		"AUTHENTICATOR_DB_PASSWORD": &secrets.AuthenticatorDatabasePassword,
		"PLATFORM_DB_PASSWORD":      &secrets.PlatformDatabasePassword,
		"JWT_SIGNING_KEY":           &secrets.JWTSigningKey,
		"JWT_PUBLIC_KEYS":           &secrets.JWTPublicKeys,
		"ANON_KEY":                  &secrets.AnonKey,
		"SERVICE_ROLE_KEY":          &secrets.ServiceRoleKey,
		"AUTH_SERVICE_SECRET":       &secrets.AuthServiceSecret,
		"REST_SERVICE_SECRET":       &secrets.RestServiceSecret,
		"REALTIME_SERVICE_SECRET":   &secrets.RealtimeServiceSecret,
		"STORAGE_SERVICE_SECRET":    &secrets.StorageServiceSecret,
		"META_SERVICE_SECRET":       &secrets.MetaServiceSecret,
		"MFA_ENCRYPTION_KEY":        &secrets.MFAEncryptionKey,
		"SSR_APPLICATION_KEY":       &secrets.SSRApplicationKey,
		"FUNCTIONS_DB_PASSWORD":     &secrets.FunctionsDatabasePassword,
		"FUNCTIONS_SERVICE_SECRET":  &secrets.FunctionsServiceSecret,
		"FUNCTIONS_ENCRYPTION_KEY":  &secrets.FunctionsEncryptionKey,
	}
}

// drawSecret draws one secret of kind from random. values holds the secrets drawn so far, from
// which a publicKeys secret is derived.
func drawSecret(random io.Reader, kind secretKind, values map[string]*string) (string, error) {
	switch kind {
	case signingKey:
		generated, err := basetoken.GenerateKey(random)
		if err != nil {
			return "", fmt.Errorf("generate secret: %w", err)
		}
		return generated.Encode(), nil
	case publicKeys:
		parsed, err := basetoken.ParsePrivateKey(*values["JWT_SIGNING_KEY"])
		if err != nil {
			return "", fmt.Errorf("derive JWT_PUBLIC_KEYS from JWT_SIGNING_KEY: %w", err)
		}
		return parsed.Public().Encode(), nil
	case encryptionKey:
		value := make([]byte, 32)
		if _, err := io.ReadFull(random, value); err != nil {
			return "", fmt.Errorf("generate secret: %w", err)
		}
		return base64.StdEncoding.EncodeToString(value), nil
	}
	size := 48
	if kind == password {
		size = 24
	}
	value := make([]byte, size)
	if _, err := io.ReadFull(random, value); err != nil {
		return "", fmt.Errorf("generate secret: %w", err)
	}
	if kind == password {
		return hex.EncodeToString(value), nil
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

// NewSecrets draws fresh secrets from random, crypto/rand.Reader in production.
func NewSecrets(random io.Reader) (Secrets, error) {
	secrets := Secrets{}
	values := secrets.byName()
	for _, spec := range secretSpecs {
		value, err := drawSecret(random, spec.kind, values)
		if err != nil {
			return Secrets{}, err
		}
		*values[spec.name] = value
	}
	return secrets, nil
}

// CompleteSecrets draws the secrets that a project created by an older CLI lacks, such as the
// database users' passwords, the gateway's service secrets or the MFA key. It returns the completed secrets and the
// names it drew, empty when nothing was missing. The other secrets never change: a running
// stack depends on them.
func CompleteSecrets(secrets Secrets, random io.Reader) (Secrets, []string, error) {
	values := secrets.byName()
	var added []string
	for _, spec := range secretSpecs {
		if !spec.addedLater || *values[spec.name] != "" {
			continue
		}
		value, err := drawSecret(random, spec.kind, values)
		if err != nil {
			return Secrets{}, nil, err
		}
		*values[spec.name] = value
		added = append(added, spec.name)
	}
	return secrets, added, nil
}

// EncodeAddedSecrets writes the lines that add the named secrets at the end of baseveo/.env.
func EncodeAddedSecrets(secrets Secrets, names []string) []byte {
	var buffer bytes.Buffer
	// The blank line also ends a last line written without its newline.
	buffer.WriteString("\n# Secrets of a newer local stack, added by baseveo.\n")
	values := secrets.byName()
	for _, name := range names {
		fmt.Fprintf(&buffer, "%s=%s\n", name, *values[name])
	}
	return buffer.Bytes()
}

// EncodeSecrets writes the secrets as an env file, read by Docker Compose.
func EncodeSecrets(secrets Secrets) []byte {
	var buffer bytes.Buffer
	buffer.WriteString("# Local secrets of this Baseveo project. Never commit this file.\n")
	values := secrets.byName()
	for _, spec := range secretSpecs {
		fmt.Fprintf(&buffer, "%s=%s\n", spec.name, *values[spec.name])
	}
	return buffer.Bytes()
}

// ParseSecrets reads an env file written by EncodeSecrets. Secrets added after the first CLI
// release may be missing, in an older project: see CompleteSecrets.
func ParseSecrets(data []byte) (Secrets, error) {
	var secrets Secrets
	values := secrets.byName()
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, found := strings.Cut(line, "=")
		if target, known := values[name]; found && known {
			*target = value
		}
	}
	if err := scanner.Err(); err != nil {
		return Secrets{}, fmt.Errorf("read baseveo/.env: %w", err)
	}
	for _, spec := range secretSpecs {
		if *values[spec.name] == "" && !spec.addedLater {
			return Secrets{}, fmt.Errorf("baseveo/.env has no %s", spec.name)
		}
	}
	return secrets, nil
}

// StudioPort is where the local stack publishes Studio: on the port next to the API's
// (54402 for an API on 54400), so the two are easy to find together.
func StudioPort(config Config) int {
	return config.API.Port + 2
}

// LocalStudioURL is Studio in the local stack, which opens without signing in.
func LocalStudioURL(config Config) string {
	return "http://127.0.0.1:" + strconv.Itoa(StudioPort(config))
}

// LocalAPIURL is the gateway of the local stack.
func LocalAPIURL(config Config) string {
	return "http://127.0.0.1:" + strconv.Itoa(config.API.Port)
}

// LocalDatabaseURL reaches the local stack's Postgres as baseveo_api, the database owner that
// rest, storage and meta use. Migrations run as this user too, so the tables they create get
// the default privileges rest set for it, and Studio may change them later.
func LocalDatabaseURL(config Config, secrets Secrets) string {
	address := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword("baseveo_api", secrets.APIDatabasePassword),
		Host:     "127.0.0.1:" + strconv.Itoa(config.Database.Port),
		Path:     "/baseveo",
		RawQuery: "sslmode=disable",
	}
	return address.String()
}

// File is a file of the project folder, with its path from the application root.
type File struct {
	Path        string
	Content     []byte
	Permissions uint32
}

const gitignore = `# Written by baseveo init. Secrets and regenerated files stay out of git.
.env
.temp/
`

// SeedTemplate is the content of a new seed file.
const SeedTemplate = `-- Sample rows for local development. baseveo db reset loads this file after the
-- migrations, in one transaction, as the database owner; baseveo db push does not.
-- baseveo db dump --data-only writes rows in this form, for example:
--
-- INSERT INTO public.todos (title) VALUES ('milk'), ('bread');
`

// Scaffold lists the files baseveo init creates.
func Scaffold(config Config, secrets Secrets) ([]File, error) {
	encoded, err := EncodeConfig(config)
	if err != nil {
		return nil, err
	}
	return []File{
		{Path: ConfigFile, Content: encoded, Permissions: 0o644},
		{Path: SecretsFile, Content: EncodeSecrets(secrets), Permissions: 0o600},
		{Path: Folder + "/.gitignore", Content: []byte(gitignore), Permissions: 0o644},
		{Path: MigrationsFolder + "/.gitkeep", Content: nil, Permissions: 0o644},
		{Path: SeedFile, Content: []byte(SeedTemplate), Permissions: 0o644},
	}, nil
}

// PoolConfig is the connection setup for the project database at databaseURL. Unqualified
// names resolve in schema: the default search_path starts with "$user", so a user named like
// a schema, such as the stack's superuser baseveo and the services' internal schema baseveo,
// would otherwise send a migration's CREATE TABLE todos out of the API's reach.
func PoolConfig(databaseURL, schema string) (*pgxpool.Config, error) {
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	poolConfig.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize()
	return poolConfig, nil
}
