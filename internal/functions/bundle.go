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
	arguments := []string{
		"run", "--rm", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--env", "HOME=/tmp", "--env", "NO_COLOR=1", "--env", "DENO_NO_UPDATE_CHECK=1", "--env", "DENO_DIR=/cache",
		"--volume", cache + ":/cache", "--volume", folder + ":/source", "--workdir", "/source",
	}
	// On Linux the files it writes would otherwise belong to root.
	if runtime.GOOS == "linux" && !bundler.Rootless {
		arguments = append(arguments, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
	}
	arguments = append(arguments, "--entrypoint", "deno", bundler.Image, "bundle", "--quiet", "--platform", "deno", "--lock=/source/"+LockFile)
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
