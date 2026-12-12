package stack_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

func TestDumpRunsPgDumpInThePostgresContainerAsTheDatabaseOwner(t *testing.T) {
	pgDump := []string{"exec", "-T", "postgres", "sh", "-ec", `export PGPASSWORD="$API_DB_PASSWORD"; exec pg_dump "$@"`, "pg_dump", "--username", "baseveo_api", "--dbname", "baseveo", "--no-owner"}
	tests := []struct {
		name    string
		options stack.DumpOptions
		want    []string
	}{
		{
			name:    "schema of one schema",
			options: stack.DumpOptions{Schemas: []string{"public"}},
			want:    append(append([]string{}, pgDump...), "--schema", `"public"`, "--schema-only"),
		},
		{
			name:    "rows of two schemas, as inserts",
			options: stack.DumpOptions{Schemas: []string{"public", "billing"}, DataOnly: true},
			want:    append(append([]string{}, pgDump...), "--schema", `"public"`, "--schema", `"billing"`, "--data-only", "--column-inserts"),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			docker := &recordingDocker{}
			local := stack.New("/app", project.NewConfig("notes"), docker)

			_, err := local.Dump(context.Background(), test.options)

			require.NoError(t, err)
			assert.Equal(t, onProjectStack(test.want), docker.commands)
		})
	}
}

func TestDumpLeavesOutThePsqlOnlyLines(t *testing.T) {
	docker := &recordingDocker{output: []byte("\\restrict abc\nSET statement_timeout = 0;\nCREATE TABLE public.todos (id bigint);\n\\unrestrict abc\n")}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	dump, err := local.Dump(context.Background(), stack.DumpOptions{Schemas: []string{"public"}})

	require.NoError(t, err)
	assert.Equal(t, "SET statement_timeout = 0;\nCREATE TABLE public.todos (id bigint);\n", string(dump))
}

func TestDumpReportsDockerFailures(t *testing.T) {
	docker := &recordingDocker{err: errors.New("service \"postgres\" is not running")}
	local := stack.New("/app", project.NewConfig("notes"), docker)

	_, err := local.Dump(context.Background(), stack.DumpOptions{Schemas: []string{"public"}})

	assert.ErrorContains(t, err, "is not running")
}

func TestDumpPreservesEmbeddedCommands(t *testing.T) {
	const statement = "INSERT INTO t VALUES ('first\n\\restrict example\n\\unrestrict example\nlast');\n"
	docker := &recordingDocker{output: []byte("-- header\n\\restrict abc\n" + statement + "\\unrestrict abc\n")}
	local := stack.New("/app", project.NewConfig("notes"), docker)
	data, err := local.Dump(t.Context(), stack.DumpOptions{Schemas: []string{"public"}, DataOnly: true})
	require.NoError(t, err)
	assert.Equal(t, "-- header\n"+statement, string(data))
}

func TestDumpRefusesAnEmptySchemaList(t *testing.T) {
	docker := &recordingDocker{}
	local := stack.New("/app", project.NewConfig("notes"), docker)
	_, err := local.Dump(t.Context(), stack.DumpOptions{})
	require.Error(t, err)
	assert.Empty(t, docker.commands)
}
