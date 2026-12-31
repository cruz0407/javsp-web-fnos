#!/bin/sh
# Build a pinned, signature-verified MKVToolNix CLI (mkvmerge only) for the
# JavSP container image (item 324 phase A).
#
#   scripts/build-mkvmerge.sh --dest /out [--work /tmp/mkvbuild] [--skip-build]
#   scripts/build-mkvmerge.sh --locate-only <source-root>   # diagnostics/contract
#   scripts/build-mkvmerge.sh --parse-packages <file>        # diagnostics/contract
#
# Steps, each failing closed:
#   1. download the pinned source tarball, upstream .sha256 and .sig over HTTPS;
#   2. compare the tarball SHA256 with scripts/mkvtoolnix.lock AND the downloaded
#      upstream .sha256 file (never trust a hash only supplied by the mirror);
#   3. verify the OpenPGP signature with the committed official public key via
#      gpgv and require the exact primary/subkey fingerprints from the lock;
#   4. configure with GUI/DBus disabled and build only the mkvmerge binary;
#   5. install mkvmerge + COPYING + licence/source offer, derive the runtime
#      shared-library package list from ldd/dpkg-query, and assert the version.
#
# Network access happens only in this build script; the runtime image never
# downloads code or dependencies.
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
lock_file="$script_dir/mkvtoolnix.lock"
key_file="$script_dir/mkvtoolnix-signing-key.gpg"
dest=/out
work=/tmp/mkvbuild
skip_build=0
locate_only=
parse_packages=

while [ $# -gt 0 ]; do
  case "$1" in
    --dest) dest=$2; shift 2 ;;
    --work) work=$2; shift 2 ;;
    --lock) lock_file=$2; shift 2 ;;
    --key) key_file=$2; shift 2 ;;
    --skip-build) skip_build=1; shift ;;
    --locate-only) locate_only=$2; shift 2 ;;
    --parse-packages) parse_packages=$2; shift 2 ;;
    -h|--help) sed -n '2,26p' "$0"; exit 0 ;;
    *) echo "build-mkvmerge.sh: unknown argument: $1" >&2; exit 2 ;;
  esac
done

fail() { echo "build-mkvmerge.sh: $*" >&2; exit 1; }
log() { echo "build-mkvmerge.sh: $*" >&2; }

# Rakefile builds each CLI target to src/<program> (for mkvmerge: src/mkvmerge,
# see Rakefile $application_subdirs / $applications; `rake apps:mkvmerge` links
# src/mkvmerge). Also tolerate a future/legacy src/mkvtoolnix/mkvmerge layout,
# but never guess a different program: the resolved path must be an executable
# regular file and must later report the locked version.
resolve_built_mkvmerge() {
  root_dir=$1
  for relative in src/mkvmerge src/mkvtoolnix/mkvmerge; do
    candidate="$root_dir/$relative"
    if [ -f "$candidate" ] && [ -x "$candidate" ]; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
}

# Parse `dpkg-query -S` output for one shared library into one valid Debian
# package name per line. Real output can include:
#   diversion by libc6 from: /lib/x86_64-linux-gnu/libc.so.6
#   diversion by libc6 to: /lib/...
#   libc6:amd64: /lib/x86_64-linux-gnu/libc.so.6
#   pkg1:amd64, pkg2:amd64: /usr/lib/x86_64-linux-gnu/libX.so
# Diversion lines and anything that is not a legal package name are dropped;
# the colon-architecture suffix is stripped (apt resolves the native arch).
parse_dpkg_query_packages() {
  awk '
    /^[ \t]*diversion / { next }
    /: \// {
      line = $0
      sub(/: \/.*$/, "", line)
      n = split(line, parts, ",")
      for (i = 1; i <= n; i++) {
        pkg = parts[i]
        gsub(/^[ \t]+|[ \t]+$/, "", pkg)
        sub(/:.*$/, "", pkg)
        if (pkg ~ /^[a-z0-9][a-z0-9+.-]+$/) print pkg
      }
    }
  '
}

if [ -n "$parse_packages" ]; then
  [ -f "$parse_packages" ] || fail "package input file not found: $parse_packages"
  parse_dpkg_query_packages < "$parse_packages" | awk 'NF' | sort -u
  exit 0
fi

[ -f "$lock_file" ] || fail "lock file missing: $lock_file"
[ -f "$key_file" ] || fail "signing key missing: $key_file"

# shellcheck disable=SC1090
. "$lock_file"

