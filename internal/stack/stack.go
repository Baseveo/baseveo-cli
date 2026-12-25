// Package stack runs a project's local Baseveo stack with Docker Compose.
package stack

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/baseveo/baseveo-cli/internal/project"
)

// Registry holds the published service images.
const Registry = "ghcr.io/baseveo"

//go:embed compose.yaml.tmpl
var composeTemplate string

var parsedTemplate = template.Must(template.New("compose").Parse(composeTemplate))

// UsersScript creates the non-superuser database users the services connect as. It is a copy of
// baseveo-infra/compose/postgres/initdb/10-baseveo-users.sh: the two stay identical.
//
//go:embed 10-baseveo-users.sh
var UsersScript []byte

const usersScriptName = "10-baseveo-users.sh"

// usersScriptInContainer is where the Compose file mounts UsersScript in the postgres container.
const usersScriptInContainer = "/docker-entrypoint-initdb.d/" + usersScriptName

// Images says where the service images come from.
type Images struct {
	// Tag of the published images, such as v0.1.0; latest for a development CLI.
	Tag string
	// SourceFolder, when set, holds the baseveo-<service> repositories to build the images from
	// instead of pulling them.
	SourceFolder string
}

// Functions says how the stack runs edge functions; nil without them.
type Functions struct {
	// AppArmor is the profile of their container: "unconfined" where Docker has no AppArmor.
	AppArmor string
}

//go:embed functions-seccomp.json
var functionsSeccomp []byte

//go:embed functions-apparmor.profile
var functionsAppArmor []byte

// FunctionsImage is the published image of the service of edge functions, whose Deno bundles too.
func FunctionsImage(images Images) string {
	return fmt.Sprintf("%s/baseveo-functions:%s", Registry, images.Tag)
}

// TagFor gives the image tag matching a CLI version, so a CLI runs the services it was released with.
func TagFor(version string) string {
	if version == "" || version == "dev" {
		return "latest"
	}
	return version
}

type composeValues struct {
	ProjectID    string
	Name         string
	APIPort      int
	DatabasePort int
	StudioPort   int
	Schema       string
	// AnonymousSignIn is auth's ANONYMOUS_SIGN_IN_ENABLED.
	AnonymousSignIn bool
	Profile         Profile
	images          Images
	functions       *Functions
}

// Functions tells the template whether the project has edge functions.
func (values composeValues) Functions() bool { return values.functions != nil }

// AppArmor is the AppArmor profile of the service of edge functions.
func (values composeValues) AppArmor() string { return values.functions.AppArmor }

// FunctionsImage writes the image or build line of the service of edge functions, whose sources are
// in baseveo-infra until its own repository exists.
func (values composeValues) FunctionsImage() string {
	if values.images.SourceFolder != "" {
		return "    build: " + quote(filepath.Join(values.images.SourceFolder, "baseveo-infra", "services", "functions"))
	}
	return "    image: " + FunctionsImage(values.images)
}

// Image writes the image or build line of a service, indented for the template.
func (values composeValues) Image(service string) string {
	if values.images.SourceFolder != "" {
		return "    build: " + quote(filepath.Join(values.images.SourceFolder, "baseveo-"+service))
	}
	return fmt.Sprintf("    image: %s/baseveo-%s:%s", Registry, service, values.images.Tag)
}

// Runs tells the template whether the profile has the service.
func (values composeValues) Runs(service string) bool {
	return values.Profile.Runs(service)
}

// quote writes a YAML double-quoted string; JSON strings are valid YAML.
func quote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		// A string always encodes.
		panic(err)
	}
	return string(encoded)
}

// Name is the Compose project name of a Baseveo project: its containers and volumes start with it.
func Name(config project.Config) string {
	return "baseveo-" + config.ProjectID
}

// ComposeFile renders the Compose file of the project's stack, with the services of profile, and the
// one of edge functions when functions is not nil: it belongs to no profile.
func ComposeFile(config project.Config, images Images, profile Profile, functions *Functions) ([]byte, error) {
	var buffer bytes.Buffer
	err := parsedTemplate.Execute(&buffer, composeValues{
		ProjectID:       config.ProjectID,
		Name:            Name(config),
		APIPort:         config.API.Port,
		DatabasePort:    config.Database.Port,
		StudioPort:      project.StudioPort(config),
		Schema:          config.Database.Schema,
		AnonymousSignIn: config.Auth.AnonymousSignIn,
		Profile:         profile,
		images:          images,
		functions:       functions,
	})
	if err != nil {
		return nil, fmt.Errorf("render compose file: %w", err)
	}
	return buffer.Bytes(), nil
}

// Docker runs docker commands. Output and errors of long commands go to the user's terminal;
// Capture returns the standard output instead.
type Docker interface {
	Run(ctx context.Context, arguments ...string) error
	Capture(ctx context.Context, arguments ...string) ([]byte, error)
}

