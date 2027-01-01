#!/usr/bin/env bash
set -euo pipefail

version=${1:?usage: bash scripts/build-release.sh vMAJOR.MINOR.PATCH [output-dir]}
if [[ ! $version =~ ^v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf 'Unsupported stable release version: %s\n' "$version" >&2
  exit 1
fi
out=${2:-dist/release/$version}
mkdir -p "$(dirname "$out")"
if ! mkdir "$out"; then
  printf 'Release output must be a new directory: %s\n' "$out" >&2
  exit 1
fi
out=$(cd "$out" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

for os in linux darwin windows; do
  for arch in amd64 arm64; do
    printf 'Building Holgut %s for %s/%s\n' "$version" "$os" "$arch"
    archive="holgut_${version}_${os}_${arch}"
    dir="$stage/$archive"
    mkdir "$dir"
    binary=holgut
    if [[ $os == windows ]]; then
      binary=holgut.exe
    fi
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" "${GO:-go}" build -mod=readonly -trimpath \
      -ldflags "-s -w -X github.com/TommyBlackrock/holgut/internal/buildinfo.releaseVersion=$version" \
      -o "$dir/$binary" ./cmd/holgut
    cp LICENSE README.md "$dir/"
    if [[ $os == windows ]]; then
      (cd "$stage" && zip -q "$out/$archive.zip" "$archive/$binary" "$archive/LICENSE" "$archive/README.md")
    else
      COPYFILE_DISABLE=1 tar -czf "$out/$archive.tar.gz" -C "$stage" "$archive"
    fi
  done
done

cd "$out"
LC_ALL=C
export LC_ALL
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum ./*.tar.gz ./*.zip > SHA256SUMS
else
  shasum -a 256 ./*.tar.gz ./*.zip > SHA256SUMS
fi
