# baseforge-cli

CLI Go de Baseforge (`baseforge`).

## Commandes

- `make test`, `make lint`, `make check` (lint, tests, compilation)

## Conventions

- `cmd/baseforge/main.go` ne fait que câbler ; chaque sous-commande vit dans `internal/<domaine>/`.
- La version est injectée à la release : `-ldflags "-X main.version=..."`.
- Imports groupés stdlib, externes, puis `github.com/marcforlacroix`. Tests table-driven avec testify.