// Stack is the local stack of one project.
type Stack struct {
	root   string
	config project.Config
	docker Docker
}

// New returns the stack of the project under root.
func New(root string, config project.Config, docker Docker) *Stack {
	return &Stack{root: root, config: config, docker: docker}
}

// ComposePath is where Start writes the Compose file, under the project's temporary folder.
func (stack *Stack) ComposePath() string {
	return filepath.Join(stack.root, filepath.FromSlash(project.TemporaryFolder), "docker-compose.yml")
}

// UsersScriptPath is where Start writes UsersScript, in the folder the Compose file mounts as the
// postgres image's init scripts.
func (stack *Stack) UsersScriptPath() string {
	return filepath.Join(filepath.Dir(stack.ComposePath()), "postgres", "initdb", usersScriptName)
}

func (stack *Stack) compose(arguments ...string) []string {
	return append([]string{
		"compose",
		"--project-name", Name(stack.config),
		"--file", stack.ComposePath(),
		"--env-file", filepath.Join(stack.root, filepath.FromSlash(project.SecretsFile)),
	}, arguments...)
}

// readyTimeout is how many seconds Up waits for the services, images pulled or built. One that is
// still not ready is unhealthy a little sooner: two and a half minutes after its start.
const readyTimeout = "180"

// Up starts the stack from the Compose file at ComposePath and waits until every service is
// ready. build rebuilds images from sources.
//
// The services that a larger profile left running are no longer in the Compose file: they are
// removed first, before their database users are closed. Their data stays in the volumes.
//
// Postgres only runs its init scripts on an empty volume. So Up starts Postgres alone and runs
// UsersScript again before the services connect: it creates the users on a volume made before
// them, and sets their passwords to those of baseveo/.env. The script is idempotent.
func (stack *Stack) Up(ctx context.Context, build bool) error {
	if err := stack.docker.Run(ctx, stack.compose("up", "--detach", "--wait", "--wait-timeout", readyTimeout, "--remove-orphans", "postgres")...); err != nil {
		return err
	}
	// Captured: psql reports every statement, which tells the user nothing. Its notices on an
	// existing volume ("already exists, skipping") are silenced too; errors still show.
	createUsers := stack.compose("exec", "-T", "--env", "PGOPTIONS=-c client_min_messages=warning", "postgres", "bash", usersScriptInContainer)
	if _, err := stack.docker.Capture(ctx, createUsers...); err != nil {
		return fmt.Errorf("create the database users: %w", err)
	}
	arguments := []string{"up", "--detach", "--wait", "--wait-timeout", readyTimeout}
	if build {
		arguments = append(arguments, "--build")
	}
	if err := stack.docker.Run(ctx, stack.compose(arguments...)...); err != nil {
		return fmt.Errorf("the stack is not ready, its logs tell why (docker compose --project-name %s logs): %w", Name(stack.config), err)
	}
	return nil
}

// Down stops the stack. With deleteData, its database and files are deleted too.
func (stack *Stack) Down(ctx context.Context, deleteData bool) error {
	arguments := []string{"down"}
	if deleteData {
		arguments = append(arguments, "--volumes")
	}
	return stack.docker.Run(ctx, stack.compose(arguments...)...)
}

// ServiceState is the state of one container of the stack.
type ServiceState struct {
	ID      string `json:"ID"`
	Service string `json:"Service"`
	State   string `json:"State"`
	Health  string `json:"Health"`
	Image   string `json:"Image"`
}

// Status lists the stack's containers, empty when it is stopped.
func (stack *Stack) Status(ctx context.Context) ([]ServiceState, error) {
	output, err := stack.docker.Capture(ctx, stack.compose("ps", "--all", "--format", "json")...)
	if err != nil {
		return nil, err
	}
	return ParseStatus(output)
}

// ImageOf names the image of a running service. After a new build that changed nothing, compose keeps
// the container and lists the identifier of an image that is gone: the name still works.
func (stack *Stack) ImageOf(ctx context.Context, state ServiceState) (string, error) {
	if !strings.HasPrefix(state.Image, "sha256:") {
		return state.Image, nil
	}
	name, err := stack.docker.Capture(ctx, "inspect", "--format", "{{.Config.Image}}", state.ID)
	return strings.TrimSpace(string(name)), err
}

// ParseStatus reads docker compose ps --format json, which writes one JSON object per line.
func ParseStatus(output []byte) ([]ServiceState, error) {
	var states []ServiceState
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var state ServiceState
		if err := json.Unmarshal([]byte(line), &state); err != nil {
			return nil, fmt.Errorf("read docker compose status: %w", err)
		}
		states = append(states, state)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read docker compose status: %w", err)
	}
	return states, nil
}
