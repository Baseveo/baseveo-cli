#!/usr/bin/env bash
# Installs the CLI of $VERSION for the next steps of a GitHub job, after a check of its SHA256SUMS.
set -euo pipefail

fail() { echo "::error::$1"; exit 1; }

# The version goes into a URL and file names.
[[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] ||
  fail "Set the version input to a version of the CLI, such as v0.14.0: the action is not used by its version tag"
case "$RUNNER_OS-$RUNNER_ARCH" in
  Linux-X64) system=linux_amd64 ;;
  Linux-ARM64) system=linux_arm64 ;;
  *) fail "This action needs a Linux runner with Docker" ;;
esac

name=baseveo_${VERSION}_$system
release=https://github.com/Baseveo/baseveo-cli/releases/download/$VERSION
folder=$RUNNER_TEMP/baseveo-cli-$VERSION
mkdir -p "$folder"
cd "$folder"
for file in "$name" SHA256SUMS; do
  curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --retry 3 --output "$file" "$release/$file" ||
    fail "Cannot download $file of $VERSION"
done
awk -v name="$name" '$2 == name' SHA256SUMS > expected
if [[ ! -s expected ]] || ! sha256sum --check --quiet --strict expected; then
  rm -f "$name"
  fail "$name does not match SHA256SUMS: nothing was installed"
fi
mv "$name" baseveo
chmod 755 baseveo
echo "$folder" >> "$GITHUB_PATH"
