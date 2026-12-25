package stack_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

func TestEdgeFunctionsJoinAnyProfileOnlyWhenAsked(t *testing.T) {
	for _, profile := range stack.Profiles {
		t.Run(string(profile), func(t *testing.T) {
			without := renderProfile(t, stack.Images{Tag: "v1.2.3"}, profile)
			rendered, err := stack.ComposeFile(project.NewConfig("notes"), stack.Images{Tag: "v1.2.3"}, profile, &stack.Functions{AppArmor: "baseveo-functions"})
			require.NoError(t, err)
			var with composeFile
			require.NoError(t, yaml.Unmarshal(rendered, &with))

			assert.NotContains(t, without.Services, "functions")
			for name, service := range without.Services {
				for variable := range service.Environment {
					assert.NotContains(t, variable, "FUNCTIONS", name)
				}
			}
			functions := with.Services["functions"]
			assert.Equal(t, "ghcr.io/baseveo/baseveo-functions:v1.2.3", functions.Image)
			assert.Empty(t, functions.Ports)
			assert.Empty(t, functions.Volumes)
			assert.Equal(t, functions.Environment["GATEWAY_SECRET"], with.Services["gateway"].Environment["FUNCTIONS_SERVICE_SECRET"])
			assert.Contains(t, string(rendered), "apparmor=baseveo-functions")
			// What belongs to functions reaches nobody else, and they get nothing of the others.
			for name, service := range with.Services {
				for variable, value := range service.Environment {
					if name != "functions" {
						assert.NotContains(t, value, "FUNCTIONS_ENCRYPTION_KEY", "%s %s", name, variable)
						continue
					}
					for _, secret := range []string{"SERVICE_ROLE_KEY", "JWT_", "API_DB_PASSWORD", "POSTGRES_PASSWORD", "PLATFORM_DB"} {
						assert.NotContains(t, value, secret, variable)
					}
				}
			}
		})
	}
}

func TestEdgeFunctionsAreBuiltFromInfraWithTheOtherSources(t *testing.T) {
	rendered, err := stack.ComposeFile(project.NewConfig("notes"), stack.Images{SourceFolder: "/work"}, stack.ProfileAuth, &stack.Functions{AppArmor: "unconfined"})
	require.NoError(t, err)
	var parsed composeFile
	require.NoError(t, yaml.Unmarshal(rendered, &parsed))

	assert.Equal(t, "/work/baseveo-infra/services/functions", parsed.Services["functions"].Build)
}

func TestProblemsNamesWhatTheMachineLacks(t *testing.T) {
	good := stack.Host{ServerVersion: "28.4.0", CgroupVersion: "2", Architecture: "aarch64", OSType: "linux", SecurityOptions: []string{"name=apparmor", "name=seccomp,profile=builtin"}}
	tests := []struct {
		name   string
		change func(*stack.Host)
		want   string
	}{
		{name: "a good one", change: func(*stack.Host) {}},
		{name: "a newer engine", change: func(host *stack.Host) { host.ServerVersion = "30.0.1" }},
		{name: "a version nobody can read", change: func(host *stack.Host) { host.ServerVersion = "master" }},
		{name: "an old engine", change: func(host *stack.Host) { host.ServerVersion = "28.3.3" }, want: "need 28.4 or later"},
		{name: "cgroups v1", change: func(host *stack.Host) { host.CgroupVersion = "1" }, want: "cgroups v2"},
		{name: "Windows containers", change: func(host *stack.Host) { host.OSType = "windows" }, want: "Linux containers"},
		{name: "another processor", change: func(host *stack.Host) { host.Architecture = "riscv64" }, want: "x86-64 or arm64"},
		{name: "rootless", change: func(host *stack.Host) { host.SecurityOptions = []string{"name=rootless"} }, want: "rootless"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			host := good
			test.change(&host)

			problems := host.Problems()

			if test.want == "" {
				assert.Empty(t, problems)
				return
			}
			require.Len(t, problems, 1)
			assert.ErrorContains(t, problems[0], test.want)
		})
	}
	assert.Equal(t, "baseveo-functions", good.AppArmor())
	assert.Equal(t, "unconfined", stack.Host{}.AppArmor(), "Docker Desktop has no AppArmor")
}
