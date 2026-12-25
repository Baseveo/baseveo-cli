package functions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// Bundler makes one module of a function and of everything it imports, with the Deno that will run
// it: the image of the service.
type Bundler struct {
	Docker stack.Docker
	Image  string
	// Frozen refuses packages that deno.lock does not pin yet.
	Frozen bool
	// Rootless tells that root in a container is already the user who runs Docker.
	Rootless bool
}

// Bundle returns the module of a function of the project under root.
func (bundler Bundler) Bundle(ctx context.Context, root string, source Source) ([]byte, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("find the project folder: %w", err)
	}
	folder := filepath.Join(absolute, filepath.FromSlash(Folder))
	// The packages stay there between two bundles.
	cache := filepath.Join(absolute, filepath.FromSlash(project.TemporaryFolder), "deno")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", cache, err)
	}
	arguments := append(bundler.container(folder),
		"--env", "HOME=/tmp", "--env", "NO_COLOR=1", "--env", "DENO_NO_UPDATE_CHECK=1", "--env", "DENO_DIR=/cache",
		"--volume", cache+":/cache", "--entrypoint", "deno", bundler.Image, "bundle", "--quiet", "--platform", "deno", "--lock=/source/"+LockFile)
	if bundler.Frozen {
		arguments = append(arguments, "--frozen")
	}
	output, err := bundler.Docker.Capture(ctx, append(arguments, source.Entry)...)
	if err != nil {
		if bundler.Frozen {
			return nil, fmt.Errorf("bundle %s: %w (if %s/%s is out of date, run baseveo functions deploy for the local stack, then commit it)", source.Name, err, Folder, LockFile)
		}
		return nil, fmt.Errorf("bundle %s: %w", source.Name, err)
	}
	if len(output) == 0 {
		return nil, errors.New("bundle " + source.Name + ": the bundle is empty")
	}
	return output, nil
}

// container starts the arguments of docker run for a command on the project's functions.
func (bundler Bundler) container(folder string) []string {
	arguments := []string{
		"run", "--rm", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--volume", folder + ":/source", "--workdir", "/source",
	}
	// On Linux the files it writes would otherwise belong to root.
	if runtime.GOOS == "linux" && !bundler.Rootless {
		arguments = append(arguments, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	}
	return arguments
}

// Check refuses a function that a deployment would refuse before it starts it: its settings, its
// syntax, its imports and the versions of its packages. It runs no code of the function.
func (bundler Bundler) Check(ctx context.Context, root, name string) error {
	source, err := Read(root, name)
	if err != nil {
		return err
	}
	file := name + "/" + settingsFile
	if _, found := source.Files[file]; found {
		folder, err := filepath.Abs(filepath.Join(root, filepath.FromSlash(Folder)))
		if err != nil {
			return fmt.Errorf("find the project folder: %w", err)
		}
		// The service reads the settings itself: there is no second copy of its rules here.
		arguments := append(bundler.container(folder), "--network", "none", bundler.Image, "check-settings", file)
		if _, err := bundler.Docker.Capture(ctx, arguments...); err != nil {
			return fmt.Errorf("check %s/%s: %w", Folder, file, err)
		}
	}
	// A function that imports nothing is deployed as it is written. Its bundle still shows a mistake.
	_, err = bundler.Bundle(ctx, root, source)
	return err
}
