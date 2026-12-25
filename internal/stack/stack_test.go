package stack_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// recordingDocker remembers the commands it was given and answers Capture with output.
type recordingDocker struct {
	commands [][]string
	output   []byte
	err      error
}

func (docker *recordingDocker) Run(_ context.Context, arguments ...string) error {
	docker.commands = append(docker.commands, arguments)
	return docker.err
}

func (docker *recordingDocker) Capture(_ context.Context, arguments ...string) ([]byte, error) {
	docker.commands = append(docker.commands, arguments)
	return docker.output, docker.err
}

type composeService struct {
	Image       string            `yaml:"image"`
	Build       string            `yaml:"build"`
	Ports       []string          `yaml:"ports"`
	Environment map[string]string `yaml:"environment"`
	Volumes     []string          `yaml:"volumes"`
	Healthcheck struct {
		Test []string `yaml:"test"`
	} `yaml:"healthcheck"`
}

type composeFile struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
}

func render(t *testing.T, images stack.Images) composeFile {
	t.Helper()
	return renderProfile(t, images, stack.ProfileFull)
}

func renderProfile(t *testing.T, images stack.Images, profile stack.Profile) composeFile {
	t.Helper()
	rendered, err := stack.ComposeFile(project.NewConfig("notes"), images, profile, nil)
	require.NoError(t, err)
	var parsed composeFile
	require.NoError(t, yaml.Unmarshal(rendered, &parsed))
	return parsed
}

func TestTheComposeFileUsesThePublishedImagesOfTheCLIVersion(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "v0.3.0"})

	assert.Equal(t, "baseveo-notes", parsed.Name)
	assert.Equal(t, "ghcr.io/baseveo/baseveo-gateway:v0.3.0", parsed.Services["gateway"].Image)
	assert.Equal(t, "ghcr.io/baseveo/baseveo-realtime:v0.3.0", parsed.Services["realtime"].Image)
}

func TestTheComposeFileBuildsFromSourcesWhenAsked(t *testing.T) {
	parsed := render(t, stack.Images{SourceFolder: "/work/my sources"})

	assert.Equal(t, "/work/my sources/baseveo-storage", parsed.Services["storage"].Build)
	assert.Empty(t, parsed.Services["storage"].Image)
}

func TestTheComposeFilePublishesOnlyTheGatewayStudioAndDatabaseOnTheLoopback(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	assert.Equal(t, []string{"127.0.0.1:54400:8000"}, parsed.Services["gateway"].Ports)
	assert.Equal(t, []string{"127.0.0.1:54401:5432"}, parsed.Services["postgres"].Ports)
	assert.Equal(t, []string{"127.0.0.1:54402:8080"}, parsed.Services["studio"].Ports)
	assert.Empty(t, parsed.Services["rest"].Ports)
	assert.Empty(t, parsed.Services["auth"].Ports)
	assert.Contains(t, parsed.Services, "meta")
	assert.Empty(t, parsed.Services["meta"].Ports)
}

func TestStudioCallsTheGatewayWithTheKeyOnItsServer(t *testing.T) {
	config := project.NewConfig("notes")
	config.Database.Schema = "shop"
	rendered, err := stack.ComposeFile(config, stack.Images{Tag: "latest"}, stack.ProfileFull, nil)
	require.NoError(t, err)
	var parsed composeFile
	require.NoError(t, yaml.Unmarshal(rendered, &parsed))

	studio := parsed.Services["studio"]

	assert.Equal(t, "ghcr.io/baseveo/baseveo-studio:latest", studio.Image)
	assert.Equal(t, map[string]string{
		"STUDIO_API_URL":   "http://gateway:8000",
		"SERVICE_ROLE_KEY": "${SERVICE_ROLE_KEY:?missing in baseveo/.env}",
		"STUDIO_SCHEMA":    "shop",
	}, studio.Environment)
}

