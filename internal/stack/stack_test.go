package stack_test

import (
	"context"
	"errors"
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
	Image string   `yaml:"image"`
	Build string   `yaml:"build"`
	Ports []string `yaml:"ports"`
}

type composeFile struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
}

func render(t *testing.T, images stack.Images) composeFile {
	t.Helper()
	rendered, err := stack.ComposeFile(project.NewConfig("notes"), images)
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

func TestTheComposeFilePublishesOnlyTheGatewayAndDatabaseOnTheLoopback(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	assert.Equal(t, []string{"127.0.0.1:54400:8000"}, parsed.Services["gateway"].Ports)
	assert.Equal(t, []string{"127.0.0.1:54401:5432"}, parsed.Services["postgres"].Ports)
	assert.Empty(t, parsed.Services["rest"].Ports)
	assert.Empty(t, parsed.Services["auth"].Ports)
	assert.Contains(t, parsed.Services, "meta")
	assert.Empty(t, parsed.Services["meta"].Ports)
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

func TestUpAndDownRunComposeOnTheProjectStack(t *testing.T) {
	tests := []struct {
		name   string
		action func(*stack.Stack) error
		want   []string
	}{
		{name: "up", action: func(s *stack.Stack) error { return s.Up(context.Background(), false) }, want: []string{"up", "--detach", "--wait"}},
		{name: "up with build", action: func(s *stack.Stack) error { return s.Up(context.Background(), true) }, want: []string{"up", "--detach", "--wait", "--build"}},
		{name: "down keeping data", action: func(s *stack.Stack) error { return s.Down(context.Background(), false) }, want: []string{"down"}},
		{name: "down deleting data", action: func(s *stack.Stack) error { return s.Down(context.Background(), true) }, want: []string{"down", "--volumes"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			docker := &recordingDocker{}
			local := stack.New("/app", project.NewConfig("notes"), docker)

			require.NoError(t, test.action(local))

			prefix := []string{"compose", "--project-name", "baseveo-notes", "--file", "/app/baseveo/.temp/docker-compose.yml", "--env-file", "/app/baseveo/.env"}
			assert.Equal(t, [][]string{append(prefix, test.want...)}, docker.commands)
		})
	}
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

func TestStatusReportsDockerFailures(t *testing.T) {
	docker := &recordingDocker{err: errors.New("docker is not running")}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	_, err := local.Status(context.Background())

	assert.ErrorContains(t, err, "docker is not running")
}
