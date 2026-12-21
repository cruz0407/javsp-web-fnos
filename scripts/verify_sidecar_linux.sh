#!/bin/sh
# Isolated Linux verification for item 212 (Go-managed on-demand bridge).
#
# Safe by construction: no registry login, no image push, no git mutation, no
# NAS access. The optional image smoke builds a local tag only and removes its
# containers on exit.
#
# Usage (Linux runner / NAS shell):
#   sh scripts/verify_sidecar_linux.sh
#   SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh
#   FULL_GO_TESTS=1 sh scripts/verify_sidecar_linux.sh   # full go test ./...
#   ALLOW_NON_LINUX=1 sh scripts/verify_sidecar_linux.sh  # dry run on dev host
set -eu

repo_dir=$(cd "$(dirname "$0")/.." && pwd)
cd "$repo_dir"
work_dir=$(mktemp -d)
containers=""
go_binary=""

cleanup() {
    for name in $containers; do
        docker rm -f "$name" >/dev/null 2>&1 || true
    done
    rm -rf "$work_dir"
}
trap cleanup EXIT INT TERM

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

if [ "$(uname -s)" != "Linux" ] && [ "${ALLOW_NON_LINUX:-0}" != "1" ]; then
    fail "Linux required (AF_UNIX + /proc smaps_rollup Pss + docker); re-run on the Linux runner, or set ALLOW_NON_LINUX=1 for a partial dev-host check"
fi

echo "== 1. static contract: default resident mode + Go-managed opt-in =="
grep -qF 'export JAVSP_BRIDGE_LAZY="${JAVSP_BRIDGE_LAZY:-0}"' docker-entrypoint-go.sh \
    || fail "JAVSP_BRIDGE_LAZY must default to 0 (resident bridge rollback)"
grep -qF 'python3 "$JAVSP_BROWSER_BRIDGE_SCRIPT" &' docker-entrypoint-go.sh \
    || fail "resident bridge launch missing from entrypoint"
grep -qF 'managed on demand by javsp-go' docker-entrypoint-go.sh \
    || fail "Go-managed lazy branch missing from entrypoint"
if grep -qF 'go_sidecar_gateway.py' docker-entrypoint-go.sh; then
    fail "entrypoint must not launch a Python gateway"
fi
grep -qF 'COPY scripts ./scripts' Dockerfile.go || fail "Dockerfile.go must copy scripts/"
grep -qF 'COPY docker-entrypoint-go.sh ./' Dockerfile.go || fail "Dockerfile.go entrypoint copy missing"
grep -qF 'CMD ["/app/docker-entrypoint-go.sh"]' Dockerfile.go || fail "Dockerfile.go CMD missing"
grep -qF "JAVSP_BROWSER_BRIDGE_PORT','8095'" Dockerfile.go || fail "HEALTHCHECK bridge port path missing"
grep -qF "JAVSP_WEB_PORT','8090'" Dockerfile.go || fail "HEALTHCHECK Go port path missing"
test -f scripts/go_browser_bridge.py || fail "bridge script missing"
test -f scripts/bench_sidecar_lifecycle.py || fail "bench script missing"
test ! -e scripts/go_sidecar_gateway.py || fail "Python gateway must not ship in the active tree"
sh -n docker-entrypoint-go.sh || fail "entrypoint shell syntax"

echo "== 2. helper self-test (bridge script) =="
python3 scripts/go_browser_bridge.py --self-test

echo "== 3. Go toolchain: vet + sidecar/wire tests + build =="
go_bin="${GO:-}"
if [ -z "$go_bin" ] && command -v go >/dev/null 2>&1; then
    go_bin=$(command -v go)
fi
if [ -n "$go_bin" ]; then
    (cd go && CGO_ENABLED="${CGO_ENABLED:-0}" "$go_bin" vet ./... \
        && CGO_ENABLED="${CGO_ENABLED:-0}" "$go_bin" test -count=1 ./internal/sidecar/... ./internal/wire/...)
    if [ "${FULL_GO_TESTS:-0}" = "1" ]; then
        (cd go && CGO_ENABLED="${CGO_ENABLED:-0}" "$go_bin" test -count=1 ./...)
    fi
    go_binary="$work_dir/javsp-go"
    case "$go_bin" in
        *.exe) go_binary="$work_dir/javsp-go.exe" ;;
    esac
    (cd go && CGO_ENABLED="${CGO_ENABLED:-0}" "$go_bin" build -trimpath -buildvcs=false \
        -ldflags='-s -w' -o "$go_binary" .)
    test -x "$go_binary" || fail "javsp-go build failed"
