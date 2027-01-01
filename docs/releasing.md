# Holgut Releases

## Maintainer Setup

The [release workflow](../.github/workflows/release.yml) accepts annotated
SSH-signed stable `v0.x.y` and `v1.x.y` tags from `main` in the upstream repository.
Before the first release, set the repository Actions variable
`RELEASE_ALLOWED_SIGNERS` to the trusted **public** SSH signing keys in
[allowed signers format](https://git-scm.com/docs/git-config#Documentation/git-config.txt-gpgsshallowedSignersFile),
one principal and public key per line. No private key goes into Actions.
Restrict creation of `v*` tags to release maintainers and block updates and
deletions with a [tag ruleset](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets).
The ruleset matters because a tag selects the workflow revision itself.

From a clean checkout of the reviewed `main` commit whose CI passed, choose an
unused version. For example, with an authorized SSH signing key configured:

```bash
git -c gpg.format=ssh tag -s v0.4.0 -m "Holgut v0.4.0"
git push origin refs/tags/v0.4.0
```

The first command creates a local tag only. The push makes that Git tag public
and starts the workflow. The workflow verifies the tag, builds and tests six
archives and creates an **unpublished draft**. Review the draft's notes, assets,
and checksums before publishing it manually. Do not move or reuse a published
tag. If the draft already exists, inspect it before rerunning or publishing;
the workflow does not overwrite it. See the
[GitHub CLI release creation reference](https://cli.github.com/manual/gh_release_create).

## Assets

Each archive contains the CLI, `LICENSE`, and `README.md`:

| OS | Architectures | Archive |
| --- | --- | --- |
| Linux | amd64, arm64 | `.tar.gz` |
| macOS | amd64, arm64 | `.tar.gz` |
| Windows | amd64, arm64 | `.zip` |

Pick your archive under [GitHub Releases](https://github.com/TommyBlackrock/holgut/releases)
and download `SHA256SUMS` from the same release. To verify a single
archive, from the directory with the downloaded files, for example on macOS ARM:

```bash
grep -F '  ./holgut_v0.4.0_darwin_arm64.tar.gz' SHA256SUMS | shasum -a 256 -c
```

On Linux, use `sha256sum -c` instead of `shasum -a 256 -c`.
After extraction, `holgut version` (or `holgut.exe version` on Windows)
must print the exact tag. SHA-256 verifies the downloaded bytes against
the release manifest; it is not an artifact signature.

## Local Dry Run

These commands build and verify archives without creating a tag or contacting
the GitHub Releases API. Use a new output directory:

```bash
bash scripts/build-release.sh v0.4.0 dist/local-v0.4.0
bash scripts/test-release-archives.sh v0.4.0 dist/local-v0.4.0
```

The build uses the current checkout and may fetch Go modules. Verification
checks all six archives, their SHA-256 values and target builds, then runs
the native binary against clean and failing SARIF fixtures. It needs Go, Bash,
`tar`, `zip`, `unzip`, `jq` and `sha256sum` or `shasum`. SBOMs, multi-arch
container publication, platform signing and asset attestations are separate work.
