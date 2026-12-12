#!/bin/sh
# Prove install.sh on a release built here: it installs when the checksum
# matches and installs nothing when it does not. No network: the "release" is a
# directory served through a file:// URL. cosign is kept off PATH for the
# first cases (as for a user without it); stand-in cosign programs then check
# what the signature step asks for and that a failed check installs nothing.
set -eu

root="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT INT TERM
failures=0
pass() { printf 'ok   %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1"; failures=$((failures + 1)); }

case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; *) echo "skipped: not Linux or macOS"; exit 0 ;; esac
case "$(uname -m)" in x86_64 | amd64) arch=amd64 ;; arm64 | aarch64) arch=arm64 ;; *) echo "skipped: unknown machine"; exit 0 ;; esac

tag=v9.9.9-test.1
archive="code-intel_${tag#v}_${os}_${arch}.tar.gz"
release="$work/release"
mkdir -p "$release" "$work/build"
(cd "$root" && CGO_ENABLED=0 go build -ldflags "-X main.version=$tag" -o "$work/build/code-intel" ./cmd/code-intel)
tar -czf "$release/$archive" -C "$work/build" code-intel
if command -v sha256sum >/dev/null 2>&1; then
  sum="$(sha256sum "$release/$archive" | awk '{ print $1 }')"
else
  sum="$(shasum -a 256 "$release/$archive" | awk '{ print $1 }')"
fi
printf '%s  %s\n' "$sum" "$archive" >"$release/checksums.txt"

# A PATH with what install.sh needs and nothing else, so cosign is never found.
tools="$work/tools"
mkdir -p "$tools"
for tool in sh curl tar gzip awk sed uname mktemp cp mv rm chmod mkdir sha256sum shasum; do
  found="$(command -v "$tool" 2>/dev/null || true)"
  [ -n "$found" ] && ln -s "$found" "$tools/$tool"
done

install_to() { # <dir> [tag]
  env -i PATH="$tools" HOME="$work/home" CODE_INTEL_INSTALL_DIR="$1" \
    CODE_INTEL_RELEASE_BASE="file://$release" sh "$root/install.sh" "${2:-$tag}"
}

if install_to "$work/bin" >"$work/out1" 2>&1 && [ "$("$work/bin/code-intel" version)" = "$tag" ]; then
  pass 'installs the binary when the checksum matches'
else
  fail 'installs the binary when the checksum matches'; cat "$work/out1"
fi
if grep -q 'signature was not checked' "$work/out1"; then
  pass 'says so when the signature was not checked'
else
  fail 'says so when the signature was not checked'
fi

printf '%064d  %s\n' 0 "$archive" >"$release/checksums.txt"
if install_to "$work/bin2" >"$work/out2" 2>&1; then
  fail 'refuses a download whose checksum does not match'
elif [ -e "$work/bin2/code-intel" ]; then
  fail 'installs nothing after a checksum mismatch'
else
  pass 'refuses a download whose checksum does not match and installs nothing'
fi

printf '%s  %s\n' "$sum" "some-other-file.tar.gz" >"$release/checksums.txt"
if install_to "$work/bin3" >"$work/out3" 2>&1 || [ -e "$work/bin3/code-intel" ]; then
  fail 'refuses an archive that checksums.txt does not list'
else
  pass 'refuses an archive that checksums.txt does not list'
fi

if install_to "$work/bin4" not-a-tag >"$work/out4" 2>&1 || [ -e "$work/bin4/code-intel" ]; then
  fail 'refuses a tag that is not a version'
else
  pass 'refuses a tag that is not a version'
fi

# The signature step, with stand-in cosign programs (a real check needs a
# signed release; scripts/test-install.sh cannot sign). Each records its
# arguments so the test can see what install.sh asked it to verify.
printf '%s  %s\n' "$sum" "$archive" >"$release/checksums.txt"
printf '{}\n' >"$release/checksums.txt.sigstore.json"
fake_cosign() { # <exit code for verify-blob>
  rm -f "$tools/cosign"
  cat >"$tools/cosign" <<FAKE
#!/bin/sh
if [ "\$1" = version ]; then echo 'GitVersion:    v2.9.9-fake'; exit 0; fi
printf '%s\n' "\$*" >>"$work/cosign-args"
exit $1
FAKE
  chmod +x "$tools/cosign"
}

fake_cosign 0
if install_to "$work/bin5" >"$work/out5" 2>&1 && grep -q 'signature verified' "$work/out5" &&
  grep -q -- "--new-bundle-format" "$work/cosign-args" &&
  grep -q -- "--certificate-identity https://github.com/jeremylongshore/code-intel/.github/workflows/release.yml@refs/tags/$tag" "$work/cosign-args"; then
  pass 'verifies the signature with the new bundle format and this repository release identity'
else
  fail 'verifies the signature with the new bundle format and this repository release identity'; cat "$work/out5" "$work/cosign-args"
fi

fake_cosign 1
if install_to "$work/bin6" >"$work/out6" 2>&1 || [ -e "$work/bin6/code-intel" ]; then
  fail 'refuses when the signature does not verify'
elif grep -q 'with cosign v2.9.9-fake (cosign 2.4 or later is needed); nothing installed' "$work/out6"; then
  pass 'refuses when the signature does not verify, naming the cosign version'
else
  fail 'refuses when the signature does not verify, naming the cosign version'; cat "$work/out6"
fi
rm -f "$tools/cosign"

if [ "$failures" -eq 0 ]; then echo 'all cases passed'; else echo "$failures case(s) failed"; exit 1; fi
