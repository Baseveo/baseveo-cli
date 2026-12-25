//go:build integration

package command_test

import (
	"crypto/rand"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/command"
	"github.com/baseveo/baseveo-cli/internal/functions"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

func (local *localStack) write(file, content string) {
	local.t.Helper()
	path := filepath.Join(local.root, filepath.FromSlash(functions.Folder), filepath.FromSlash(file))
	require.NoError(local.t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(local.t, os.WriteFile(path, []byte(content), 0o600))
}

func (local *localStack) addSetting(line string) {
	local.t.Helper()
	file, err := os.OpenFile(filepath.Join(local.root, project.SecretsFile), os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(local.t, err)
	_, err = file.WriteString("\n" + line + "\n")
	require.NoError(local.t, errors.Join(err, file.Close()))
}

func (local *localStack) must(arguments ...string) string {
	local.t.Helper()
	output, err := local.run(arguments...)
	require.NoError(local.t, err, output)
	return output
}

// The path of issue baseveo-cli#13, on a machine that can isolate functions: create, deploy two
// versions, go back, fail without harm, and find everything again after a restart and a reset.
func TestFunctionsFromTheFirstFileToTheRollbackProfile(t *testing.T) {
	t.Parallel()
	local := newLocalStack(t)
	key := local.secrets.AnonKey
	call := func(name string) string {
		status, body := local.call(http.MethodPost, "/functions/v1/"+name, key, "")
		return http.StatusText(status) + " " + body
	}
	seccomp, err := os.ReadFile(filepath.Join(local.source, "baseveo-infra", "services", "functions", "docker", "seccomp.json")) //nolint:gosec // the tester's own checkout
	require.NoError(t, err)

	const deployKey = "a-deploy-key-for-this-test-only-0123456789"
	local.addSetting("FUNCTIONS_DEPLOY_KEYS=ci:" + deployKey)
	local.must("functions", "new", "hello", "--access", "key")
	local.must("functions", "new", "hook", "--access", "public")
	_, err = local.run("functions", "deploy")
	require.ErrorIs(t, err, command.ErrStackStopped)
	_, err = local.run("start", "--profile", "api", "--source", local.source)
	require.NoError(t, err)
	written, err := os.ReadFile(filepath.Join(local.root, project.TemporaryFolder, "functions-seccomp.json")) //nolint:gosec // fixture under t.TempDir
	require.NoError(t, err)
	assert.Equal(t, string(seccomp), string(written), "functions-seccomp.json differs from baseveo-infra")

	local.write("hook/.env", "WEBHOOK_SECRET=s3cret\n")
	local.must("functions", "deploy")
	assert.Contains(t, call("hello"), `{"message":"Hello visitor"}`)
	assert.Equal(t, "Unauthorized wrong signature", call("hook"), "the local secret reaches the function")

	// Version 2 has a package, a file and its shared code. The bundle is made with the image that runs.
	local.write("_shared/b.ts", "export const b = 'shared'")
	local.write("hello/assets/a.txt", "asset")
	local.write("hello/index.ts", "import { z } from 'npm:zod@4.1.12'\nimport { b } from '../_shared/b.ts'\n"+
		"export default () => { console.log('called'); return Response.json([z.string().parse(b), Deno.readTextFileSync('./assets/a.txt'), Deno.env.get('TOKEN')]) }")
	local.must("functions", "deploy", "hello")
	assert.Equal(t, `OK ["shared","asset",null]`, call("hello"))
	assert.FileExists(t, filepath.Join(local.root, functions.Folder, functions.LockFile))
	require.Eventually(t, func() bool { return strings.Contains(local.must("functions", "logs", "hello"), "| called") }, 10*time.Second, 200*time.Millisecond)

	// A version that does not start leaves the active one.
	local.write("hello/index.ts", "throw new Error('not today')")
	_, err = local.run("functions", "deploy", "hello")
	require.ErrorContains(t, err, "not today")
	assert.Equal(t, `OK ["shared","asset",null]`, call("hello"))

	assert.Contains(t, local.must("functions", "rollback", "hello"), "version 1 instead of 2")
	require.Eventually(t, func() bool { return strings.Contains(call("hello"), "Hello visitor") }, 5*time.Second, 200*time.Millisecond)
	local.must("functions", "rollback", "hello", "--version", "2")

	// Functions, versions and secrets outlive a restart.
	local.must("stop")
	local.must("start", "--profile", "api", "--source", local.source)
	assert.Equal(t, `OK ["shared","asset",null]`, call("hello"))
	assert.Equal(t, "Unauthorized wrong signature", call("hook"))

	// db reset empties everything, then deploys the files of the project, whose triggers it can use.
	local.write("hello/index.ts", "export default async (request) => { console.log(await request.text()); return new Response('reset') }")
	migration := filepath.Join(local.root, project.MigrationsFolder, "20261224000000_notes.sql")
	require.NoError(t, os.WriteFile(migration, []byte("CREATE TABLE notes (title text);\n"+
		"CREATE TRIGGER call AFTER INSERT ON notes FOR EACH ROW EXECUTE FUNCTION baseveo_functions.call_on_change('hello');\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(local.root, project.SeedFile), []byte("INSERT INTO notes VALUES ('from the seed');\n"), 0o600))
	local.must("db", "reset", "--yes", "--source", local.source)
	assert.Equal(t, "OK reset", call("hello"))
	require.Eventually(t, func() bool { return strings.Contains(local.must("functions", "logs", "hello"), "from the seed") }, 10*time.Second, 200*time.Millisecond)
	assert.NotContains(t, local.must("functions", "versions", "hello"), "\n2 ")

	// As a CI does: the address of the server and a key that only deploys.
	local.variables = map[string]string{"BASEVEO_URL": project.LocalAPIURL(local.config), "BASEVEO_FUNCTIONS_DEPLOY_KEY": deployKey}
	local.write("hello/index.ts", "export default () => new Response('from git')")
	deployed := local.must("functions", "deploy", "--remote", "--yes", "hello")
	assert.NotContains(t, deployed, "on the server but not in")
	assert.Equal(t, "OK from git", call("hello"))
	require.NoError(t, os.RemoveAll(filepath.Join(local.root, functions.Folder, "hook")))
	deployed = local.must("functions", "deploy", "--remote", "--yes")
	assert.Contains(t, deployed, "hello has not changed")
	assert.Contains(t, deployed, "hook is on the server but not in baseveo/functions")
	local.must("functions", "rollback", "hello", "--remote")
	_, err = local.run("functions", "secrets", "list", "hello", "--remote")
	require.ErrorContains(t, err, "service_role")
	local.variables = nil
	local.write("hello/index.ts", "export default () => new Response('from git')")

	// Without the service, the rest of the stack runs.
	local.must("start", "--without-functions", "--profile", "api", "--source", local.source)
	assert.Contains(t, call("hello"), "service_disabled")
	_, err = local.run("functions", "list")
	require.ErrorIs(t, err, command.ErrNoLocalFunctions)
	assert.Contains(t, local.must("status"), "gateway")
}

func TestASecondProjectHasItsOwnFunctionsKeys(t *testing.T) {
	first, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)
	second, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)

	assert.NotEqual(t, first.FunctionsEncryptionKey, second.FunctionsEncryptionKey)
	assert.NotEqual(t, stack.Name(project.NewConfig("a")), stack.Name(project.NewConfig("b")))
}
