# baseveo-cli

Baseveo's developer CLI (`baseveo`): initialize a project, run its stack locally, write and apply its migrations, write and deploy its edge functions, generate zod schemas of its tables for the SDK.

Part of [Baseveo](https://github.com/Baseveo), an open source backend-as-a-service platform.

## Starting a project

Prerequisite: Docker with the compose plugin.

```bash
cd my-app
baseveo init      # creates baseveo/: config.yaml, .env (generated secrets), migrations/, seed.sql
baseveo start     # runs the project's stack and prints its URL and keys
```

`init` writes:

- `baseveo/config.yaml`, to commit: project identifier, local ports (API 54400, Postgres 54401; Studio takes the API's port + 2, 54402), exposed schema (`public`) and, under `auth`, `anonymous_sign_in` (`false` by default; `true` turns on anonymous sign-in);
- `baseveo/.env`, mode `0600` and ignored by git: Postgres passwords, the key pair that signs access tokens (`JWT_SIGNING_KEY`, for auth only, and `JWT_PUBLIC_KEYS`, for auth, gateway and realtime), `anon` and `service_role` keys, the gateway's secrets for each service, the `MFA_ENCRYPTION_KEY` that encrypts second factors (for auth only), the `SSR_APPLICATION_KEY` of a [server-rendered application](#server-rendered-applications), the password, the gateway's secret and the encryption key of [edge functions](#edge-functions), all drawn at random for this project. To rotate the MFA key, follow the auth service's steps: add `MFA_ENCRYPTION_KEYS` (other keys as `ID:key`, comma separated) and `MFA_ENCRYPTION_KEY_ID` to this file, which the local stack passes to auth only. Keep `MFA_ENCRYPTION_KEY` there, even once nothing needs it: when it is missing, the CLI draws a new one;
- `baseveo/.gitignore`, `baseveo/migrations/` and `baseveo/seed.sql`, sample rows that `db reset` loads (only comments at first).

No service connects to Postgres as a superuser. `start` first runs Postgres, then the `10-baseveo-users.sh` script (the same as in `baseveo-infra`), which creates the `anon`, `authenticated` and `service_role` roles and six users:

- `baseveo_authenticator` (requests of rest, storage and realtime): `NOINHERIT`, a member of `anon`, `authenticated` and `service_role` only, owning nothing. Each request switches from it to the caller's role, so a `RESET ROLE` in a policy or function returns to it, never to the owner of your tables;
- `baseveo_platform` (migrations of rest and storage, storage's own queries): owner of the internal schemas (`baseveo`, `rest`, `storage`, `realtime`) and of the `baseveo.*` helpers that policies call;
- `baseveo_api` (meta, `db push`, `db dump` and `gen types`): owner of the database, of `storage.objects` and `realtime.messages`, where your migrations write policies, and of the `baseveo_realtime` publication. Studio's SQL editor acts as this user: it reads neither the `auth` schema nor the server's files, and runs no programs;
- `baseveo_auth` (auth): owner of the `auth` schema only;
- `baseveo_functions` (edge functions): owner of the `baseveo_functions` schema only. It can log in only in a project that has functions;
- `baseveo_realtime` (migrations and change stream of realtime): acts as `baseveo_platform`, with the additional `REPLICATION` attribute.

The script also installs the `baseveo_guard` event triggers: your migrations and Studio may add policies, grants and comments to the internal tables, and nothing else. The services install the roles and the `baseveo.*` helpers when they start; `db push` never does, so a CLI older or newer than the server cannot replace them.

The `baseveo` superuser (`POSTGRES_PASSWORD`) is only used by this script. The script runs again on every `start`: on a project created before these users existed, `start` draws the missing passwords into `baseveo/.env`, creates the users and transfers the superuser's objects to them. The passwords in `baseveo/.env` are also reapplied on every `start`.

Each service only accepts requests that carry its own secret, which only the gateway sends it (`AUTH_SERVICE_SECRET`, `REST_SERVICE_SECRET`, `REALTIME_SERVICE_SECRET`, `STORAGE_SERVICE_SECRET`, `META_SERVICE_SECRET`): a forged identity header sent directly to a service gets 401.

On a project created by an older version of the CLI, any command appends to `baseveo/.env` the secrets the current stack is missing, without touching the other lines. A project created when access tokens were still signed with `JWT_SECRET` thus gets a signing key pair; its `JWT_SECRET` line is no longer used and can be removed. Access tokens already issued are refused: users have to sign in again.

Each project has its own Docker stack (`baseveo-<project_id>`): several projects run side by side if they have different ports. Only the gateway, Postgres and Studio are published, on `127.0.0.1` only. Studio opens without signing in, as `supabase start`'s does: its server holds the `service_role` key and calls the gateway with it, so the key never reaches the browser, and whoever can reach `127.0.0.1` can already read `baseveo/.env`. Locally, the gateway accepts every CORS origin: each call must still carry the project's key.

### Server-rendered applications

An application that renders pages on its own server, with `@baseveo/ssr`, needs its own key besides the `anon` key: `start` and `status` print it as `application key`. Keep it on that server. The gateway knows it under the name `local`.

Optional lines of `baseveo/.env`, which the local stack passes on:

- `SSR_APPLICATION_KEYS`: other applications, as `name:key` separated by commas, each key at least 32 bytes long;
- `SITE_URL` and `ADDITIONAL_REDIRECT_URLS`: the application's address and the others allowed, for the links of `generateLink`;
- `SSR_SESSION_INACTIVITY` and `SSR_SESSION_LIFETIME`: how long a session lasts, 7 days without a request and 30 days in any case by default.

## Commands

| Command | Role |
| --- | --- |
| `baseveo init [--project-id id]` | Creates `baseveo/`; the identifier comes from the folder name by default |
| `baseveo start [--profile name] [--source folder]` | Runs the services of a [profile](#profiles), all of them by default, waits until they are ready, then prints the URLs and the keys |
| `baseveo stop` | Stops the stack, keeping its data |
| `baseveo status` | Container status, profile, URLs and keys |
| `baseveo migration new <name>` | Creates `baseveo/migrations/<UTC date>_<name>.sql` |
| `baseveo db push [--remote] [--yes] [--dry-run]` | Applies pending migrations, all in one transaction, to the local database or with `--remote` to a server's (see [Production](#production)); `--dry-run` only lists them |
| `baseveo db reset [--yes] [--profile name] [--source folder]` | Deletes rows, users and files, restarts the stack, with the profile of the last `start` by default, and applies all migrations, then `baseveo/seed.sql` |
| `baseveo db dump [--data-only] [--schema name] [--file path]` | Writes the schema of the project's tables, or their rows as `INSERT` statements, as SQL |
| `baseveo gen types [-o file]` | Writes a zod schema and a type per table and view of the exposed schema |
| `baseveo functions new\|serve\|check\|deploy\|list\|versions\|rollback\|secrets\|logs\|enable\|disable\|download\|delete` | Writes, runs and deploys [edge functions](#edge-functions), on the local stack or with `--remote` on a server |
| `baseveo doctor` | Checks that this machine can isolate edge functions |
| `baseveo licenses` | Prints the licenses of the software the CLI contains |

`--workdir folder` chooses the project root, the current folder by default.

Applied migrations are recorded in `baseveo_migrations.schema_migrations`, separately from the services' migrations. A name without a schema (`CREATE TABLE todos`) goes into the exposed schema from `config.yaml`. A migration that was already applied must not be changed: write a new one.

## Profiles

`baseveo start --profile` runs only a part of the services:

| Profile | Services | Studio |
| --- | --- | --- |
| `auth` | gateway, auth | no |
| `api` | gateway, auth, rest | no |
| `backend` | gateway, auth, rest, realtime, storage | no |
| `full` (default) | gateway, auth, rest, realtime, storage, meta, studio | yes |

Postgres runs in every profile. The gateway answers `404 service_disabled` for a service that the profile leaves out.

To change the profile, run `start` again with another one, without `stop` first. The services left out are removed and their database users can no longer log in; rows, accounts and files stay, and come back with a larger profile. `start` without `--profile` always runs `full`.

With `auth`, the project has no database user: `db push`, `db dump` and `gen types` stop and ask for a larger profile, and `db reset` applies no migration.

`start` returns once each service answers that it is ready. A service that is still not ready after about two and a half minutes makes it fail, with the command that shows the logs. Later, `baseveo status` shows as `unhealthy` a service that lost what it needs, such as the database; it becomes `healthy` again by itself.

## Production

`baseveo db push --remote` applies the pending migrations to a self-hosted server, with the same record and the same single transaction as locally. The CLI does not open the SSH tunnel: keep one open to the Postgres port that [`baseveo-infra`](https://github.com/Baseveo/baseveo-infra#migrations-over-ssh) publishes on the server's loopback.

```bash
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:54329:127.0.0.1:5432 user@server
```

In another terminal, name the database in `BASEVEO_DB_URL`, with the server's `API_DB_PASSWORD`. The URL is only read from the environment, since a flag would leave the password in the process list. Percent-encode the special characters of the password. In bash, this reads it without showing it or keeping it in the history:

```bash
read -rs API_DB_PASSWORD
export BASEVEO_DB_URL="postgres://baseveo_api:$API_DB_PASSWORD@127.0.0.1:54329/baseveo"
baseveo db push --remote --dry-run
baseveo db push --remote
```

The command shows the database and the pending migrations, then asks for `yes`; `--yes` skips the question, for CI. It refuses a database without the `baseveo` schema, and a connection to another machine without `sslmode=require`, `verify-ca` or `verify-full`; prefer `verify-full`, the only one that also checks the server's name. Before anything else, even with `--yes` or `--dry-run`, it refuses a superuser, a member of `baseveo_platform`, and a server that does not protect its internal objects yet: [upgrade the server](https://github.com/Baseveo/baseveo-infra#upgrading-an-existing-volume) first. A connection that you deliberately open as the superuser with another tool bypasses every protection.

Releases up to v0.10.0 ran their own copy of the helpers on every remote push. On an upgraded server they are refused before applying anything; on a server that was not upgraded, they can still replace its helpers. Uninstall them from your machines and CI images once your servers are upgraded.

Each pending migration is listed with the start of its SHA-256, and the server records the digest of each migration it applies. The push applies exactly the batch that was shown, or nothing:

- If a migration was edited or added, or another push applied one, between the list and the push, the command stops with `the pending migrations are no longer the confirmed ones`, names the difference and applies nothing. Run `baseveo db push --dry-run` (with `--remote` for a server) again, check the new list, then push.
- If a migration that the database already applied was edited since, every `db push`, even `--dry-run`, stops with `an applied migration was changed`. Put the applied content back (from git) and write the change in a new migration. Migrations applied before the CLI recorded digests cannot be checked: they stay unverified, and nothing marks them as verified afterwards.

Back up the server first: the transaction undoes a migration that fails, not one that drops the wrong column. `seed.sql` is never loaded on a server.

## Edge functions

[Edge functions](https://github.com/Baseveo/baseveo-functions/blob/main/functions.md) run your TypeScript on the project's server: a payment webhook, an email, a call that needs a secret.

```bash
baseveo functions new hello        # baseveo/functions/hello/index.ts and function.json
baseveo start                      # runs their service as soon as the project has a function
baseveo functions serve            # deploys them again at each change, and prints their output
```

`baseveo functions new stripe --access public` starts from a webhook that checks a signature.

| In `baseveo/functions/` | |
| --- | --- |
| `<name>/index.ts` | the function; `index.tsx` and `index.js` work too |
| `<name>/function.json` | its [settings](https://github.com/Baseveo/baseveo-functions/blob/main/functions.md#settings): `access`, `schedules`, limits |
| `<name>/assets/` | files it reads, at `./assets/` |
| `<name>/.env` | its secrets for the local stack, ignored by git and never sent to a server |
| `_shared/` | code that several functions import |
| `deno.json`, `deno.lock` | optional import map, and the versions of the packages. Commit both |

A function imports npm and JSR packages with `npm:zod@4` and `jsr:@std/encoding@1`. The CLI bundles it with the Deno of the service's image, so Docker is all you need. A function cannot import a file from outside `baseveo/functions`. Files whose name starts with a dot never leave your machine.

The local stack isolates functions exactly as a server does, and refuses to run them otherwise. `baseveo doctor` checks the machine: Docker 28.4 or later, cgroups v2 and, on Linux with AppArmor, a profile that it tells you how to load once. `baseveo start --without-functions` starts everything else.

`db reset` deploys every function of the project again, before the seed file.

### Deploy edge functions to a server

```bash
export BASEVEO_URL=https://api.example.com
read -rs BASEVEO_SERVICE_ROLE_KEY && export BASEVEO_SERVICE_ROLE_KEY
baseveo functions secrets set hello API_TOKEN --remote   # asks for the value
baseveo functions deploy --remote                        # every function, or name them
baseveo functions logs hello --remote --follow
baseveo functions rollback hello --remote
```

- `deploy --remote` shows each function, its access and the version it replaces, then asks for `yes`; `--yes` skips the question, for CI. It refuses packages that `deno.lock` does not pin: what runs is what you committed.
- All functions are read and bundled before the first one changes. Each one then changes alone. If one fails, the command says how many were deployed; run it again.
- If someone deployed in the meantime, nothing changes and the command says so. If the answer is lost, run it again: the same files give the same version.
- A function that does not start is refused with its error, and the active version stays.
- A secret is never an argument. `--env-file` sets several at once. Going back to an earlier version keeps the secrets of today.
- The `service_role` key opens the whole project: a CI does not need it, see below. `BASEVEO_URL` must start with `https://`, except on this machine.
- When you deploy every function, the command names those of the server that the project does not have. It deletes none.

### Manage deployed functions

These commands act on the local stack, or with `--remote` on a server:

| Command | |
| --- | --- |
| `baseveo functions list` | the deployed functions, with their access, active version and state |
| `baseveo functions versions <name>` | the kept versions, and which one is active; `rollback <name> --version <n>` goes back to one of them |
| `baseveo functions logs [name]` | the last calls that wrote something or failed, and those in the background; `--failed` keeps the failures, `--limit` takes up to 200 calls (20 by default) and `--follow` goes on with the next ones |
| `baseveo functions disable <name>` | refuses its calls with 404 and keeps the function; `enable <name>` accepts them again |
| `baseveo functions download <name>` | writes the sources of the active version, or of `--version <n>`, in `baseveo/functions`. If a file there differs, nothing is written |
| `baseveo functions delete <name>` | deletes the function with its versions, secrets and records, after a confirmation that `--yes` skips. Your files stay |

### Deploy from Git

A CI deploys with a key of `FUNCTIONS_DEPLOY_KEYS`, a setting of the server's gateway. This key lists, deploys and goes back, and opens nothing else. The CLI reads it from `BASEVEO_FUNCTIONS_DEPLOY_KEY`.

`baseveo functions check` needs no server and no key: it reads each `function.json` with the rules of the service, and bundles the code with the packages that `deno.lock` pins. It does not run the functions. The server does so when it deploys, and refuses one that does not start.

This repository is also a GitHub Action, for Linux runners. This workflow checks pull requests, and deploys what reaches `main`:

```yaml
name: functions
on:
  pull_request:
    paths: ["baseveo/functions/**"]
  push:
    branches: [main]
    paths: ["baseveo/functions/**"]
permissions:
  contents: read
jobs:
  check:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - uses: Baseveo/baseveo-cli@v0.14.0
  deploy:
    if: github.event_name == 'push'
    runs-on: ubuntu-latest
    environment: production
    # One deployment at a time.
    concurrency: functions-production
    steps:
      - uses: actions/checkout@v7
        with:
          persist-credentials: false
      - uses: Baseveo/baseveo-cli@v0.14.0
        with:
          command: deploy
          url: ${{ vars.BASEVEO_URL }}
          deploy-key: ${{ secrets.BASEVEO_FUNCTIONS_DEPLOY_KEY }}
```

| Input | Default | |
| --- | --- | --- |
| `command` | `check` | `check`, or `deploy`, which checks every function before it changes one |
| `functions` | all | names, separated by spaces |
| `directory` | `.` | the folder that contains `baseveo/` |
| `url`, `deploy-key` | none | needed to deploy |
| `version` | the tag of the action | version of the CLI, needed when you pin the action to a commit |

The action downloads the CLI of its version, checks it against the release's `SHA256SUMS` and leaves `baseveo` on the `PATH` of the next steps. Use the version of your server.

Any other CI runs the same two commands, with Docker: `baseveo functions check`, and `baseveo functions deploy --remote --yes`.

## Seed file and dump

`baseveo db reset` loads `baseveo/seed.sql` after the migrations, in one transaction: on an error, none of it is loaded, and the database keeps the migrations and any rows they created. It runs as `baseveo_api`, like the migrations, so it writes the project's tables but not the `auth` schema. `db push` does not load it: the rows would be added again on every push. A project without `seed.sql` (created by an older CLI) skips this step.

Create test users after reset through the Auth admin API so Auth enforces its password policy and hashes the password. Run this example in a local server-side Node.js script with the project's `SERVICE_ROLE_KEY` and a test-only `TEST_PASSWORD` in the environment. Keep both out of browser code and version control.

```js
const response = await fetch('http://127.0.0.1:54400/auth/v1/admin/users', {
  method: 'POST',
  headers: { apikey: process.env.SERVICE_ROLE_KEY, 'Content-Type': 'application/json' },
  body: JSON.stringify({ email: 'tester@example.com', password: process.env.TEST_PASSWORD }),
});
if (!response.ok) throw new Error(`Creating the test user failed with HTTP ${response.status}`);
```

`baseveo db dump` runs `pg_dump` inside the stack's Postgres, as `baseveo_api`, so no Postgres client is needed. It exports all application schemas, including those outside the configured API schema. Repeat `--schema name` to select exact application schema names. Internal, system and extension-owned schemas are excluded, including `auth` and `storage`: users, their password hashes and file records stay out. By default it writes the schema, for example to turn tables made in Studio into a migration; `--data-only` writes the rows as `INSERT` statements, ready for `seed.sql`:

```bash
baseveo db dump -o baseveo/migrations/20261211100000_studio_tables.sql
baseveo db dump --data-only -o baseveo/seed.sql
```

Use `--file path` (or `--output path`, `-o path`) to replace a file with owner-only permissions on Unix. Without a file option, SQL goes to standard output. Review dumps before committing them. Application rows can contain personal data. A seed syntax error reports the line when PostgreSQL supplies a position.

## Types for the SDK

```bash
baseveo gen types -o src/database.ts
```

```ts
import { todosRow } from './database';

const { data } = await baseveo.from('todos', todosRow).select(); // data: TodosRow[]
```

`smallint`, `integer`, `real` and `double precision` become numbers, `bool` booleans, `json` and `jsonb` JSON, enums `z.enum`, and everything else (dates, UUIDs, text) strings. `numeric` (`decimal`) and `bigint` (`int8`) become `z.string()`, through domains and arrays (`numeric[]` gives `z.array(z.string())`), in columns, arguments and results alike: the rest API and Realtime send them as strings holding every digit, since a JavaScript number would round an amount, or a `bigint` key beyond 2^53. See [Numbers](https://github.com/Baseveo/baseveo-rest#numbers); compute with a decimal library, or in SQL. The generated file says so above its first such field. View columns are always nullable: Postgres does not keep their `NOT NULL`.

Each function callable through `/rest/v1/rpc` gives a `{ name, arguments, returns }` definition for `baseveo.rpc`:

```ts
import { addTodoFunction } from './database';

const { data } = await baseveo.rpc(addTodoFunction, { title: 'milk' }); // data: TodosRow
```

Arguments with a default value are optional. The result is an array for a `SETOF` or `TABLE` function, `null` for `void`, the table's schema for a row type, an object for `OUT` parameters, and a nullable value otherwise; a `record` without declared columns or a composite type other than a table gives `z.unknown()`. The versions of an overloaded function share one definition, with unions. Functions rest cannot call (variadic, unnamed arguments, procedures) are skipped.

## Installing

With npm, on macOS, Linux and Windows (x64, and arm64 except on Windows):

```bash
npm install --save-dev @baseveo/cli   # in your project: npx baseveo runs it
```

Everyone on the project and its CI then run the version of `package.json`, which is also the version of the services. The `baseveo` package is the same command, so that `npx baseveo` also works before that. No install script runs: npm installs the package that holds the binary of your system.

Without Node, on macOS and Linux:

```bash
curl -fsSL https://baseveo.com/install.sh | sh
```

The script downloads the latest release, checks it against `SHA256SUMS` and puts `baseveo` in `~/.local/bin`; `BASEVEO_VERSION` and `BASEVEO_INSTALL_DIR` change the version and the folder. Both ways give the binaries of the [GitHub releases](https://github.com/Baseveo/baseveo-cli/releases), which you can also download by hand.

## Service images

`start` uses the `ghcr.io/baseveo/baseveo-<service>` images, at the CLI's version (`latest` for a development CLI). They are public: no registry login is needed.

To run the services from a source folder instead of the published images, `--source` builds them from a folder that contains the `baseveo-gateway`, `baseveo-auth`, `baseveo-rest`, `baseveo-realtime`, `baseveo-storage`, `baseveo-meta` and `baseveo-studio` repos, and `baseveo-functions` for a project with edge functions, at the tag of the CLI's version (a CLI and services of different versions may not start together):

```bash
version=v0.11.0   # the version of your CLI
mkdir -p ~/code/baseveo && cd ~/code/baseveo
for name in gateway auth rest realtime storage meta studio infra; do
  git clone --branch "$version" https://github.com/Baseveo/baseveo-$name.git
done
cd ~/my-app
baseveo start --source ~/code/baseveo
```

## Cloud projects

The cloud offering does not exist yet. `db push` targets the local stack or, with `--remote`, a self-hosted server, and `gen types` the local stack; `baseveo login` and `baseveo link` will add a cloud project as another target, without changing the other commands.

## Developing the CLI

The `e2e` workflow tests the proposed merge on internal pull requests (except Dependabot) and can also run manually. It builds this checkout with the other stack components and runs the [SDK end-to-end suite](https://github.com/Baseveo/baseveo-js#end-to-end-tests-from-source). The job summary lists the exact revisions.

```bash
make check
```

Integration tests (files in temporary folders, catalog and migrations on a throwaway Postgres):

```bash
docker run -d --rm --name baseveo-cli-test-db -e POSTGRES_PASSWORD=test -p 127.0.0.1:55472:5432 postgres:18
BASEVEO_CLI_TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55472/postgres?sslmode=disable' make test-integration
docker stop baseveo-cli-test-db
```

Set `BASEVEO_CLI_TEST_DUMP=1` for the additional Compose tests in `make test-integration`: a dump replayed with `db reset`, and `db push --remote`. Each creates a separate random project, starts only PostgreSQL 18 and removes the test volumes. CI enables it.

Set `BASEVEO_CLI_TEST_SOURCE` to a folder that holds `baseveo-infra` and the service repositories to test the [profiles](#profiles) too: the same services and checks as in `baseveo-infra`, changes of profile with their data, a slow service and a broken one, and [edge functions](#edge-functions), on a machine that can isolate them. The images are built from that folder. The `profiles` CI job runs these tests with the `main` branch of each repository:

```bash
BASEVEO_CLI_TEST_SOURCE=~/code/baseveo go test -count=1 -tags integration -run 'Profile|SlowService' ./internal/command
```

## License

Apache-2.0, see `LICENSE`. `baseveo licenses` prints those of its dependencies. Contributions are signed off with `git commit -s` (DCO), see [CONTRIBUTING.md](https://github.com/Baseveo/.github/blob/main/CONTRIBUTING.md).
