//go:build integration

package project_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
)

func scaffold(t *testing.T) (string, project.Config, project.Secrets) {
	t.Helper()
	root := t.TempDir()
	config := project.NewConfig("notes")
	secrets, err := project.NewSecrets(predictable())
	require.NoError(t, err)
	files, err := project.Scaffold(config, secrets)
	require.NoError(t, err)
	require.NoError(t, project.Write(root, files))
	return root, config, secrets
}

func TestAWrittenProjectLoadsBack(t *testing.T) {
	root, config, secrets := scaffold(t)

	loadedConfig, loadedSecrets, err := project.Load(root)

	require.NoError(t, err)
	assert.Equal(t, config, loadedConfig)
	assert.Equal(t, secrets, loadedSecrets)
}

func TestTheSecretsFileIsReadableByItsOwnerOnly(t *testing.T) {
	root, _, _ := scaffold(t)

	info, err := os.Stat(filepath.Join(root, project.SecretsFile))

	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestWriteRefusesToReplaceAProject(t *testing.T) {
	root, config, _ := scaffold(t)
	files, err := project.Scaffold(config, complete)
	require.NoError(t, err)

	err = project.Write(root, files)

	require.ErrorIs(t, err, project.ErrAlreadyInitialized)
}

func TestLoadReportsAFolderWithoutProject(t *testing.T) {
	_, _, err := project.Load(t.TempDir())

	assert.ErrorIs(t, err, project.ErrNotInitialized)
}

func TestCompletingAnOlderSecretsFileKeepsItsLinesAndLoadsBack(t *testing.T) {
	root, _, _ := scaffold(t)
	path := filepath.Join(root, project.SecretsFile)
	older := []byte("POSTGRES_PASSWORD=p\nJWT_SECRET=j\nANON_KEY=a\nSERVICE_ROLE_KEY=s\n")
	require.NoError(t, os.WriteFile(path, older, 0o600))
	_, secrets, err := project.Load(root)
	require.NoError(t, err)

	completed, added, err := project.CompleteSecretsFile(root, secrets, predictable())

	require.NoError(t, err)
	assert.Equal(t, []string{"API_DB_PASSWORD", "AUTH_DB_PASSWORD", "REALTIME_DB_PASSWORD"}, added)
	content, err := os.ReadFile(path) //nolint:gosec // a temporary test folder
	require.NoError(t, err)
	assert.True(t, bytes.HasPrefix(content, older))
	_, loaded, err := project.Load(root)
	require.NoError(t, err)
	assert.Equal(t, completed, loaded)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestCompletingACompleteSecretsFileWritesNothing(t *testing.T) {
	root, _, secrets := scaffold(t)
	path := filepath.Join(root, project.SecretsFile)
	before, err := os.ReadFile(path) //nolint:gosec // a temporary test folder
	require.NoError(t, err)

	_, added, err := project.CompleteSecretsFile(root, secrets, predictable())

	require.NoError(t, err)
	assert.Empty(t, added)
	after, err := os.ReadFile(path) //nolint:gosec // a temporary test folder
	require.NoError(t, err)
	assert.Equal(t, before, after)
}
