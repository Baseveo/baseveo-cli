# baseveo-cli

CLI Go de Baseveo (`baseveo`).

## Commandes

- `make test`, `make lint`, `make check` (lint, tests, compilation)

## Conventions

- `cmd/baseveo/main.go` ne fait que câbler ; chaque sous-commande vit dans `internal/<domaine>/`.
- La version est injectée à la release : `-ldflags "-X main.version=..."`.
- Imports groupés stdlib, externes, puis `github.com/baseveo`. Tests table-driven avec testify.
