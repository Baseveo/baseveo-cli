package project

import (
	"errors"
	"fmt"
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

// Load reads the settings and secrets of the project under root.
func Load(root string) (Config, Secrets, error) {
	data, err := os.ReadFile(filepath.Join(root, ConfigFile)) //nolint:gosec // the user picks their own project root
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, Secrets{}, ErrNotInitialized
	}
	if err != nil {
		return Config{}, Secrets{}, fmt.Errorf("read %s: %w", ConfigFile, err)
	}
	config, err := ParseConfig(data)
	if err != nil {
		return Config{}, Secrets{}, err
	}
	data, err = os.ReadFile(filepath.Join(root, SecretsFile)) //nolint:gosec // the user picks their own project root
	if err != nil {
		return Config{}, Secrets{}, fmt.Errorf("read %s: %w", SecretsFile, err)
	}
	secrets, err := ParseSecrets(data)
	if err != nil {
		return Config{}, Secrets{}, err
	}
	return config, secrets, nil
}
