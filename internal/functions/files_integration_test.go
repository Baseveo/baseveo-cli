//go:build integration

package functions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for file, content := range files {
		path := filepath.Join(root, "baseveo", "functions", filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

func TestReadTakesTheFunctionAndLeavesSecretsBehind(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"hello/index.ts":                "import { a } from '../_shared/a.ts'",
		"hello/function.json":           `{"access":"key"}`,
		"hello/.env":                    "TOKEN=secret",
		"hello/.git/config":             "secret",
		"hello/node_modules/x/index.js": "x",
		"hello/assets/logo.bin":         "\x00\xff",
		"_shared/a.ts":                  "export const a = 1",
		"other/index.ts":                "other",
		"deno.lock":                     "{}",
		".env":                          "TOKEN=secret",
	})

	names, err := Names(root)
	require.NoError(t, err)
	source, err := Read(root, "hello")

	require.NoError(t, err)
	assert.Equal(t, []string{"hello", "other"}, names)
	assert.Equal(t, map[string]string{
		"hello/index.ts": "import { a } from '../_shared/a.ts'", "hello/function.json": `{"access":"key"}`,
		"_shared/a.ts": "export const a = 1", "deno.lock": "{}",
	}, source.Files)
	assert.Equal(t, map[string][]byte{"logo.bin": {0, 0xff}}, source.Assets)
	assert.Equal(t, "hello/index.ts", source.Entry)
	assert.Equal(t, "key", source.Access())
}

func TestReadRefusesWhatCannotBeDeployed(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"empty/readme.md": "no code", "binary/index.ts": "a", "binary/logo.png": "\x00",
		"settings/index.ts": "a", "settings/function.json": "[1]", "link/index.ts": "a",
	})
	outside := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "baseveo", "functions", "link", "key.txt")))
	for name, want := range map[string]string{
		"empty": "has no index.ts", "binary": "is not a text", "settings": "is not a JSON object", "link": "is not a regular file", "missing": "there is no", "Bad": "cannot name a function",
	} {
		_, err := Read(root, name)

		assert.ErrorContains(t, err, want, name)
	}
}

func TestCreateWritesAFunctionThatRunsAsWritten(t *testing.T) {
	root := t.TempDir()
	for _, access := range Accesses {
		file, err := Create(root, "hello-"+access, access)

		require.NoError(t, err)
		assert.Equal(t, "baseveo/functions/hello-"+access+"/index.ts", file)
		source, err := Read(root, "hello-"+access)
		require.NoError(t, err)
		assert.True(t, source.Alone(), "the first deployment needs no download")
		assert.Equal(t, access, source.Access())
	}
	_, err := Create(root, "hello-key", "key")
	require.ErrorContains(t, err, "already exists")
	_, err = Create(root, "again", "everyone")
	require.ErrorContains(t, err, "use one of user, key, public")
}

func TestRestoreWritesEverythingOrNothing(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{"hello/index.ts": "new", "_shared/a.ts": "a"}

	require.NoError(t, Restore(root, "hello", files, map[string][]byte{"b.txt": []byte("b")}))
	source, err := Read(root, "hello")
	require.NoError(t, err)
	assert.Equal(t, "new", source.Files["hello/index.ts"])
	assert.Equal(t, []byte("b"), source.Assets["b.txt"])

	write(t, root, map[string]string{"hello/index.ts": "mine"})
	require.ErrorContains(t, Restore(root, "hello", map[string]string{"hello/index.ts": "new", "hello/more.ts": "x"}, nil), "nothing was written")
	assert.NoFileExists(t, filepath.Join(root, "baseveo", "functions", "hello", "more.ts"))
	assert.Error(t, Restore(root, "hello", map[string]string{"../../../outside.ts": "x"}, nil), "a file outside the project")
}
