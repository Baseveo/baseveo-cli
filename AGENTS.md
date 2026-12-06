# baseveo-cli

CLI Go de Baseveo (`baseveo`). Commandes et usage dans `README.md`.

## Commandes

- `make test` : tests unitaires (`go test -race ./...`), sans Docker, base, disque ni réseau
- `make test-integration` : fichiers dans des dossiers temporaires, catalogue et migrations sur un Postgres jetable (`BASEVEO_CLI_TEST_DATABASE_URL`, en superutilisateur)
- `make lint`, `make check` (lint, tests unitaires, compilation)
- `make release VERSION=vX.Y.Z` : binaires de toutes les plateformes dans `dist/vX.Y.Z/`, avec `SHA256SUMS`
- Release (`.github/workflows/release.yml`, à chaque tag `v*.*.*`) : tests, binaires, release GitHub ; voir `baseveo-docs/releasing.md`
- CI (`.github/workflows/check.yml`, à chaque push sur `main` et pull request) : lint, `make test build`, puis `make test-integration` sur un Postgres 18 jetable

## Structure

- `cmd/baseveo/main.go` ne fait que câbler l'environnement réel (`command.Environment`) ; la version est injectée à la release : `-ldflags "-X main.version=..."`.
- `internal/command` : arbre cobra, une fonction par commande ; tout ce qui sort du processus passe par `Environment` (sorties, Docker, horloge, hasard).
- `internal/project` : `baseveo/config.yaml`, `baseveo/.env`, fichiers créés par `init`. Partie pure testée en unitaire, lecture et écriture des fichiers dans `files.go`.
- `internal/stack` : modèle Compose embarqué (`compose.yaml.tmpl`), interface `Docker`, `ExecDocker` qui lance la vraie commande.
- `internal/migration` : noms des migrations, migrations en attente, application avec `baseveo-go/migrate` (schéma `baseveo_migrations`).
- `internal/typegen` : lecture du catalogue et rendu des schémas zod, tables et vues (`typegen.go`) et fonctions appelables (`functions.go`, mêmes exclusions que `baseveo-rest`).

## Règles à ne pas casser

- `baseveo/.env` est écrit en `0600` et ignoré par git ; `init` refuse d'écraser un projet existant, pour ne jamais changer les secrets d'une pile qui tourne.
- La pile locale ne publie que le gateway et Postgres, sur `127.0.0.1` seulement.
- `db reset` demande `yes` (ou `--yes`) avant de supprimer quoi que ce soit.
- Toute connexion à la base passe par `project.PoolConfig`, qui fixe `search_path` au schéma exposé : sinon `"$user"` peut envoyer les tables sans schéma hors de portée de l'API (le superutilisateur `baseveo` porte le nom du schéma interne `baseveo`).
- Aucun service ni commande du CLI ne se connecte en superutilisateur : services avec `baseveo_api`, `baseveo_auth` ou `baseveo_realtime`, `db push` et `gen types` avec `baseveo_api`. Le superutilisateur ne sert qu'à `10-baseveo-users.sh`, que `start` relance à chaque fois.
- Aucune commande cloud tant que l'API du cloud n'existe pas : pas de simulation (décision 0008).

## Conventions

- Imports groupés stdlib, externes, puis `github.com/baseveo`. Tests table-driven avec testify, Arrange-Act-Assert.
- Le modèle Compose suit `baseveo-infra/compose/docker-compose.yml` : un changement de variable d'un service se reporte dans les deux.
- `internal/stack/10-baseveo-users.sh` est une copie de `baseveo-infra/compose/postgres/initdb/10-baseveo-users.sh` : les deux restent identiques (`cmp` les compare).
- `github.com/baseveo/baseveo-go` est vendorisé dans `vendor/` : après un nouveau tag, `go get github.com/baseveo/baseveo-go@<tag> && go mod tidy && go mod vendor`.
