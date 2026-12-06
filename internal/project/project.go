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
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.yaml.in/yaml/v3"
)

// Paths inside the application, relative to its root.
const (
	Folder           = "baseveo"
	ConfigFile       = "baseveo/config.yaml"
	SecretsFile      = "baseveo/.env" //nolint:gosec // a path, not a credential
	MigrationsFolder = "baseveo/migrations"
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
	// (rest, storage, meta and this CLI), baseveo_auth and baseveo_realtime.
	APIDatabasePassword      string
	AuthDatabasePassword     string
	RealtimeDatabasePassword string
	JWTSecret                string
	AnonKey                  string
	ServiceRoleKey           string
}

func draw(random io.Reader, size int) ([]byte, error) {
	value := make([]byte, size)
	if _, err := io.ReadFull(random, value); err != nil {
		return nil, fmt.Errorf("generate secret: %w", err)
	}
	return value, nil
}

// drawPassword returns a database password in hex: passwords are written into database URLs.
func drawPassword(random io.Reader) (string, error) {
	value, err := draw(random, 24)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

// NewSecrets draws fresh secrets from random, crypto/rand.Reader in production.
func NewSecrets(random io.Reader) (Secrets, error) {
	secrets := Secrets{}
	values := secrets.byName()
	for _, name := range passwordNames {
		password, err := drawPassword(random)
		if err != nil {
			return Secrets{}, err
		}
		*values[name] = password
	}
	for _, name := range []string{"JWT_SECRET", "ANON_KEY", "SERVICE_ROLE_KEY"} {
		value, err := draw(random, 48)
		if err != nil {
			return Secrets{}, err
		}
		// URL-safe: the anon key travels in the realtime WebSocket's query string.
		*values[name] = base64.RawURLEncoding.EncodeToString(value)
	}
	return secrets, nil
}

// databasePasswordNames are the passwords of the services' database users. Projects created
// before these users have none in baseveo/.env: CompleteSecrets adds them.
var databasePasswordNames = []string{"API_DB_PASSWORD", "AUTH_DB_PASSWORD", "REALTIME_DB_PASSWORD"}

var passwordNames = append([]string{"POSTGRES_PASSWORD"}, databasePasswordNames...)

// secretNames is the order of baseveo/.env.
var secretNames = append(append([]string{}, passwordNames...), "JWT_SECRET", "ANON_KEY", "SERVICE_ROLE_KEY")

func (secrets *Secrets) byName() map[string]*string {
	return map[string]*string{
		"POSTGRES_PASSWORD":    &secrets.PostgresPassword,
		"API_DB_PASSWORD":      &secrets.APIDatabasePassword,
		"AUTH_DB_PASSWORD":     &secrets.AuthDatabasePassword,
		"REALTIME_DB_PASSWORD": &secrets.RealtimeDatabasePassword,
		"JWT_SECRET":           &secrets.JWTSecret,
		"ANON_KEY":             &secrets.AnonKey,
		"SERVICE_ROLE_KEY":     &secrets.ServiceRoleKey,
	}
}

// CompleteSecrets draws the database passwords that secrets lack, for a project created before
// the services had their own database users. It returns the completed secrets and the names it
// drew, empty when nothing was missing. The other secrets never change: a running stack
// depends on them.
func CompleteSecrets(secrets Secrets, random io.Reader) (Secrets, []string, error) {
	values := secrets.byName()
	var added []string
	for _, name := range databasePasswordNames {
		if *values[name] != "" {
			continue
		}
		password, err := drawPassword(random)
		if err != nil {
			return Secrets{}, nil, err
		}
		*values[name] = password
		added = append(added, name)
	}
	return secrets, added, nil
}

// EncodeAddedSecrets writes the lines that add the named secrets at the end of baseveo/.env.
func EncodeAddedSecrets(secrets Secrets, names []string) []byte {
	var buffer bytes.Buffer
	// The blank line also ends a last line written without its newline.
	buffer.WriteString("\n# Passwords of the database users the services connect as, added by baseveo.\n")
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
	for _, name := range secretNames {
		fmt.Fprintf(&buffer, "%s=%s\n", name, *values[name])
	}
	return buffer.Bytes()
}

// ParseSecrets reads an env file written by EncodeSecrets. The database passwords may be
// missing, in a project created before them: see CompleteSecrets.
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
	for _, name := range secretNames {
		if *values[name] == "" && !slices.Contains(databasePasswordNames, name) {
			return Secrets{}, fmt.Errorf("baseveo/.env has no %s", name)
		}
	}
	return secrets, nil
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
