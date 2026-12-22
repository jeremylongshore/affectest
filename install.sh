#!/bin/sh
# Install a released affectest binary.
#
#   sh install.sh v0.1.0                 # a specific release
#   sh install.sh                        # the latest stable release
#
# Downloads the archive for this machine and checksums.txt from the GitHub
# release, refuses to install unless the archive's SHA-256 matches, and puts
# the binary in $AFFECTEST_INSTALL_DIR (default: $HOME/.local/bin).
# If cosign is installed, the signature over checksums.txt is verified too,
# and a failed verification stops the install.
# Set AFFECTEST_RELEASE_BASE to fetch the same files from a mirror; the
# checksum and signature checks still apply.
set -eu

repo="jeremylongshore/affectest"
dest="${AFFECTEST_INSTALL_DIR:-$HOME/.local/bin}"
tag="${1:-}"

say() { printf 'affectest install: %s\n' "$*"; }
die() { printf 'affectest install: %s\n' "$*" >&2; exit 1; }

command -v curl >/dev/null 2>&1 || die "curl is required"
command -v tar >/dev/null 2>&1 || die "tar is required"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported system $(uname -s); on Windows download the .zip from the releases page" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) die "unsupported machine type $(uname -m)" ;;
esac

if [ -z "$tag" ]; then
  # The redirect target of /releases/latest names the latest stable tag.
  tag="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest" | sed 's#.*/tag/##')"
  case "$tag" in
    v[0-9]*) ;;
    *) die "there is no stable release yet; pass a tag, for example: sh install.sh v0.1.0-rc.1" ;;
  esac
fi
case "$tag" in
  v[0-9]*) ;;
  *) die "a release tag looks like v0.1.0, not '$tag'" ;;
esac

version="${tag#v}"
archive="affectest_${version}_${os}_${arch}.tar.gz"
# AFFECTEST_RELEASE_BASE points at a mirror of one release's files (also used by the tests).
base="${AFFECTEST_RELEASE_BASE:-https://github.com/$repo/releases/download/$tag}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT INT TERM

say "downloading $archive ($tag)"
curl -fsSL -o "$work/$archive" "$base/$archive" || die "could not download $base/$archive"
curl -fsSL -o "$work/checksums.txt" "$base/checksums.txt" || die "could not download $base/checksums.txt"

want="$(awk -v f="$archive" '$2 == f { print $1 }' "$work/checksums.txt")"
[ -n "$want" ] || die "checksums.txt has no entry for $archive"
if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "$work/$archive" | awk '{ print $1 }')"
elif command -v shasum >/dev/null 2>&1; then
  got="$(shasum -a 256 "$work/$archive" | awk '{ print $1 }')"
else
  die "sha256sum or shasum is required to check the download"
fi
[ "$got" = "$want" ] || die "checksum mismatch for $archive (expected $want, got $got); nothing installed"
say "checksum matches"

if command -v cosign >/dev/null 2>&1; then
  curl -fsSL -o "$work/checksums.txt.sigstore.json" "$base/checksums.txt.sigstore.json" ||
    die "could not download the signature for checksums.txt"
  # Releases carry a Sigstore v0.3 bundle (written by cosign 3). cosign 2.4 and
  # later read it with --new-bundle-format; cosign 3 reads it either way and
  # accepts the flag. Older cosign cannot read it and fails closed below.
  if ! cosign verify-blob --new-bundle-format \
    --bundle "$work/checksums.txt.sigstore.json" \
    --certificate-identity "https://github.com/$repo/.github/workflows/release.yml@refs/tags/$tag" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    "$work/checksums.txt" >/dev/null 2>&1; then
    have="$(cosign version 2>/dev/null | awk '/GitVersion/ { print $2 }')"
    die "the signature on checksums.txt did not verify with cosign ${have:-of unknown version} (cosign 2.4 or later is needed); nothing installed"
  fi
  say "signature verified (signed by this repository's release workflow for $tag)"
else
  say "cosign is not installed, so the signature was not checked (the checksum was)"
fi

tar -xzf "$work/$archive" -C "$work" affectest || die "could not unpack $archive"
mkdir -p "$dest"
# Write beside the destination, then rename: a failed copy never leaves a half-written binary.
cp "$work/affectest" "$dest/.affectest.new"
chmod 0755 "$dest/.affectest.new"
mv -f "$dest/.affectest.new" "$dest/affectest"

say "installed $("$dest/affectest" version) to $dest/affectest"
case ":$PATH:" in
  *":$dest:"*) ;;
  *) say "note: $dest is not on your PATH" ;;
esac