for name in MKVTOOLNIX_VERSION MKVTOOLNIX_SOURCE_URL MKVTOOLNIX_SOURCE_SHA256 \
  MKVTOOLNIX_SHA256_FILE_URL MKVTOOLNIX_SIGNATURE_URL MKVTOOLNIX_SIGNING_KEY_SHA256 \
  MKVTOOLNIX_SIGNING_KEY_FINGERPRINT MKVTOOLNIX_SIGNING_SUBKEY_FINGERPRINT \
  MKVTOOLNIX_SOURCE_FILE MKVTOOLNIX_SOURCE_DIR; do
  eval "value=\${$name:-}"
  [ -n "$value" ] || fail "lock value $name is empty"
done
case "$MKVTOOLNIX_VERSION" in
  latest|*latest*) fail "lock version must be pinned, got '$MKVTOOLNIX_VERSION'" ;;
esac
case "$MKVTOOLNIX_SOURCE_URL" in https://*) ;; *) fail "source URL must be HTTPS" ;; esac
case "$MKVTOOLNIX_SIGNATURE_URL" in https://*) ;; *) fail "signature URL must be HTTPS" ;; esac

# The committed public key must be byte-identical to the verified download.
actual_key_sha=$(sha256sum "$key_file" | awk '{print $1}')
[ "$actual_key_sha" = "$MKVTOOLNIX_SIGNING_KEY_SHA256" ] || \
  fail "committed signing key SHA256 mismatch: $actual_key_sha"

gpgv_bin=$(command -v gpgv || true)
[ -n "$gpgv_bin" ] || fail "gpgv is required"

if [ -n "$locate_only" ]; then
  [ -d "$locate_only" ] || fail "--locate-only directory not found: $locate_only"
  located=$(resolve_built_mkvmerge "$locate_only") || \
    fail "mkvmerge binary was not produced under $locate_only (checked: src/mkvmerge, src/mkvtoolnix/mkvmerge)"
  located_version=$("$located" --version 2>/dev/null | head -n1 || true)
  printf '%s\n' "$located_version" | grep -F "v${MKVTOOLNIX_VERSION}" >/dev/null || \
    fail "located binary does not report v${MKVTOOLNIX_VERSION}: $located"
  printf '%s\n' "$located"
  exit 0
fi

mkdir -p "$work" "$dest"
cd "$work"

fetch() {
  url=$1
  out=$2
  if [ -s "$out" ]; then
    log "using cached $(basename "$out")"
    return 0
  fi
  curl -fsSL --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -o "$out.part" "$url" || \
    fail "download failed: $url"
  mv "$out.part" "$out"
}

log "downloading MKVToolNix $MKVTOOLNIX_VERSION source and verification files"
fetch "$MKVTOOLNIX_SOURCE_URL" "$MKVTOOLNIX_SOURCE_FILE"
fetch "$MKVTOOLNIX_SHA256_FILE_URL" "$MKVTOOLNIX_SOURCE_FILE.sha256"
fetch "$MKVTOOLNIX_SIGNATURE_URL" "$MKVTOOLNIX_SOURCE_FILE.sig"

# 1) pinned SHA256 from the lock.
actual_sha=$(sha256sum "$MKVTOOLNIX_SOURCE_FILE" | awk '{print $1}')
[ "$actual_sha" = "$MKVTOOLNIX_SOURCE_SHA256" ] || \
  fail "source SHA256 mismatch: got $actual_sha want $MKVTOOLNIX_SOURCE_SHA256"
# 2) upstream .sha256 must agree with the lock (do not trust either alone).
upstream_sha=$(awk '{print $1; exit}' "$MKVTOOLNIX_SOURCE_FILE.sha256")
[ "$upstream_sha" = "$MKVTOOLNIX_SOURCE_SHA256" ] || \
  fail "upstream .sha256 disagrees with lock: $upstream_sha"
log "SHA256 verified: $actual_sha"

# 3) OpenPGP signature with the committed key, exact fingerprints required.
sig_output=$("$gpgv_bin" --keyring "$key_file" --status-fd 1 \
  "$MKVTOOLNIX_SOURCE_FILE.sig" "$MKVTOOLNIX_SOURCE_FILE" 2>/dev/null) || \
  fail "gpgv signature verification failed"
printf '%s\n' "$sig_output" | grep -q "VALIDSIG $MKVTOOLNIX_SIGNING_SUBKEY_FINGERPRINT " || \
  fail "signature signing subkey fingerprint mismatch"
printf '%s\n' "$sig_output" | grep -q " $MKVTOOLNIX_SIGNING_KEY_FINGERPRINT\$" || \
  fail "signature primary key fingerprint mismatch"
printf '%s\n' "$sig_output" | grep -q '^\[GNUPG:\] GOODSIG ' || \
  fail "gpgv did not report a good signature"
log "OpenPGP signature verified (primary $MKVTOOLNIX_SIGNING_KEY_FINGERPRINT)"

