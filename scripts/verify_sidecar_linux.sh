#!/bin/sh
# Isolated Linux verification for item 212 (opt-in lazy sidecar gateway).
#
# Safe by construction: no registry login, no image push, no git mutation,
# no NAS access. The optional image smoke builds a local tag only.
#
# Usage (Linux runner / NAS shell with docker):
#   sh scripts/verify_sidecar_linux.sh
#   SKIP_DOCKER=1 sh scripts/verify_sidecar_linux.sh   # skip image smoke
#   ALLOW_NON_LINUX=1 sh scripts/verify_sidecar_linux.sh  # syntax/dev hosts
set -eu

repo_dir=$(cd "$(dirname "$0")/.." && pwd)
cd "$repo_dir"
work_dir=$(mktemp -d)
containers=""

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
    fail "Linux required (AF_UNIX + /proc smaps_rollup Pss); re-run on the Linux runner, or set ALLOW_NON_LINUX=1 for a partial dev-host check"
fi

echo "== 1. helper self-tests =="
python3 scripts/go_sidecar_gateway.py --self-test
python3 scripts/go_browser_bridge.py --self-test

echo "== 2. entrypoint/Dockerfile contract (real paths, lazy default off) =="
grep -qF 'export JAVSP_BRIDGE_LAZY="${JAVSP_BRIDGE_LAZY:-0}"' docker-entrypoint-go.sh \
    || fail "lazy mode must default off"
grep -qF 'export JAVSP_DESKTOP_LAZY="${JAVSP_DESKTOP_LAZY:-0}"' docker-entrypoint-go.sh \
    || fail "desktop lazy must default off"
grep -qF 'python3 "$app_dir/scripts/go_sidecar_gateway.py"' docker-entrypoint-go.sh \
    || fail "entrypoint gateway path missing"
grep -qF 'JAVSP_BROWSER_BRIDGE_SCRIPT="${JAVSP_BROWSER_BRIDGE_SCRIPT:-$app_dir/scripts/go_browser_bridge.py}"' docker-entrypoint-go.sh \
    || fail "entrypoint bridge script path missing"
grep -qF 'COPY scripts ./scripts' Dockerfile.go || fail "Dockerfile.go must copy scripts/"
grep -qF 'COPY docker-entrypoint-go.sh ./' Dockerfile.go || fail "Dockerfile.go entrypoint copy missing"
grep -qF 'CMD ["/app/docker-entrypoint-go.sh"]' Dockerfile.go || fail "Dockerfile.go CMD missing"
grep -qF "JAVSP_BROWSER_BRIDGE_PORT','8095'" Dockerfile.go || fail "HEALTHCHECK bridge port path missing"
grep -qF "JAVSP_WEB_PORT','8090'" Dockerfile.go || fail "HEALTHCHECK Go port path missing"
test -f scripts/go_sidecar_gateway.py || fail "gateway script missing"
test -f scripts/go_browser_bridge.py || fail "bridge script missing"
sh -n docker-entrypoint-go.sh || fail "entrypoint shell syntax"

echo "== 3. sidecar / entrypoint / desktop regressions (real AF_UNIX on Linux) =="
python3 -m unittest \
    tests.test_sidecar_gateway \
    tests.test_sidecar_entrypoint_e2e \
    tests.test_go_desktop_entrypoint \
    tests.test_idle_desktop \
    tests.test_desktop_lease -v
if python3 -c "import selenium" >/dev/null 2>&1; then
    python3 -m unittest tests.test_manual_browser tests.test_browser_uc -v
else
    echo "SKIP: selenium not installed in this interpreter; manual/browser UC suites not run" >&2
fi

echo "== 4. Linux PSS comparison (resident bridge vs lazy gateway, no Chromium) =="
python3 scripts/bench_sidecar_lifecycle.py --json | tee "$work_dir/sidecar-pss.json"
if grep -q 'Pss:' /proc/self/smaps_rollup 2>/dev/null; then
    grep -q '"pss_kib"' "$work_dir/sidecar-pss.json" || fail "bench did not report PSS"
else
    echo "WARN: /proc/self/smaps_rollup Pss unavailable; only RSS was measured" >&2
fi
python3 scripts/bench_sidecar_lifecycle.py >/dev/null

echo "== 5. Go vet/tests (when go is installed) =="
if command -v go >/dev/null 2>&1; then
    (cd go && CGO_ENABLED="${CGO_ENABLED:-0}" go vet ./... \
        && CGO_ENABLED="${CGO_ENABLED:-0}" go test -count=1 ./...)
