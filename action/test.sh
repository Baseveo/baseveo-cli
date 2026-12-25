#!/usr/bin/env bash
# Tests the scripts of the action, with a curl that gives files of a local folder.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
folder=$(mktemp -d)
trap 'rm -rf "$folder"' EXIT
fail() { echo "FAILED: $1" >&2; exit 1; }

mkdir "$folder/release"
# shellcheck disable=SC2016 # For the script it writes.
printf '#!/usr/bin/env bash\nprintf "%%s|" "$@"\n[[ "$1 $2" != "functions check" || "$*" != *bad* ]]\n' > "$folder/release/baseveo_v1.2.3_linux_amd64"
(cd "$folder/release" && sha256sum baseveo_* > SHA256SUMS)

export PATH="$here/testdata:$PATH" RELEASE="$folder/release" RUNNER_TEMP="$folder/temp" RUNNER_OS=Linux RUNNER_ARCH=X64 GITHUB_PATH="$folder/path"
install() { rm -rf "$RUNNER_TEMP" "$GITHUB_PATH"; mkdir "$RUNNER_TEMP"; VERSION=$1 "$here/install.sh" 2>&1; }

for version in "" main 1f0c2d3 'v1.2.3/../../x' v1.2; do
  if install "$version" > /dev/null; then fail "the version '$version' is accepted"; fi
done
if install v9.9.9 > /dev/null; then fail "a version that does not exist is accepted"; fi
if RUNNER_OS=Windows install v1.2.3 > /dev/null; then fail "Windows is accepted"; fi

install v1.2.3 > /dev/null || fail "a good release is refused"
PATH="$(cat "$GITHUB_PATH"):$PATH"
run() { COMMAND=$1 FUNCTIONS=$2 "$here/run.sh"; }
[[ "$(run check "")" == "functions|check|--|" ]] || fail "check all"
[[ "$(run deploy " a  b ")" == "functions|check|--|a|b|functions|deploy|--remote|--yes|--|a|b|" ]] || fail "deploy two"
# shellcheck disable=SC2016 # Nothing may expand it.
[[ "$(run check '$(id) --yes')" == 'functions|check|--|$(id)|--yes|' ]] || fail "a name is not a command"
if output=$(run deploy bad) || [[ "$output" == *deploy* ]]; then fail "a wrong function is deployed"; fi
if run delete "" > /dev/null; then fail "an unknown command is accepted"; fi

for sums in "" "$(printf '%064d  baseveo_v1.2.3_linux_amd64' 0)"; do
  echo "$sums" > "$RELEASE/SHA256SUMS"
  if install v1.2.3 > /dev/null; then fail "a wrong checksum is accepted"; fi
  [[ ! -e "$GITHUB_PATH" && ! -e "$RUNNER_TEMP/baseveo-cli-v1.2.3/baseveo" ]] || fail "something was installed"
done
echo "The action installs only what matches the checksums, and passes its inputs as they are"
