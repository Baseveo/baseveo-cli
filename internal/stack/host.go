package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/baseveo/baseveo-cli/internal/project"
)

const (
	appArmorProfile = "baseveo-functions"
	// minimumDocker has the option writable-cgroups.
	minimumDocker = "28.4"
)

// Host is what the Docker engine says about the machine that runs containers. On macOS and Windows
// it is the Linux machine of Docker Desktop.
type Host struct {
	ServerVersion   string   `json:"ServerVersion"`
	CgroupVersion   string   `json:"CgroupVersion"`
	Architecture    string   `json:"Architecture"`
	OSType          string   `json:"OSType"`
	SecurityOptions []string `json:"SecurityOptions"`
}

// ReadHost asks the Docker engine.
func ReadHost(ctx context.Context, docker Docker) (Host, error) {
	output, err := docker.Capture(ctx, "info", "--format", "{{json .}}")
	if err != nil {
		return Host{}, err
	}
	var host Host
	if err := json.Unmarshal(output, &host); err != nil {
		return Host{}, fmt.Errorf("read docker info: %w", err)
	}
	return host, nil
}

func (host Host) has(option string) bool {
	return slices.ContainsFunc(host.SecurityOptions, func(one string) bool {
		name, _, _ := strings.Cut(one, ",")
		return name == "name="+option
	})
}

// Rootless tells whether the engine runs without root.
func (host Host) Rootless() bool { return host.has("rootless") }

// AppArmor is the profile that the service of edge functions needs here.
func (host Host) AppArmor() string {
	if host.has("apparmor") {
		return appArmorProfile
	}
	return "unconfined"
}

// Problems lists what this machine lacks to isolate edge functions.
func (host Host) Problems() []error {
	var problems []error
	if host.OSType != "linux" {
		problems = append(problems, fmt.Errorf("Docker runs %s containers: switch it to Linux containers", host.OSType)) //nolint:staticcheck // ST1005: a name.
	}
	if !slices.Contains([]string{"x86_64", "amd64", "aarch64", "arm64"}, host.Architecture) {
		problems = append(problems, fmt.Errorf("the processor is %s: functions need x86-64 or arm64", host.Architecture))
	}
	if !atLeast(host.ServerVersion, minimumDocker) {
		problems = append(problems, fmt.Errorf("the Docker engine is %s: functions need %s or later, so update Docker", host.ServerVersion, minimumDocker))
	}
	if host.CgroupVersion != "2" {
		problems = append(problems, errors.New("the machine uses cgroups v1: functions need cgroups v2, which every recent Linux system has"))
	}
	if host.Rootless() {
		problems = append(problems, errors.New("the Docker engine runs without root (rootless): functions need the usual engine")) //nolint:staticcheck // ST1005: a sentence for a list.
	}
	return problems
}

// atLeast compares the first two numbers of two versions. A version it cannot read passes: the
// service checks the machine by itself.
func atLeast(version, minimum string) bool {
	read := func(text string) (numbers [2]int, ok bool) {
		parts := strings.SplitN(text, ".", 3)
		if len(parts) < 2 {
			return numbers, false
		}
		for index := range numbers {
			number, err := strconv.Atoi(parts[index])
			if err != nil {
				return numbers, false
			}
			numbers[index] = number
		}
		return numbers, true
	}
	current, ok := read(version)
	least, _ := read(minimum)
	return !ok || current[0] > least[0] || (current[0] == least[0] && current[1] >= least[1])
}

// ErrAppArmor reports a machine without the AppArmor profile of edge functions.
var ErrAppArmor = errors.New("the AppArmor profile of edge functions is not loaded")

// PrepareFunctions checks that the machine can isolate edge functions and writes the files that
// their container needs. The service then proves the isolation when it starts.
func (stack *Stack) PrepareFunctions(ctx context.Context) (Host, error) {
	host, err := ReadHost(ctx, stack.docker)
	if err != nil {
		return Host{}, err
	}
	if problems := host.Problems(); len(problems) > 0 {
		return host, fmt.Errorf("this machine cannot isolate edge functions:\n%w", errors.Join(problems...))
	}
	folder := filepath.Dir(stack.ComposePath())
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return host, fmt.Errorf("create %s: %w", project.TemporaryFolder, err)
	}
	files := map[string][]byte{"functions-seccomp.json": functionsSeccomp, "functions-apparmor.profile": functionsAppArmor}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(folder, name), content, 0o600); err != nil {
			return host, fmt.Errorf("write %s: %w", name, err)
		}
	}
	if host.AppArmor() != appArmorProfile {
		return host, nil
	}
	// The image of the stack's database, only to see whether Docker finds the profile.
	if _, err := stack.docker.Capture(ctx, "run", "--rm", "--network", "none", "--security-opt", "apparmor="+appArmorProfile, "--entrypoint", "true", "postgres:18"); err != nil {
		profile := filepath.Join(folder, "functions-apparmor.profile")
		return host, fmt.Errorf("%w. Load it once, then run this command again:\n\n"+
			"  sudo install -m 0644 %q /etc/apparmor.d/%s\n  sudo apparmor_parser --replace /etc/apparmor.d/%s",
			ErrAppArmor, profile, appArmorProfile, appArmorProfile)
	}
	return host, nil
}
