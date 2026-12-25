# baseveo-cli

Baseveo's Go CLI (`baseveo`). Commands and usage in `README.md`.

## Commands

- `make test`: unit tests (`go test -race ./...`), without Docker, database, disk or network
- `make test-integration`: files in temporary folders, catalog and migrations on a throwaway Postgres (`BASEVEO_CLI_TEST_DATABASE_URL`, as a superuser)
- `make lint`, `make check` (lint, unit tests, build)
- `make release VERSION=vX.Y.Z`: binaries for every platform in `dist/vX.Y.Z/`, with `SHA256SUMS`
- `node npm/build.mjs vX.Y.Z`: the npm packages of these binaries in `dist/npm/`: `@baseveo/cli` (launcher, `npm/cli/`), one package per system, and `baseveo`, which only runs `@baseveo/cli`; `node --test npm/build.test.mjs` tests them
- Release (`.github/workflows/release.yml`, on every `v*.*.*` tag): tests, binaries, GitHub release, then the npm packages with provenance from the binaries of that release
- End-to-end (`.github/workflows/e2e.yml`): pull requests and manual runs use the shared source stack workflow pinned in this repository.
- CI (`.github/workflows/check.yml`, on every push to `main` and every pull request): lint, `make test build`, then `make test-integration` on a throwaway Postgres 18, the profiles with the services built from their `main` (`internal/command/profiles_integration_test.go`), and the npm packages installed on Linux, macOS and Windows
- DCO (`.github/workflows/dco.yml`, on every pull request): fails if a commit is not signed off by its own author; rules in `CONTRIBUTING.md` of `Baseveo/.github`
- Security (`.github/workflows/security.yml`, on every push to `main`, every pull request and every Monday): govulncheck, gitleaks on the whole history and zizmor on the workflows, through the workflow shared in `Baseveo/.github` and pinned to one of its commits; false positives of gitleaks go in `.gitleaksignore`

## Structure

- `cmd/baseveo/main.go` only wires the real environment (`command.Environment`); the version is injected at release: `-ldflags "-X main.version=..."`.
- `internal/command`: cobra tree, one function per command; everything that leaves the process goes through `Environment` (output, Docker, clock, randomness, environment variables).
- `internal/project`: `baseveo/config.yaml`, `baseveo/.env`, files created by `init`. Pure part unit-tested, file reading and writing in `files.go`.
- `internal/stack`: embedded Compose template (`compose.yaml.tmpl`), profiles (`profile.go`, the same names and services as `baseveo-infra` and the gateway; the generated Compose file only holds the services of the profile, and is where the last profile is read from), `Docker` interface, `ExecDocker` that runs the real command.
- `internal/migration`: migration names, pending migrations, applying them with `baseveo-go/migrate` (`baseveo_migrations` schema).
- `internal/licenses`: license texts of the standard library and of `vendor/`, printed by `baseveo licenses`; a test fails when `modules.txt` no longer matches `vendor/`.
- `internal/functions`: the project's edge functions: reading `baseveo/functions` (`source.go`), the files of `functions new` (`template.go`), the bundle made with the Deno of the service's image (`bundle.go`) and the administration routes (`client.go`). The commands are in `internal/command/functions.go` and `functions_logs.go`.
- `action.yml`, `action/`: the GitHub Action, two scripts around the CLI of a release; `bash action/test.sh` tests them, and the job `profiles` of `check.yml` runs the action itself. It installs the CLI version of the tag it is used by.
- `internal/typegen`: reading the catalog and rendering zod schemas, tables and views (`typegen.go`) and callable functions (`functions.go`, same exclusions as `baseveo-rest`).

## Rules not to break

- `baseveo/.env` is written with mode `0600` and ignored by git; `init` refuses to overwrite an existing project, so the secrets of a running stack never change.
- The local stack only publishes the gateway, Postgres and Studio, on `127.0.0.1` only: Studio adds the `service_role` key to what reaches it, with no password.
- `db reset` asks for `yes` (or `--yes`) before deleting anything, and `db push --remote` before changing the remote database.
- `BASEVEO_DB_URL` holds a production password: read it from the environment only, never from a flag, and pass every error of a remote command through `remoteDatabase.redact`.
- Every database connection goes through `project.PoolConfig`, which sets `search_path` to the exposed schema: otherwise `"$user"` can send tables without a schema out of the API's reach (the `baseveo` superuser has the same name as the internal `baseveo` schema).
- No service or CLI command connects as a superuser: services use `baseveo_authenticator` for the requests of rest, storage and realtime, and `baseveo_platform` (rest, storage), `baseveo_api` (meta), `baseveo_auth` or `baseveo_realtime` for the rest, `db push`, `db reset`, `db dump` and `gen types` use `baseveo_api`. The superuser is only used by `10-baseveo-users.sh`, which `start` runs every time.
- `db push` never runs `roles.sql` (`EnsureRoles`): the server's services install the roles and the `baseveo.*` helpers. `db push --remote` calls `migration.CheckTarget` before anything else, and no flag skips it.
- Keep the dump schema policy in `internal/stack/dump.go` (`ApplicationSchemas`). Always exclude the service, migration, Studio, extension and PostgreSQL schemas listed there, even for explicit selections. Never call pg_dump with an empty selection.
- Edge functions belong to no profile: `start` runs their service when `baseveo/functions` has a function, after `PrepareFunctions` checked the machine. It never runs them with less isolation than on a server.
- `BASEVEO_SERVICE_ROLE_KEY`, `BASEVEO_FUNCTIONS_DEPLOY_KEY` and the value of a secret are never an argument, and no error holds them. What a function wrote goes through `functions.Printable` before the terminal.
- No cloud command as long as the cloud API does not exist: no faking.

## Conventions

- Imports grouped as stdlib, external, then `github.com/baseveo`. Table-driven tests with testify, Arrange-Act-Assert.
- The Compose template follows `baseveo-infra/compose/docker-compose.yml`: a change to a service's variable goes into both.
- `internal/stack/10-baseveo-users.sh` is a copy of `baseveo-infra/compose/postgres/initdb/10-baseveo-users.sh`: the two stay identical (`TestTheProfilesAreThoseOfInfra` compares them, and the services of each profile). A change to both goes into `baseveo-infra` first.
- `internal/stack/functions-seccomp.json` and `functions-apparmor.profile` are copies of `baseveo-infra/services/functions/docker/`, and stay identical too.
- `github.com/baseveo/baseveo-go` is vendored in `vendor/`: after a new tag, `go get github.com/baseveo/baseveo-go@<tag> && go mod tidy && go mod vendor && make licenses`.
