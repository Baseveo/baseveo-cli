//go:build integration

package command_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/command"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// sourceFolder holds the baseveo-<service> and baseveo-infra repositories that these tests need.
func sourceFolder(t *testing.T) string {
	t.Helper()
	folder := os.Getenv("BASEVEO_CLI_TEST_SOURCE")
	if folder == "" {
		t.Skip("requires Docker Compose and BASEVEO_CLI_TEST_SOURCE")
	}
	return folder
}

// composeServices lists the active services of a Compose file, with their readiness commands.
func composeServices(t *testing.T, file string, profile stack.Profile) map[string][]string {
	t.Helper()
	// Without interpolation: no secret is needed. Compose then lists the services of every profile.
	config := exec.CommandContext(t.Context(), "docker", "compose", "--project-name", "parity", "--file", file, "config", "--no-interpolate", "--format", "json") //nolint:gosec // the test's own arguments
	var problems bytes.Buffer
	config.Stderr = &problems
	output, err := config.Output()
	require.NoError(t, err, problems.String())
	var parsed struct {
		Services map[string]struct {
			Profiles    []string `json:"profiles"`
			Healthcheck struct {
				Test []string `json:"test"`
			} `json:"healthcheck"`
		} `json:"services"`
	}
	require.NoError(t, json.Unmarshal(output, &parsed))
	services := map[string][]string{}
	for name, service := range parsed.Services {
		if len(service.Profiles) == 0 || slices.Contains(service.Profiles, string(profile)) {
			services[name] = service.Healthcheck.Test
		}
	}
	return services
}

func TestTheProfilesAreThoseOfInfra(t *testing.T) {
	infra := filepath.Join(sourceFolder(t), "baseveo-infra", "compose")
	script, err := os.ReadFile(filepath.Join(infra, "postgres", "initdb", "10-baseveo-users.sh")) //nolint:gosec // the tester's own checkout
	require.NoError(t, err)
	assert.Equal(t, string(script), string(stack.UsersScript), "10-baseveo-users.sh differs from baseveo-infra")
	for _, profile := range stack.Profiles {
		t.Run(string(profile), func(t *testing.T) {
			rendered, err := stack.ComposeFile(project.NewConfig("parity"), stack.Images{Tag: "latest"}, profile, nil)
			require.NoError(t, err)
			file := filepath.Join(t.TempDir(), "docker-compose.yml")
			require.NoError(t, os.WriteFile(file, rendered, 0o600))

			local := composeServices(t, file, profile)
			server := composeServices(t, filepath.Join(infra, "docker-compose.yml"), profile)

			// The CLI runs the users script itself. Postgres has its own check on each side.
			delete(server, "database-users")
			delete(server, "postgres")
			delete(local, "postgres")
			assert.Equal(t, server, local)
		})
	}
}

// localStack is a disposable project whose services are built from sources.
type localStack struct {
	t       *testing.T
	root    string
	source  string
	config  project.Config
	secrets project.Secrets
	docker  stack.ExecDocker
	// variables are the environment variables of the commands.
	variables map[string]string
}

func newLocalStack(t *testing.T) *localStack {
	t.Helper()
	source := sourceFolder(t)
	config := project.NewConfig("profiles-" + strings.ToLower(rand.Text()[:12]))
	// Studio takes the API's port + 2.
	config.API.Port = freePort(t, 0, 2)
	config.Database.Port = freePort(t)
	secrets, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)
	files, err := project.Scaffold(config, secrets)
	require.NoError(t, err)
	local := &localStack{t: t, root: t.TempDir(), source: source, config: config, secrets: secrets, docker: stack.ExecDocker{Output: os.Stderr}}
	require.NoError(t, project.Write(local.root, files))
	t.Cleanup(func() {
		// The images were built for this project only.
		arguments := []string{"compose", "--project-name", stack.Name(config), "down", "--volumes", "--remove-orphans", "--rmi", "all"}
		assert.NoError(t, local.docker.Run(context.Background(), arguments...))
	})
	return local
}

