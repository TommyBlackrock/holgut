#!/usr/bin/env bash
set -euo pipefail

version=${1:?usage: bash scripts/test-release-archives.sh VERSION ARCHIVE_DIR}
bundles=$(cd "${2:?archive directory required}" && pwd)
scripts=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

(
  cd "$bundles"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c SHA256SUMS
  else
    shasum -a 256 -c SHA256SUMS
  fi
)

for os in linux darwin windows; do
  for arch in amd64 arm64; do
    archive="holgut_${version}_${os}_${arch}"
    binary=holgut
    if [[ $os == windows ]]; then
      binary=holgut.exe
      unzip -q "$bundles/$archive.zip" -d "$work"
    else
      tar -xzf "$bundles/$archive.tar.gz" -C "$work"
      test -x "$work/$archive/$binary"
    fi
    for entry in "$binary" LICENSE README.md; do
      test -s "$work/$archive/$entry"
    done
    go version -m "$work/$archive/$binary" > "$work/metadata"
    grep -Fxq "$(printf '\tbuild\tGOOS=%s' "$os")" "$work/metadata"
    grep -Fxq "$(printf '\tbuild\tGOARCH=%s' "$arch")" "$work/metadata"
  done
done

os=$(go env GOHOSTOS)
arch=$(go env GOHOSTARCH)
binary="$work/holgut_${version}_${os}_${arch}/holgut"
if [[ $os == windows ]]; then
  binary+=.exe
fi
if [[ $("$binary" version) != "$version" ]]; then
  printf 'Native binary did not report %s\n' "$version" >&2
  exit 1
fi
bash "$scripts/test-validate-sarif.sh" "$binary"
