#!/usr/bin/env bash
set -euo pipefail

verify="$(cd "$(dirname "$0")" && pwd)/verify-release-tag.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
git init -q
mkdir hooks
git config core.hooksPath "$work/hooks"
git config user.name "Holgut Release Test"
git config user.email "release-test@example.invalid"
git config commit.gpgsign false
git config tag.gpgsign false
git commit -q --allow-empty -m 'on main'
git update-ref refs/remotes/origin/main HEAD

ssh-keygen -q -t ed25519 -N '' -f "$work/test-signing"
git config gpg.format ssh
git config user.signingkey "$work/test-signing"
export RELEASE_ALLOWED_SIGNERS="release-test@example.invalid $(< "$work/test-signing.pub")"

reject() {
  local version=$1 expected=$2
  shift 2
  if "$@" bash "$verify" "$version" > diagnostic 2>&1; then
    printf 'Invalid tag unexpectedly accepted: %s\n' "$version" >&2
    return 1
  fi
  if ! grep -Fq "$expected" diagnostic; then
    printf 'Unexpected tag rejection: %s\n' "$version" >&2
    cat diagnostic >&2
    return 1
  fi
}

git tag -s v0.4.0 -m 'trusted release'
bash "$verify" v0.4.0
reject v0.4.0 'RELEASE_ALLOWED_SIGNERS must contain' env RELEASE_ALLOWED_SIGNERS=
ssh-keygen -q -t ed25519 -N '' -f "$work/untrusted"
reject v0.4.0 'No principal matched' env "RELEASE_ALLOWED_SIGNERS=other@example.invalid $(< "$work/untrusted.pub")"

git tag -a --no-sign v0.4.1 -m 'annotated but unsigned'
reject v0.4.1 'must carry an SSH signature' env
git tag v0.4.2
reject v0.4.2 'Expected an annotated tag' env
git update-ref refs/tags/v0.4.3 "$(git rev-parse refs/tags/v0.4.0)"
reject v0.4.3 'signed name matches' env
reject v0.04.0 'Unsupported stable release tag' env

git commit -q --allow-empty -m 'not on main'
git tag -s v0.4.4 -m 'not on main'
reject v0.4.4 'on origin/main' env
reject v0.4.0 'checked-out commit' env
printf 'Release tag verification tests passed\n'
