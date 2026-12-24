package stack

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Profile names a supported set of services: the same as in baseveo-infra and the gateway.
type Profile string

// The supported profiles, each one adding to the one before.
const (
	ProfileAuth    Profile = "auth"
	ProfileAPI     Profile = "api"
	ProfileBackend Profile = "backend"
	ProfileFull    Profile = "full"
)

// Profiles lists the supported profiles, the smallest first.
var Profiles = []Profile{ProfileAuth, ProfileAPI, ProfileBackend, ProfileFull}

// Services lists the Baseveo services of the profile, each built from the repository
// baseveo-<service>.
func (profile Profile) Services() []string {
	services := []string{"gateway", "auth"}
	if profile == ProfileAuth {
		return services
	}
	services = append(services, "rest")
	if profile == ProfileAPI {
		return services
	}
	services = append(services, "realtime", "storage")
	if profile == ProfileBackend {
		return services
	}
	return append(services, "meta", "studio")
}

// Runs tells whether the profile has the service.
func (profile Profile) Runs(service string) bool {
	return slices.Contains(profile.Services(), service)
}

// HasProjectDatabase tells whether baseveo_api, the user of the project's migrations, can log
// in: the users script closes the users of the services left out.
func (profile Profile) HasProjectDatabase() bool {
	return profile != ProfileAuth
}

// ParseProfile reads the name of a profile.
func ParseProfile(name string) (Profile, error) {
	if profile := Profile(name); slices.Contains(Profiles, profile) {
		return profile, nil
	}
	names := make([]string, 0, len(Profiles))
	for _, profile := range Profiles {
		names = append(names, string(profile))
	}
	return "", fmt.Errorf("unknown profile %q: use one of %s", name, strings.Join(names, ", "))
}

// Profile is the profile the stack was last started with, read from its Compose file: full when
// it never started, or was last started by a CLI from before profiles.
func (stack *Stack) Profile() (Profile, error) {
	content, err := os.ReadFile(stack.ComposePath())
	if errors.Is(err, fs.ErrNotExist) {
		return ProfileFull, nil
	}
	if err != nil {
		return "", fmt.Errorf("read the compose file: %w", err)
	}
	return ProfileOf(content)
}

// ProfileOf reads the profile of a rendered Compose file.
func ProfileOf(composeFile []byte) (Profile, error) {
	var parsed struct {
		Services map[string]struct {
			Environment map[string]string `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(composeFile, &parsed); err != nil {
		return "", fmt.Errorf("read the compose file: %w", err)
	}
	name := parsed.Services["gateway"].Environment["BASEVEO_PROFILE"]
	if name == "" {
		return ProfileFull, nil
	}
	return ParseProfile(name)
}