if [ "$skip_build" = 0 ]; then
  rm -rf "$MKVTOOLNIX_SOURCE_DIR"
  tar -xJf "$MKVTOOLNIX_SOURCE_FILE"
  [ -f "$MKVTOOLNIX_SOURCE_DIR/configure" ] || \
    fail "configure missing in extracted source (need xz/tar and a complete tarball)"
  cd "$MKVTOOLNIX_SOURCE_DIR"

  # CLI only: no Qt GUI widgets/multimedia/svg, no DBus, no update checks.
  # The build stage installs the compile-time dependencies listed in
  # packaging/debian/control.erb.
  ./configure \
    --prefix=/usr \
    --enable-gui=no \
    --disable-dbus \
    --enable-update-check=no
  # Build only the mkvmerge CLI target (not mkvinfo/mkvextract/mkvpropedit/GUI).
  rake apps:mkvmerge DRAKETHREADS="${DRAKETHREADS:-$(nproc 2>/dev/null || echo 2)}"
  mkvmerge_bin=$(resolve_built_mkvmerge "$(pwd)") || \
    fail "mkvmerge binary was not produced (checked: src/mkvmerge, src/mkvtoolnix/mkvmerge)"
  log "using built binary: $mkvmerge_bin"
  strip "$mkvmerge_bin" || true
  install -m 0755 "$mkvmerge_bin" "$dest/mkvmerge"
  install -m 0644 COPYING "$dest/COPYING.mkvtoolnix"
  printf 'MKVToolNix %s source tarball: %s\nSHA256: %s\nSignature: %s\nSigning key: %s\n' \
    "$MKVTOOLNIX_VERSION" "$MKVTOOLNIX_SOURCE_URL" "$MKVTOOLNIX_SOURCE_SHA256" \
    "$MKVTOOLNIX_SIGNATURE_URL" "$MKVTOOLNIX_SIGNING_KEY_URL" \
    > "$dest/MKVTOOLNIX-SOURCE-OFFER.txt"
  # Force the linker to resolve every shared object for the runtime manifest.
  ldd "$dest/mkvmerge" > "$dest/mkvmerge.ldd"
  if grep -q "not found" "$dest/mkvmerge.ldd"; then
    cat "$dest/mkvmerge.ldd" >&2
    fail "mkvmerge has unresolved shared libraries in the build stage"
  fi
  awk '/=> \// {print $3} /^\t\/.*\.so/ {print $1}' "$dest/mkvmerge.ldd" \
    > "$dest/mkvmerge-runtime-libs.txt"
  : > "$dest/mkvmerge-runtime-packages.txt"
  while IFS= read -r lib; do
    case "$lib" in
      /*) ;;
      *) continue ;;
    esac
    [ -e "$lib" ] || continue
    # dpkg-query -S may print diversion lines ("diversion by libc6 from: ...")
    # and comma/multi-arch package lists; parse_dpkg_query_packages keeps only
    # legal package names (stripping :arch) so the runtime apt manifest never
    # contains words like "diversion".
    if ! query_output=$(dpkg-query -S "$lib" 2>/dev/null); then
      query_output=""
    fi
    printf '%s\n' "$query_output" | parse_dpkg_query_packages | while IFS= read -r pkg; do
      case "$pkg" in
        libc-bin|libc6|libc6-dev|libstdc++6|libgcc-s1|gcc-*|g++-*) continue ;;
      esac
      printf '%s\n' "$pkg" >> "$dest/mkvmerge-runtime-packages.txt"
    done
  done < "$dest/mkvmerge-runtime-libs.txt"
  rm -f "$dest/mkvmerge-runtime-libs.txt"
  sort -u -o "$dest/mkvmerge-runtime-packages.txt" "$dest/mkvmerge-runtime-packages.txt"
  # Fail the build if the manifest ever contains a non-package token.
  if grep -Ev '^[a-z0-9][a-z0-9+.-]+$' "$dest/mkvmerge-runtime-packages.txt" | grep -q .; then
    cat "$dest/mkvmerge-runtime-packages.txt" >&2
    fail "invalid package name in mkvmerge runtime manifest"
  fi
  log "runtime packages: $(tr '\n' ' ' < "$dest/mkvmerge-runtime-packages.txt")"
fi

[ -x "$dest/mkvmerge" ] || fail "missing $dest/mkvmerge after build"
version_output=$("$dest/mkvmerge" --version)
printf '%s\n' "$version_output" | head -n1 | grep -F "v${MKVTOOLNIX_VERSION}" >/dev/null || {
  printf '%s\n' "$version_output" >&2
  fail "built mkvmerge version does not match v${MKVTOOLNIX_VERSION}"
}
log "installed $dest/mkvmerge: $(printf '%s\n' "$version_output" | head -n1)"
