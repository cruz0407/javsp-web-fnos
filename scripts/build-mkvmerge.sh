#!/bin/sh
# Build a pinned, signature-verified MKVToolNix CLI (mkvmerge only) for the
# JavSP container image (item 324 phase A).
#
#   scripts/build-mkvmerge.sh --dest /out [--work /tmp/mkvbuild] [--skip-build]
#   scripts/build-mkvmerge.sh --locate-only <source-root>   # diagnostics/contract
#   scripts/build-mkvmerge.sh --parse-packages <file>        # diagnostics/contract
#   scripts/build-mkvmerge.sh --resolve-runtime-packages <ldd-file> <manifest-out>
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
resolve_ldd=
resolve_out=

while [ $# -gt 0 ]; do
  case "$1" in
    --dest) dest=$2; shift 2 ;;
    --work) work=$2; shift 2 ;;
    --lock) lock_file=$2; shift 2 ;;
    --key) key_file=$2; shift 2 ;;
    --skip-build) skip_build=1; shift ;;
    --locate-only) locate_only=$2; shift 2 ;;
    --parse-packages) parse_packages=$2; shift 2 ;;
    --resolve-runtime-packages) resolve_ldd=$2; resolve_out=$3; shift 3 ;;
    -h|--help) sed -n '2,27p' "$0"; exit 0 ;;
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

# Basic runtime packages that are always present in the runtime base image and
# are excluded from the extra apt manifest (glibc/libstdc++/libgcc toolchain).
is_basic_runtime_package() {
  case "$1" in
    libc-bin|libc6|libc6-dev|libstdc++6|libgcc-s1|gcc-*|g++-*) return 0 ;;
  esac
  return 1
}

# Basic loaders/glibc-style libraries: if dpkg-query cannot map them on an
# unusual layout they are still part of the base image/ld.so, so an unmapped
# loader is skipped. Any non-basic unmapped library (e.g. libboost) fails.
is_basic_runtime_loader() {
  base=${1##*/}
  case "$base" in
    ld-linux*.so*|ld-musl*.so*|linux-vdso.so*|linux-gate.so*|libc.so.*|libm.so.*|libpthread.so.*|libdl.so.*|librt.so.*|libutil.so.*|libresolv.so.*|libnsl.so.*|libgcc_s.so.*|libstdc++.so.*) return 0 ;;
  esac
  return 1
}

# Resolve one ldd library path to Debian package names. On usrmerge systems ldd
# reports /lib/x86_64-linux-gnu/libX.so while dpkg-query -S only indexes the
# real /usr/lib/x86_64-linux-gnu/libX.so path; try the original path, the
# readlink -f real path and the /usr merged fallback for /lib and /lib64.
resolve_library_packages() {
  lib=$1
  dpkg_query_bin=${JAVSP_DPKG_QUERY_BIN:-dpkg-query}
  readlink_bin=${JAVSP_READLINK_BIN:-readlink}
  real=$("$readlink_bin" -f "$lib" 2>/dev/null || true)
  merged=
  case "$lib" in
    /lib/*|/lib64/*) merged="/usr$lib" ;;
  esac
  seen=" "
  for candidate in "$lib" "$real" "$merged"; do
    [ -n "$candidate" ] || continue
    case "$seen" in *" $candidate "*) continue ;; esac
    seen="$seen$candidate "
    query_output=$("$dpkg_query_bin" -S "$candidate" 2>/dev/null || true)
    names=$(printf '%s\n' "$query_output" | parse_dpkg_query_packages)
    if [ -n "$names" ]; then
      printf '%s\n' "$names"
      return 0
    fi
  done
  return 1
}

# Build the runtime apt package manifest from an ldd output file. Fails closed
# when a non-basic library has no package mapping or the final manifest is
# empty (a silent empty list previously left mkvmerge without libboost).
build_runtime_package_manifest() {
  manifest=$1
  ldd_file=$2
  [ -f "$ldd_file" ] || fail "ldd output file not found: $ldd_file"
  : > "$manifest"
  libs=$(awk '/=> \// {print $3} /^\t\/.*\.so/ {print $1}' "$ldd_file")
  while IFS= read -r lib; do
    [ -n "$lib" ] || continue
    case "$lib" in /*) ;; *) continue ;; esac
    if names=$(resolve_library_packages "$lib"); then
      printf '%s\n' "$names" | while IFS= read -r pkg; do
        [ -n "$pkg" ] || continue
        if is_basic_runtime_package "$pkg"; then continue; fi
        printf '%s\n' "$pkg" >> "$manifest"
      done
    else
      if is_basic_runtime_loader "$lib"; then
        log "skipping basic loader without dpkg mapping: $lib"
        continue
      fi
      fail "unmapped runtime library (no dpkg package, non-basic): $lib (tried original path, readlink -f and /usr merged path)"
    fi
  done <<MKV_EOF
$libs
MKV_EOF
  sort -u -o "$manifest" "$manifest"
  if [ ! -s "$manifest" ]; then
    fail "runtime package manifest is empty: no installable runtime packages were resolved (refusing to build with missing mkvmerge libraries)"
  fi
  if grep -Ev '^[a-z0-9][a-z0-9+.-]+$' "$manifest" | grep -q .; then
    cat "$manifest" >&2
    fail "invalid package name in mkvmerge runtime manifest"
  fi
}

if [ -n "$parse_packages" ]; then
  [ -f "$parse_packages" ] || fail "package input file not found: $parse_packages"
  parse_dpkg_query_packages < "$parse_packages" | awk 'NF' | sort -u
  exit 0
fi

if [ -n "$resolve_ldd" ]; then
  [ -n "$resolve_out" ] || fail "--resolve-runtime-packages requires <ldd-file> <manifest-out>"
  build_runtime_package_manifest "$resolve_out" "$resolve_ldd"
  cat "$resolve_out"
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
  # Resolve each ldd library (raw/readlink -f//usr usrmerge fallback) to a
  # Debian package; fail on unmapped non-basic libraries or an empty manifest.
  build_runtime_package_manifest "$dest/mkvmerge-runtime-packages.txt" "$dest/mkvmerge.ldd"
  log "runtime packages: $(tr '\n' ' ' < "$dest/mkvmerge-runtime-packages.txt")"
fi

[ -x "$dest/mkvmerge" ] || fail "missing $dest/mkvmerge after build"
version_output=$("$dest/mkvmerge" --version)
printf '%s\n' "$version_output" | head -n1 | grep -F "v${MKVTOOLNIX_VERSION}" >/dev/null || {
  printf '%s\n' "$version_output" >&2
  fail "built mkvmerge version does not match v${MKVTOOLNIX_VERSION}"
}
log "installed $dest/mkvmerge: $(printf '%s\n' "$version_output" | head -n1)"