func TestEachServiceConnectsToPostgresAsItsOwnUser(t *testing.T) {
	const loginRole = "postgres://baseveo_authenticator:${AUTHENTICATOR_DB_PASSWORD}@postgres:5432/baseveo?sslmode=disable"
	tests := []struct {
		service   string
		wantURL   string
		wantOwner string
	}{
		{service: "auth", wantURL: "postgres://baseveo_auth:${AUTH_DB_PASSWORD}@postgres:5432/baseveo?sslmode=disable"},
		{service: "rest", wantURL: loginRole, wantOwner: "postgres://baseveo_platform:${PLATFORM_DB_PASSWORD}@postgres:5432/baseveo?sslmode=disable"},
		{service: "realtime", wantURL: loginRole, wantOwner: "postgres://baseveo_realtime:${REALTIME_DB_PASSWORD}@postgres:5432/baseveo?sslmode=disable"},
		{service: "storage", wantURL: loginRole, wantOwner: "postgres://baseveo_platform:${PLATFORM_DB_PASSWORD}@postgres:5432/baseveo?sslmode=disable"},
		{service: "meta", wantURL: "postgres://baseveo_api:${API_DB_PASSWORD}@postgres:5432/baseveo?sslmode=disable"},
	}
	parsed := render(t, stack.Images{Tag: "latest"})
	for _, test := range tests {
		t.Run(test.service, func(t *testing.T) {
			environment := parsed.Services[test.service].Environment

			assert.Equal(t, test.wantURL, environment["DATABASE_URL"])
			assert.Equal(t, test.wantOwner, environment["OWNER_DATABASE_URL"])
		})
	}
}

func TestNoServiceGetsTheSuperuserPassword(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	for name, service := range parsed.Services {
		if name == "postgres" {
			continue
		}
		for variable, value := range service.Environment {
			assert.NotContains(t, value, "POSTGRES_PASSWORD", "%s %s", name, variable)
		}
	}
}

func TestTheGatewayGetsEveryServiceSecret(t *testing.T) {
	gateway := render(t, stack.Images{Tag: "latest"}).Services["gateway"]

	for _, name := range []string{"AUTH", "REST", "REALTIME", "STORAGE", "META"} {
		variable := name + "_SERVICE_SECRET"
		assert.Equal(t, "${"+variable+":?missing in baseveo/.env}", gateway.Environment[variable])
	}
}

func TestEachServiceGetsOnlyItsOwnGatewaySecret(t *testing.T) {
	tests := []struct {
		service string
		want    string
	}{
		{service: "auth", want: "AUTH_SERVICE_SECRET"},
		{service: "rest", want: "REST_SERVICE_SECRET"},
		{service: "realtime", want: "REALTIME_SERVICE_SECRET"},
		{service: "storage", want: "STORAGE_SERVICE_SECRET"},
		{service: "meta", want: "META_SERVICE_SECRET"},
	}
	parsed := render(t, stack.Images{Tag: "latest"})
	for _, test := range tests {
		t.Run(test.service, func(t *testing.T) {
			environment := parsed.Services[test.service].Environment

			assert.Equal(t, "${"+test.want+":?missing in baseveo/.env}", environment["GATEWAY_SECRET"])
			assert.Len(t, secretsIn(environment), 1)
		})
	}
}

// secretsIn lists the service secrets an environment refers to, whatever the variable.
func secretsIn(environment map[string]string) []string {
	var found []string
	for _, value := range environment {
		if strings.Contains(value, "_SERVICE_SECRET") {
			found = append(found, value)
		}
	}
	return found
}

// Only auth signs access tokens: a service that only verifies them must not be able to forge one.
func TestOnlyAuthGetsTheTokenSigningKey(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	for name, service := range parsed.Services {
		for variable, value := range service.Environment {
			if name == "auth" && variable == "JWT_SIGNING_KEY" {
				continue
			}
			assert.NotContains(t, value, "JWT_SIGNING_KEY", "%s %s", name, variable)
		}
	}
	assert.Equal(t, "${JWT_SIGNING_KEY:?missing in baseveo/.env}", parsed.Services["auth"].Environment["JWT_SIGNING_KEY"])
}

