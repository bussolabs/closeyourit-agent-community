#!/usr/bin/env bash
# CYAG-30 — the one check every rollout runs on a downloaded release asset, before anything is
# copied to a server:
#
#   script/verify-release.sh <dir> <asset> <X.Y.Z> <owner/repo>
#
# <dir> holds the files downloaded from the GitHub release v<X.Y.Z> of <owner/repo>: the <asset>
# archive, checksums.txt and its signature bundle checksums.txt.sigstore.json.
#
# 1. The signature first. checksums.txt must be signed by the release workflow of <owner/repo> for
#    exactly the tag v<X.Y.Z>, through GitHub's OIDC issuer (.goreleaser.yaml, `signs`). Not by any
#    Sigstore identity, not by another workflow or tag of the same repository: an attacker able to
#    replace the release files can sign them, but not as that workflow on that tag.
# 2. Then the checksum. The archive must appear exactly once in the signed list, with the same
#    SHA-256 it has on disk. A list that verifies says nothing about an archive changed after it.
#
# Either one failing stops here with a non-zero exit and the reason on stderr: the rollout stops
# before touching any server, which stays on the version it had.
#
# Releases published before CYAG-30 carry no signature and are refused: there is no flag to skip
# the check, on purpose. Exit: 0 verified · 1 refused · 2 usage · 3 cosign missing.
set -euo pipefail

ISSUER="https://token.actions.githubusercontent.com"
SIGNED_LIST="checksums.txt"
BUNDLE="checksums.txt.sigstore.json"

usage() {
  echo "usage: script/verify-release.sh <dir> <asset> <X.Y.Z> <owner/repo>" >&2
  exit 2
}

[[ $# -eq 4 ]] || usage
DIR="$1" ASSET="$2" VERSION="$3" REPO="$4"
[[ -d "$DIR" ]] || usage
[[ "$ASSET" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] || usage
[[ "$VERSION" =~ ^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.]+)?$ ]] || usage
[[ "$REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || usage

IDENTITY="https://github.com/${REPO}/.github/workflows/release.yml@refs/tags/v${VERSION}"

refuse() {
  printf 'verify-release: REFUSED %s v%s: %s\n' "$ASSET" "$VERSION" "$*" >&2
  exit 1
}

if ! command -v cosign >/dev/null 2>&1; then
  cat >&2 <<EOF
verify-release: cosign is not installed, nothing was verified and nothing will be installed.
Install it, then run again:
  - from this repository: mise install (the version is pinned in mise.toml)
  - macOS: brew install cosign
  - elsewhere: https://docs.sigstore.dev/cosign/system_config/installation/
EOF
  exit 3
fi

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

for file in "$SIGNED_LIST" "$BUNDLE" "$ASSET"; do
  [[ -f "$DIR/$file" ]] || refuse "$file is missing from the download (a release published before signing was introduced is refused)"
done

# 1. The signature of the checksum list.
if ! output="$(cosign verify-blob \
      --bundle "$DIR/$BUNDLE" \
      --certificate-identity "$IDENTITY" \
      --certificate-oidc-issuer "$ISSUER" \
      "$DIR/$SIGNED_LIST" 2>&1)"; then
  printf '%s\n' "$output" >&2
  refuse "the signature of $SIGNED_LIST does not verify for $IDENTITY"
fi

# 2. The checksum of the archive, read from the list that has just been verified. goreleaser writes
# `<sha256>  <name>`; `*<name>` is the binary-mode form of the same line.
expected="$(awk -v name="$ASSET" '$2 == name || $2 == "*" name { print $1 }' "$DIR/$SIGNED_LIST")"
case "$(printf '%s' "$expected" | grep -c .)" in
  1) ;;
  0) refuse "$ASSET is not listed in the signed $SIGNED_LIST" ;;
  *) refuse "$ASSET is listed more than once in the signed $SIGNED_LIST" ;;
esac
[[ "$expected" =~ ^[0-9a-f]{64}$ ]] || refuse "the signed $SIGNED_LIST holds no valid SHA-256 for $ASSET"

actual="$(sha256_of "$DIR/$ASSET")"
if [[ "$actual" != "$expected" ]]; then
  refuse "checksum mismatch: the signed list says $expected, the downloaded file is $actual — the archive was altered after publishing"
fi

printf 'verify-release: OK %s v%s, sha256 %s, signed by %s\n' "$ASSET" "$VERSION" "$actual" "$IDENTITY"