else
    echo "SKIP: go toolchain not installed" >&2
fi

echo "== 4. Python entrypoint/lifecycle regressions =="
python3 -m unittest tests.test_go_desktop_entrypoint -v
if [ -n "$go_binary" ]; then
    JAVSP_GO_BINARY="$go_binary" python3 -m unittest tests.test_bridge_lazy_go_e2e -v
else
    echo "SKIP: tests.test_bridge_lazy_go_e2e needs a built javsp-go binary" >&2
fi
if python3 -c "import selenium" >/dev/null 2>&1; then
    python3 -m unittest tests.test_idle_desktop tests.test_manual_browser tests.test_browser_uc \
        tests.test_desktop_lease -v
else
    python3 -m unittest tests.test_idle_desktop tests.test_desktop_lease -v
fi

echo "== 5. three-stack comparison (idle tree memory + first truly usable; Linux PSS) =="
if [ -n "$go_binary" ]; then
    python3 scripts/bench_sidecar_lifecycle.py --json --go-binary "$go_binary" \
        | tee "$work_dir/sidecar-bench.json"
    if grep -q '"pss_kib": null' "$work_dir/sidecar-bench.json"; then
        echo "WARN: PSS missing from bench output (smaps_rollup unavailable?)" >&2
    else
        grep -q '"pss_kib"' "$work_dir/sidecar-bench.json" || fail "bench did not report PSS"
    fi
else
    echo "SKIP: bench needs a built javsp-go binary" >&2
fi

if [ "${SKIP_DOCKER:-0}" = "1" ]; then
    echo "SKIP: SKIP_DOCKER=1"
elif command -v docker >/dev/null 2>&1; then
    echo "== 6. isolated image smoke (local tag only; never pushed) =="
    image="javsp-sidecar-go-verify:local"
    docker build -f Dockerfile.go -t "$image" .
    docker run --rm --entrypoint sh "$image" -ec '
        test -f /app/scripts/go_browser_bridge.py
        test ! -e /app/scripts/go_sidecar_gateway.py
        test -x /app/docker-entrypoint-go.sh
        test -x /app/javsp-go
        python3 /app/scripts/go_browser_bridge.py --self-test
    '
    # Default (lazy off): resident bridge + Xvfb, as before.
    containers="javsp-sidecar-go-resident"
    docker run -d --name javsp-sidecar-go-resident -p 127.0.0.1:18090:8090 "$image" >/dev/null
    ready=0
    i=0
    while [ "$i" -lt 120 ]; do
        if curl -fsS http://127.0.0.1:18090/health >/dev/null 2>&1; then ready=1; break; fi
        i=$((i + 1))
        sleep 1
    done
    if [ "$ready" != "1" ]; then
        docker logs javsp-sidecar-go-resident || true
        fail "resident smoke container did not become ready"
    fi
    # Go binds immediately; the desktop supervisor and resident bridge start
    # asynchronously (item 240), so wait bounded before checking them.
    background=0
    i=0
    while [ "$i" -lt 60 ]; do
        if docker exec javsp-sidecar-go-resident python3 /app/scripts/go_browser_bridge.py --probe 127.0.0.1:8095 >/dev/null 2>&1 \
          && docker exec javsp-sidecar-go-resident sh -c 'test -e /tmp/.X11-unix/X99'; then
            background=1; break
        fi
        i=$((i + 1)); sleep 1
    done
    if [ "$background" != "1" ]; then
        docker logs javsp-sidecar-go-resident || true
        fail "resident smoke container desktop/bridge did not become ready"
    fi
    docker exec javsp-sidecar-go-resident python3 /app/scripts/go_browser_bridge.py --probe 127.0.0.1:8095
    docker exec javsp-sidecar-go-resident sh -c 'test -e /tmp/.X11-unix/X99'
    docker rm -f javsp-sidecar-go-resident >/dev/null 2>&1 || true
    containers=""
    # Opt-in Go-managed lazy mode: Go owns 127.0.0.1:8095; idle has no Python
    # gateway and no Python bridge; desktop supervision (Xvfb) stays resident.
    containers="javsp-sidecar-go-lazy"
    docker run -d --name javsp-sidecar-go-lazy -p 127.0.0.1:18091:8090 \
        -e JAVSP_BRIDGE_LAZY=1 "$image" >/dev/null
    ready=0
    i=0
    while [ "$i" -lt 120 ]; do
        if curl -fsS http://127.0.0.1:18091/health >/dev/null 2>&1; then ready=1; break; fi
        i=$((i + 1))
        sleep 1
    done
    if [ "$ready" != "1" ]; then
        docker logs javsp-sidecar-go-lazy || true
        fail "lazy smoke container did not become ready"
    fi
    # Lazy entrypoint keeps only background desktop supervision; wait for Xvfb.
    i=0
    while [ "$i" -lt 60 ]; do
        if docker exec javsp-sidecar-go-lazy sh -c 'test -e /tmp/.X11-unix/X99'; then break; fi
        i=$((i + 1)); sleep 1
    done
    docker exec javsp-sidecar-go-lazy python3 - <<'PY'