func TestOnlyAuthGetsTheMFAKeys(t *testing.T) {
	tests := []struct {
		name     string
		variable string
		expected string
	}{
		{name: "the key every project has", variable: "MFA_ENCRYPTION_KEY", expected: "${MFA_ENCRYPTION_KEY:?missing in baseveo/.env}"},
		{name: "the other keys of a rotation", variable: "MFA_ENCRYPTION_KEYS", expected: "${MFA_ENCRYPTION_KEYS:-}"},
		{name: "the key that encrypts during a rotation", variable: "MFA_ENCRYPTION_KEY_ID", expected: "${MFA_ENCRYPTION_KEY_ID:-}"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed := render(t, stack.Images{Tag: "latest"})

			for name, service := range parsed.Services {
				for variable, value := range service.Environment {
					if name == "auth" && variable == test.variable {
						continue
					}
					assert.NotContains(t, value, "${"+test.variable+":", "%s %s", name, variable)
				}
			}
			assert.Equal(t, test.expected, parsed.Services["auth"].Environment[test.variable])
		})
	}
}

func TestOnlyTheGatewayGetsTheApplicationKeys(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	for name, service := range parsed.Services {
		for variable, value := range service.Environment {
			if name != "gateway" {
				assert.NotContains(t, value, "SSR_APPLICATION_KEY", "%s %s", name, variable)
			}
		}
	}
	assert.Equal(t, "local:${SSR_APPLICATION_KEY:?missing in baseveo/.env}${SSR_APPLICATION_KEYS:+,$SSR_APPLICATION_KEYS}",
		parsed.Services["gateway"].Environment["SSR_APPLICATION_KEYS"])
}

func TestAnonymousSignInIsOffUnlessTheProjectTurnsItOn(t *testing.T) {
	config := project.NewConfig("notes")
	off, err := stack.ComposeFile(config, stack.Images{Tag: "latest"}, stack.ProfileFull, nil)
	require.NoError(t, err)
	config.Auth.AnonymousSignIn = true

	on, err := stack.ComposeFile(config, stack.Images{Tag: "latest"}, stack.ProfileFull, nil)

	require.NoError(t, err)
	assert.Contains(t, string(off), `ANONYMOUS_SIGN_IN_ENABLED: "false"`)
	assert.Contains(t, string(on), `ANONYMOUS_SIGN_IN_ENABLED: "true"`)
}

func TestTokenVerifyingServicesGetThePublicKeys(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	for _, name := range []string{"gateway", "realtime", "auth"} {
		assert.Equal(t, "${JWT_PUBLIC_KEYS:?missing in baseveo/.env}", parsed.Services[name].Environment["JWT_PUBLIC_KEYS"], name)
	}
}

func TestPostgresGetsThePasswordsTheUsersScriptRequires(t *testing.T) {
	postgres := render(t, stack.Images{Tag: "latest"}).Services["postgres"]

	for _, name := range []string{"API_DB_PASSWORD", "AUTH_DB_PASSWORD", "REALTIME_DB_PASSWORD", "AUTHENTICATOR_DB_PASSWORD", "PLATFORM_DB_PASSWORD"} {
		assert.Contains(t, string(stack.UsersScript), "${"+name+":?", name)
		assert.Equal(t, "${"+name+":?missing in baseveo/.env}", postgres.Environment[name])
	}
}

func TestPostgresMountsTheUsersScriptFolderAsItsInitScripts(t *testing.T) {
	postgres := render(t, stack.Images{Tag: "latest"}).Services["postgres"]
	local := stack.New("/app", project.NewConfig("notes"), &recordingDocker{})

	assert.Contains(t, postgres.Volumes, "./postgres/initdb:/docker-entrypoint-initdb.d:ro")
	assert.Equal(t, "/app/baseveo/.temp/postgres/initdb/10-baseveo-users.sh", local.UsersScriptPath())
}

func TestPostgresIsHealthyOnlyOnceItListensOverTCP(t *testing.T) {
	postgres := render(t, stack.Images{Tag: "latest"}).Services["postgres"]

	assert.Contains(t, strings.Join(postgres.Healthcheck.Test, " "), "pg_isready -h 127.0.0.1 ")
}