// freePort finds a port that is free, and whose neighbours at the given offsets are too.
func freePort(t *testing.T, offsets ...int) int {
	t.Helper()
	for range 50 {
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		port := listener.Addr().(*net.TCPAddr).Port
		require.NoError(t, listener.Close())
		if port > 65000 || slices.ContainsFunc(offsets, func(offset int) bool { return !isFree(t, port+offset) }) {
			continue
		}
		return port
	}
	t.Fatal("no free port")
	return 0
}

func isFree(t *testing.T, port int) bool {
	t.Helper()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		return false
	}
	require.NoError(t, listener.Close())
	return true
}

func (local *localStack) run(arguments ...string) (string, error) {
	var output bytes.Buffer
	err := command.Run(local.t.Context(), command.Environment{
		Version:          "dev",
		Stdin:            strings.NewReader(""),
		Stdout:           &output,
		Stderr:           io.Discard,
		Docker:           local.docker,
		Now:              time.Now,
		Random:           rand.Reader,
		Getenv:           func(name string) string { return local.variables[name] },
		WorkingDirectory: local.root,
	}, arguments)
	return output.String(), err
}

func (local *localStack) start(profile stack.Profile) {
	local.t.Helper()
	_, err := local.run("start", "--profile", string(profile), "--source", local.source)
	require.NoError(local.t, err)
	states, err := stack.New(local.root, local.config, local.docker).Status(local.t.Context())
	require.NoError(local.t, err)
	var ready []string
	for _, state := range states {
		if state.State == "running" && state.Health == "healthy" {
			ready = append(ready, state.Service)
		}
	}
	assert.ElementsMatch(local.t, append(profile.Services(), "postgres"), ready)
}

// call sends one request through the gateway, without any retry: start promises that the first
// one works.
func (local *localStack) call(method, path, key, body string) (int, string) {
	local.t.Helper()
	request, err := http.NewRequestWithContext(local.t.Context(), method, project.LocalAPIURL(local.config)+path, strings.NewReader(body))
	require.NoError(local.t, err)
	request.Header.Set("apikey", key)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	require.NoError(local.t, err)
	content, err := io.ReadAll(response.Body)
	require.NoError(local.t, errors.Join(err, response.Body.Close()))
	return response.StatusCode, string(content)
}

const account = `{"email":"alice@example.com","password":"correct horse battery"}`

func (local *localStack) signIn() {
	local.t.Helper()
	status, body := local.call(http.MethodPost, "/auth/v1/token?grant_type=password", local.secrets.AnonKey, account)
	require.Equal(local.t, http.StatusOK, status, body)
}

// checkRoutes asks each service whether it is ready, or left out.
func (local *localStack) checkRoutes(profile stack.Profile) {
	local.t.Helper()
	for _, service := range []string{"auth", "rest", "realtime", "storage", "meta"} {
		status, body := local.call(http.MethodGet, "/"+service+"/v1/readyz", local.secrets.ServiceRoleKey, "")
		if profile.Runs(service) {
			assert.Equal(local.t, http.StatusOK, status, "%s: %s", service, body)
			continue
		}
		assert.Equal(local.t, http.StatusNotFound, status, "%s: %s", service, body)
		assert.Contains(local.t, body, "service_disabled", service)
	}
}

