#!/usr/bin/env bash
set -euo pipefail

version=${1:?usage: bash scripts/verify-release-tag.sh vMAJOR.MINOR.PATCH}
if [[ ! $version =~ ^v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf 'Unsupported stable release tag: %s\n' "$version" >&2
  exit 1
fi
if [[ -z ${RELEASE_ALLOWED_SIGNERS:-} ]]; then
  printf 'RELEASE_ALLOWED_SIGNERS must contain trusted SSH signing public keys\n' >&2
  exit 1
fi

tag="refs/tags/$version"
if [[ $(git for-each-ref --format='%(tag)' "$tag") != "$version" ]]; then
  printf 'Expected an annotated tag whose signed name matches %s\n' "$version" >&2
  exit 1
fi
if [[ $(git for-each-ref --format='%(object)' "$tag") != "$(git rev-parse HEAD)" ]] ||
  ! git merge-base --is-ancestor HEAD refs/remotes/origin/main; then
  printf 'Release tag must point to the checked-out commit on origin/main\n' >&2
  exit 1
fi
signature=$(git for-each-ref --format='%(contents:signature)' "$tag")
if [[ $signature != '-----BEGIN SSH SIGNATURE-----'* ]]; then
  printf 'Release tag must carry an SSH signature\n' >&2
  exit 1
fi

allowed=$(mktemp)
trap 'rm -f "$allowed"' EXIT
printf '%s\n' "$RELEASE_ALLOWED_SIGNERS" > "$allowed"
git -c gpg.format=ssh -c "gpg.ssh.allowedSignersFile=$allowed" verify-tag "$tag"