func TestTagForMatchesTheCLIVersion(t *testing.T) {
	tests := []struct {
		version string
		want    string
	}{
		{version: "dev", want: "latest"},
		{version: "", want: "latest"},
		{version: "v0.3.0", want: "v0.3.0"},
	}
	for _, test := range tests {
		t.Run(test.version, func(t *testing.T) {
			assert.Equal(t, test.want, stack.TagFor(test.version))
		})
	}
}

// onProjectStack prefixes each command with the compose flags of the notes project under /app.
func onProjectStack(commands ...[]string) [][]string {
	prefix := []string{"compose", "--project-name", "baseveo-notes", "--file", "/app/baseveo/.temp/docker-compose.yml", "--env-file", "/app/baseveo/.env"}
	prefixed := make([][]string, 0, len(commands))
	for _, command := range commands {
		prefixed = append(prefixed, append(append([]string{}, prefix...), command...))
	}
	return prefixed
}

func TestUpAndDownRunComposeOnTheProjectStack(t *testing.T) {
	startPostgres := []string{"up", "--detach", "--wait", "--wait-timeout", "180", "--remove-orphans", "postgres"}
	createUsers := []string{"exec", "-T", "--env", "PGOPTIONS=-c client_min_messages=warning", "postgres", "bash", "/docker-entrypoint-initdb.d/10-baseveo-users.sh"}
	tests := []struct {
		name   string
		action func(*stack.Stack) error
		want   [][]string
	}{
		{
			name:   "up creates the database users before the services start",
			action: func(s *stack.Stack) error { return s.Up(context.Background(), false) },
			want:   onProjectStack(startPostgres, createUsers, []string{"up", "--detach", "--wait", "--wait-timeout", "180"}),
		},
		{
			name:   "up with build",
			action: func(s *stack.Stack) error { return s.Up(context.Background(), true) },
			want:   onProjectStack(startPostgres, createUsers, []string{"up", "--detach", "--wait", "--wait-timeout", "180", "--build"}),
		},
		{
			name:   "down keeping data",
			action: func(s *stack.Stack) error { return s.Down(context.Background(), false) },
			want:   onProjectStack([]string{"down"}),
		},
		{
			name:   "down deleting data",
			action: func(s *stack.Stack) error { return s.Down(context.Background(), true) },
			want:   onProjectStack([]string{"down", "--volumes"}),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			docker := &recordingDocker{}
			local := stack.New("/app", project.NewConfig("notes"), docker)

			require.NoError(t, test.action(local))

			assert.Equal(t, test.want, docker.commands)
		})
	}
}

func TestUpStartsNoServiceWhenPostgresFails(t *testing.T) {
	docker := &recordingDocker{err: errors.New("port already in use")}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	err := local.Up(context.Background(), false)

	require.ErrorContains(t, err, "port already in use")
	assert.Len(t, docker.commands, 1)
}

func TestStatusReadsComposeOutput(t *testing.T) {
	docker := &recordingDocker{output: []byte(`{"Service":"gateway","State":"running","Health":""}
{"Service":"postgres","State":"running","Health":"healthy"}
`)}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	states, err := local.Status(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []stack.ServiceState{
		{Service: "gateway", State: "running"},
		{Service: "postgres", State: "running", Health: "healthy"},
	}, states)
}

func TestAnImageThatWasBuiltAgainIsFoundByItsName(t *testing.T) {
	docker := &recordingDocker{output: []byte("baseveo-notes-functions\n")}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	image, err := local.ImageOf(context.Background(), stack.ServiceState{ID: "7ec11e9c", Image: "sha256:2bb1e31d"})

	require.NoError(t, err)
	assert.Equal(t, "baseveo-notes-functions", image)
	assert.Equal(t, [][]string{{"inspect", "--format", "{{.Config.Image}}", "7ec11e9c"}}, docker.commands)
}

func TestStatusReportsDockerFailures(t *testing.T) {
	docker := &recordingDocker{err: errors.New("docker is not running")}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	_, err := local.Status(context.Background())

	assert.ErrorContains(t, err, "docker is not running")
}