import json, os, pathlib, time, urllib.request
def get(port, path):
    with urllib.request.urlopen(f'http://127.0.0.1:{port}{path}', timeout=3) as resp:
        return json.loads(resp.read() or b'{}')
def post(port, path, payload):
    req = urllib.request.Request(
        f'http://127.0.0.1:{port}{path}', data=json.dumps(payload).encode(),
        headers={'Content-Type': 'application/json'})
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read() or b'{}')
def bridge_pids():
    found = []
    for entry in pathlib.Path('/proc').iterdir():
        if not entry.name.isdigit():
            continue
        try:
            raw = (entry / 'cmdline').read_bytes().replace(b'\0', b' ').decode('utf-8', 'replace')
        except OSError:
            continue
        if 'go_browser_bridge.py' in raw or 'go_sidecar_gateway.py' in raw:
            found.append((entry.name, raw.strip()))
    return found
health = get(8095, '/health')
assert health['status'] == 'ok' and health['service'] == 'javsp-browser-bridge', health
assert health['lazy'] is True, health
assert health['bridge_state'] == 'stopped' and health['bridge_running'] is False, health
assert health['sessions'] == 0, health
assert not bridge_pids(), f'idle lazy container has a resident Python bridge/gateway: {bridge_pids()}'
x_socket = pathlib.Path(os.environ.get('JAVSP_X11_SOCKET_DIR', '/tmp/.X11-unix')) / 'X99'
assert x_socket.exists(), 'desktop supervisor was not kept resident (no X99)'
# Cold fetch invalid scheme: Go manager spawns the real bridge on demand and
# the result poll reports the terminal bridge error without launching Chromium.
payload = post(8095, '/internal/browser/fetch',
               {'token': 'smoke', 'url': 'ftp://invalid/', 'timeout': 5})
job = payload.get('job_id', '')
assert isinstance(job, str) and job, payload
assert job.startswith('pending-'), payload
deadline = time.monotonic() + 25
state = None
while time.monotonic() < deadline:
    result = get(8095, f'/internal/browser/result/{job}?token=smoke')
    state = result.get('state')
    if state and state != 'pending':
        break
    time.sleep(0.2)
assert state in ('error', 'done'), (state, job)
assert bridge_pids(), 'bridge process was not spawned on demand'
print('lazy container contract OK: idle=no python bridge/gateway, Xvfb=X99, '
      'fetch spawned bridge, terminal_state=', state)
PY
    docker rm -f javsp-sidecar-go-lazy >/dev/null 2>&1 || true
    containers=""
    echo "image smoke OK (local tag only; nothing pushed)"
else
    echo "SKIP: docker unavailable; run on a Linux docker host or set SKIP_DOCKER=1" >&2
fi

echo "ALL LINUX SIDECAR VERIFICATIONS PASSED"
