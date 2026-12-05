//go:build integration

package project_test

import (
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
	files, err := project.Scaffold(config, project.Secrets{PostgresPassword: "other", JWTSecret: "j", AnonKey: "a", ServiceRoleKey: "s"})
	require.NoError(t, err)

	err = project.Write(root, files)

	require.ErrorIs(t, err, project.ErrAlreadyInitialized)
}

func TestLoadReportsAFolderWithoutProject(t *testing.T) {
	_, _, err := project.Load(t.TempDir())

	assert.ErrorIs(t, err, project.ErrNotInitialized)
}
