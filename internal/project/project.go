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
	PostgresPassword string
	JWTSecret        string
	AnonKey          string
	ServiceRoleKey   string
}

// NewSecrets draws fresh secrets from random, crypto/rand.Reader in production.
func NewSecrets(random io.Reader) (Secrets, error) {
	draw := func(size int) ([]byte, error) {
		value := make([]byte, size)
		if _, err := io.ReadFull(random, value); err != nil {
			return nil, fmt.Errorf("generate secret: %w", err)
		}
		return value, nil
	}
	password, err := draw(24)
	if err != nil {
		return Secrets{}, err
	}
	values := make([]string, 3)
	for index := range values {
		value, err := draw(48)
		if err != nil {
			return Secrets{}, err
		}
		// URL-safe: the anon key travels in the realtime WebSocket's query string.
		values[index] = base64.RawURLEncoding.EncodeToString(value)
	}
	return Secrets{
		// Hex: the password is written into database URLs.
		PostgresPassword: hex.EncodeToString(password),
		JWTSecret:        values[0],
		AnonKey:          values[1],
		ServiceRoleKey:   values[2],
	}, nil
}

var secretNames = []string{"POSTGRES_PASSWORD", "JWT_SECRET", "ANON_KEY", "SERVICE_ROLE_KEY"}

func (secrets *Secrets) byName() map[string]*string {
	return map[string]*string{
		"POSTGRES_PASSWORD": &secrets.PostgresPassword,
		"JWT_SECRET":        &secrets.JWTSecret,
		"ANON_KEY":          &secrets.AnonKey,
		"SERVICE_ROLE_KEY":  &secrets.ServiceRoleKey,
	}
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

// ParseSecrets reads an env file written by EncodeSecrets.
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
		if *values[name] == "" {
			return Secrets{}, fmt.Errorf("baseveo/.env has no %s", name)
		}
	}
	return secrets, nil
}

// LocalAPIURL is the gateway of the local stack.
func LocalAPIURL(config Config) string {
	return "http://127.0.0.1:" + strconv.Itoa(config.API.Port)
}

// LocalDatabaseURL reaches the local stack's Postgres as its superuser.
func LocalDatabaseURL(config Config, secrets Secrets) string {
	address := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword("baseveo", secrets.PostgresPassword),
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
// names resolve in schema: the default search_path starts with "$user", and the stack's user
// is named baseveo like the services' internal schema, so a migration's CREATE TABLE todos
// would otherwise land in baseveo.todos, out of the API's reach.
func PoolConfig(databaseURL, schema string) (*pgxpool.Config, error) {
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	poolConfig.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize()
	return poolConfig, nil
}