else
    echo "SKIP: go not installed; run 'cd go && go vet ./... && go test -count=1 ./...' on the runner" >&2
fi

if [ "${SKIP_DOCKER:-0}" = "1" ]; then
    echo "SKIP: SKIP_DOCKER=1"
elif command -v docker >/dev/null 2>&1; then
    echo "== 6. isolated image smoke (local tag only; never pushed) =="
    image="javsp-sidecar-verify:local"
    docker build -f Dockerfile.go -t "$image" .
    docker run --rm --entrypoint sh "$image" -ec '
        test -f /app/scripts/go_sidecar_gateway.py
        test -f /app/scripts/go_browser_bridge.py
        test -x /app/docker-entrypoint-go.sh
        test -x /app/javsp-go
        python3 /app/scripts/go_sidecar_gateway.py --self-test
        python3 /app/scripts/go_browser_bridge.py --self-test
    '
    # Default (lazy off): resident bridge + Xvfb, as the current production entry.
    containers="javsp-sidecar-resident"
    docker run -d --name javsp-sidecar-resident -p 127.0.0.1:18090:8090 "$image" >/dev/null
    ready=0
    i=0
    while [ "$i" -lt 120 ]; do
        if curl -fsS http://127.0.0.1:18090/health >/dev/null 2>&1; then ready=1; break; fi
        i=$((i + 1))
        sleep 1
    done
    if [ "$ready" != "1" ]; then
        docker logs javsp-sidecar-resident || true
        fail "resident smoke container did not become ready"
    fi
    docker exec javsp-sidecar-resident python3 /app/scripts/go_browser_bridge.py --probe 127.0.0.1:8095
    docker exec javsp-sidecar-resident sh -c 'test -e /tmp/.X11-unix/X99'
    docker rm -f javsp-sidecar-resident >/dev/null 2>&1 || true
    containers=""
    # Opt-in lazy bridge (JAVSP_BRIDGE_LAZY=1, desktop resident).
    containers="javsp-sidecar-lazy"
    docker run -d --name javsp-sidecar-lazy -p 127.0.0.1:18091:8090 \
        -e JAVSP_BRIDGE_LAZY=1 "$image" >/dev/null
    ready=0
    i=0
    while [ "$i" -lt 120 ]; do
        if curl -fsS http://127.0.0.1:18091/health >/dev/null 2>&1; then ready=1; break; fi
        i=$((i + 1))
        sleep 1
    done
    if [ "$ready" != "1" ]; then
        docker logs javsp-sidecar-lazy || true
        fail "lazy smoke container did not become ready"
    fi
    docker exec javsp-sidecar-lazy python3 /app/scripts/go_browser_bridge.py --probe 127.0.0.1:8095
    docker exec javsp-sidecar-lazy python3 - <<'PY'
import json, os, pathlib, urllib.request
health = json.loads(urllib.request.urlopen('http://127.0.0.1:8095/health', timeout=3).read())
assert health['status'] == 'ok' and health['service'] == 'javsp-browser-bridge', health
assert health['lazy'] is True, health
assert health['bridge_state'] == 'stopped' and health['bridge_running'] is False, health
alive = []
for entry in pathlib.Path('/proc').iterdir():
    if not entry.name.isdigit():
        continue
    try:
        raw = (entry / 'cmdline').read_bytes().replace(b'\0', b' ').decode('utf-8', 'replace')
    except OSError:
        continue
    if 'go_browser_bridge.py' in raw:
        alive.append((entry.name, raw.strip()))
assert not alive, f'lazy container has a resident bridge: {alive}'
# Xvfb/x11vnc owner stays resident by default (desktop lazy off).
x_socket = pathlib.Path(os.environ.get('JAVSP_X11_SOCKET_DIR', '/tmp/.X11-unix')) / 'X99'
assert x_socket.exists(), 'default desktop supervisor did not create X99'
print('lazy container contract OK')
PY
    docker rm -f javsp-sidecar-lazy >/dev/null 2>&1 || true
    containers=""
    echo "image smoke OK (local tag only; nothing pushed)"
else
    echo "SKIP: docker unavailable; run this script on a Linux docker host or set SKIP_DOCKER=1" >&2
fi

echo "ALL LINUX SIDECAR VERIFICATIONS PASSED"