func TestChangingTheProfileKeepsTheData(t *testing.T) {
	t.Parallel()
	local := newLocalStack(t)
	key := local.secrets.ServiceRoleKey
	migration := filepath.Join(local.root, project.MigrationsFolder, "20261224000000_notes.sql")
	require.NoError(t, os.WriteFile(migration, []byte("CREATE TABLE notes (id int PRIMARY KEY, title text);\nGRANT ALL ON notes TO service_role;\n"), 0o600))

	local.start(stack.ProfileAuth)
	local.checkRoutes(stack.ProfileAuth)
	status, body := local.call(http.MethodPost, "/auth/v1/signup", local.secrets.AnonKey, account)
	require.Less(t, status, 300, body)
	for _, arguments := range [][]string{{"db", "push", "--yes"}, {"db", "dump"}, {"gen", "types"}} {
		_, err := local.run(arguments...)
		require.ErrorIs(t, err, command.ErrNoProjectDatabase, arguments)
	}

	local.start(stack.ProfileFull)
	local.checkRoutes(stack.ProfileFull)
	local.signIn()
	_, err := local.run("db", "push", "--yes")
	require.NoError(t, err)
	status, body = local.call(http.MethodPost, "/rest/v1/notes", key, `{"id":1,"title":"kept"}`)
	require.Equal(t, http.StatusCreated, status, body)

	for _, profile := range []stack.Profile{stack.ProfileAPI, stack.ProfileAuth, stack.ProfileBackend} {
		local.start(profile)
		local.checkRoutes(profile)
		local.signIn()
		if !profile.Runs("rest") {
			continue
		}
		status, body = local.call(http.MethodGet, "/rest/v1/notes?select=title", key, "")
		assert.Equal(t, http.StatusOK, status, body)
		assert.JSONEq(t, `[{"title":"kept"}]`, body)
	}

	// Without a name, db reset keeps the profile, and a wrong one deletes nothing.
	_, err = local.run("db", "reset", "--yes", "--profile", "small")
	require.ErrorContains(t, err, "unknown profile")
	status, body = local.call(http.MethodGet, "/rest/v1/notes?select=title", key, "")
	require.Equal(t, http.StatusOK, status)
	require.JSONEq(t, `[{"title":"kept"}]`, body)
	_, err = local.run("db", "reset", "--yes", "--source", local.source)
	require.NoError(t, err)
	local.checkRoutes(stack.ProfileBackend)
	output, err := local.run("status")
	require.NoError(t, err)
	assert.Contains(t, output, "Profile: backend")
}

func TestStartWaitsForASlowServiceAndReportsABrokenOne(t *testing.T) {
	t.Parallel()
	local := newLocalStack(t)
	const held = 6 * time.Second
	local.start(stack.ProfileAuth)
	name := stack.Name(local.config)
	require.NoError(t, local.docker.Run(t.Context(), "compose", "--project-name", name, "rm", "--stop", "--force", "auth", "gateway"))

	// Every service takes this lock to migrate: while another session holds it, none is ready.
	begun := time.Now()
	require.NoError(t, local.docker.Run(t.Context(), "exec", "--detach", name+"-postgres-1",
		"psql", "-X", "-U", "baseveo", "-d", "baseveo", "-c", "BEGIN; SELECT pg_advisory_xact_lock(7301412000); SELECT pg_sleep(6)"))
	require.Eventually(t, func() bool {
		output, err := local.docker.Capture(t.Context(), "exec", name+"-postgres-1", "psql", "-XAt", "-U", "baseveo", "-d", "baseveo",
			"-c", "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND granted")
		return err == nil && strings.TrimSpace(string(output)) == "1"
	}, 5*time.Second, 100*time.Millisecond)
	local.start(stack.ProfileAPI)
	assert.GreaterOrEqual(t, time.Since(begun), held-time.Second, "start did not wait for the migrations")
	local.checkRoutes(stack.ProfileAPI)

	// A service with a value it refuses: start fails in a bounded time, without showing the value.
	const broken = "too-short"
	file := filepath.Join(local.root, project.SecretsFile)
	content, err := os.ReadFile(file) //nolint:gosec // fixture under t.TempDir
	require.NoError(t, err)
	content = bytes.ReplaceAll(content, []byte(local.secrets.RestServiceSecret), []byte(broken))
	require.NoError(t, os.WriteFile(file, content, 0o600)) //nolint:gosec // fixture under t.TempDir
	begun = time.Now()
	output, err := local.run("start", "--profile", "api", "--source", local.source)
	require.ErrorContains(t, err, "docker compose --project-name "+name+" logs")
	assert.Less(t, time.Since(begun), 3*time.Minute)
	assert.NotContains(t, err.Error()+output, broken)
}
