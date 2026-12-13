package project

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrAlreadyInitialized reports a folder that already holds a Baseveo project.
var ErrAlreadyInitialized = errors.New("baseveo/config.yaml already exists")

// ErrNotInitialized reports a folder without a Baseveo project.
var ErrNotInitialized = errors.New("no baseveo/config.yaml here: run baseveo init first")

// Write creates files under root. It refuses to touch an existing project, so init never
// replaces secrets that a running stack depends on.
func Write(root string, files []File) error {
	if _, err := os.Stat(filepath.Join(root, ConfigFile)); err == nil {
		return ErrAlreadyInitialized
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check for an existing project: %w", err)
	}
	for _, file := range files {
		path := filepath.Join(root, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // project folders are committed; secrets get their own 0600 file
			return fmt.Errorf("create %s: %w", filepath.Dir(file.Path), err)
		}
		if err := os.WriteFile(path, file.Content, fs.FileMode(file.Permissions)); err != nil {
			return fmt.Errorf("write %s: %w", file.Path, err)
		}
	}
	return nil
}

// LoadConfig reads the settings of the project under root, without its local secrets.
func LoadConfig(root string) (Config, error) {
	data, err := os.ReadFile(filepath.Join(root, ConfigFile)) //nolint:gosec // the user picks their own project root
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, ErrNotInitialized
	}
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", ConfigFile, err)
	}
	return ParseConfig(data)
}

// Load reads the settings and secrets of the project under root.
func Load(root string) (Config, Secrets, error) {
	config, err := LoadConfig(root)
	if err != nil {
		return Config{}, Secrets{}, err
	}
	data, err := os.ReadFile(filepath.Join(root, SecretsFile)) //nolint:gosec // the user picks their own project root
	if err != nil {
		return Config{}, Secrets{}, fmt.Errorf("read %s: %w", SecretsFile, err)
	}
	secrets, err := ParseSecrets(data)
	if err != nil {
		return Config{}, Secrets{}, err
	}
	return config, secrets, nil
}

// CompleteSecretsFile adds the secrets that baseveo/.env lacks, drawn from random, and returns
// the completed secrets with the names it added. A project created by an older CLI gets the
// secrets of the newer stack this way; existing lines never change.
func CompleteSecretsFile(root string, secrets Secrets, random io.Reader) (Secrets, []string, error) {
	completed, added, err := CompleteSecrets(secrets, random)
	if err != nil || len(added) == 0 {
		return completed, nil, err
	}
	file, err := os.OpenFile(filepath.Join(root, SecretsFile), os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // the user picks their own project root
	if err != nil {
		return Secrets{}, nil, fmt.Errorf("open %s: %w", SecretsFile, err)
	}
	if _, err := file.Write(EncodeAddedSecrets(completed, added)); err != nil {
		return Secrets{}, nil, fmt.Errorf("add secrets to %s: %w", SecretsFile, errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		return Secrets{}, nil, fmt.Errorf("add secrets to %s: %w", SecretsFile, err)
	}
	return completed, added, nil
}
