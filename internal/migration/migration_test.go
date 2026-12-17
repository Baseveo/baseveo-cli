package migration_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/migration"
)

var now = time.Date(2026, 12, 4, 15, 30, 0, 0, time.FixedZone("Paris", 3600))

func TestFileNameStartsWithTheUTCCreationTime(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "plain", input: "create_todos", want: "20261204143000_create_todos.sql"},
		{name: "dashes and capitals", input: "Add-Owner", want: "20261204143000_add_owner.sql"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fileName, err := migration.FileName(now, test.input)

			require.NoError(t, err)
			assert.Equal(t, test.want, fileName)
		})
	}
}

func TestFileNameRefusesNamesThatAreNotPlain(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "path", input: "../escape"},
		{name: "spaces", input: "create todos"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := migration.FileName(now, test.input)

			assert.ErrorIs(t, err, migration.ErrInvalidName)
		})
	}
}

func TestRemoteTargetMustNotReachThePlatformObjects(t *testing.T) {
	tests := []struct {
		name   string
		target migration.Target
		want   error
	}{
		{name: "superuser", target: migration.Target{Superuser: true, Protected: true}, want: migration.ErrSuperuser},
		{name: "member of the platform user", target: migration.Target{ActsAsPlatform: true, Protected: true}, want: migration.ErrActsAsPlatform},
		{name: "server without the guard", target: migration.Target{}, want: migration.ErrUnprotectedServer},
		{name: "superuser on a server without the guard", target: migration.Target{Superuser: true}, want: migration.ErrSuperuser},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.target.Check()

			assert.ErrorIs(t, err, test.want)
		})
	}
}

func TestRemoteTargetAcceptsTheProjectOwnerOfAProtectedServer(t *testing.T) {
	target := migration.Target{Protected: true}

	err := target.Check()

	assert.NoError(t, err)
}
