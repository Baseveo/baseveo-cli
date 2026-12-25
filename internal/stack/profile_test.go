package stack_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

func TestTheComposeFileHasOnlyTheServicesAndSecretsOfTheProfile(t *testing.T) {
	tests := []struct {
		profile     stack.Profile
		wantRunning []string
		wantSecrets []string
	}{
		{profile: stack.ProfileAuth, wantRunning: []string{"auth", "gateway", "postgres"}, wantSecrets: []string{"AUTH"}},
		{profile: stack.ProfileAPI, wantRunning: []string{"auth", "gateway", "postgres", "rest"}, wantSecrets: []string{"AUTH", "REST"}},
		{
			profile:     stack.ProfileBackend,
			wantRunning: []string{"auth", "gateway", "postgres", "realtime", "rest", "storage"},
			wantSecrets: []string{"AUTH", "REALTIME", "REST", "STORAGE"},
		},
		{
			profile:     stack.ProfileFull,
			wantRunning: []string{"auth", "gateway", "meta", "postgres", "realtime", "rest", "storage", "studio"},
			wantSecrets: []string{"AUTH", "META", "REALTIME", "REST", "STORAGE"},
		},
	}
	for _, test := range tests {
		t.Run(string(test.profile), func(t *testing.T) {
			parsed := renderProfile(t, stack.Images{Tag: "latest"}, test.profile)

			assert.Equal(t, test.wantRunning, slices.Sorted(maps.Keys(parsed.Services)))
			var want []string
			for _, name := range test.wantSecrets {
				want = append(want, "${"+name+"_SERVICE_SECRET:?missing in baseveo/.env}")
			}
			assert.ElementsMatch(t, want, secretsIn(parsed.Services["gateway"].Environment))
			for _, service := range []string{"gateway", "postgres"} {
				assert.Equal(t, string(test.profile), parsed.Services[service].Environment["BASEVEO_PROFILE"], service)
			}
		})
	}
}

func TestEachServiceIsCheckedWithItsOwnReadinessCommand(t *testing.T) {
	parsed := render(t, stack.Images{Tag: "latest"})

	for _, service := range stack.ProfileFull.Services() {
		binary := "/" + service
		if service == "studio" {
			binary = "/studio-server"
		}
		assert.Equal(t, []string{"CMD", binary, "healthcheck"}, parsed.Services[service].Healthcheck.Test, service)
	}
}

func TestProfileOfReadsTheProfileOfTheComposeFile(t *testing.T) {
	for _, profile := range stack.Profiles {
		t.Run(string(profile), func(t *testing.T) {
			rendered, err := stack.ComposeFile(project.NewConfig("notes"), stack.Images{Tag: "latest"}, profile, nil)
			require.NoError(t, err)

			got, err := stack.ProfileOf(rendered)

			require.NoError(t, err)
			assert.Equal(t, profile, got)
		})
	}
}

func TestProfileOfIsFullForAStackFromBeforeProfiles(t *testing.T) {
	got, err := stack.ProfileOf([]byte("services:\n  gateway:\n    environment:\n      PORT: \"8000\"\n"))

	require.NoError(t, err)
	assert.Equal(t, stack.ProfileFull, got)
}

func TestParseProfileRefusesAnUnknownName(t *testing.T) {
	for _, name := range []string{"", "Full", "rest", "auth,api"} {
		t.Run(name, func(t *testing.T) {
			_, err := stack.ParseProfile(name)

			assert.ErrorContains(t, err, "use one of auth, api, backend, full")
		})
	}
}
