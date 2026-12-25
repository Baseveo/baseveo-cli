#!/usr/bin/env bash
# Runs $COMMAND on the functions of the project in the current folder.
set -euo pipefail

read -r -a names <<< "$FUNCTIONS"
case "$COMMAND" in
  check) exec baseveo functions check -- "${names[@]}" ;;
  deploy)
    # Nothing changes on the server when one function is wrong.
    baseveo functions check -- "${names[@]}"
    exec baseveo functions deploy --remote --yes -- "${names[@]}"
    ;;
  *) echo "::error::The command input is check or deploy"; exit 1 ;;
esac
