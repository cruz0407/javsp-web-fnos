#!/bin/sh
set -eu

# Go runtime production entrypoint (items 189 B7 → P20; published as
# ghcr.io/cruz0407/javsp-web-fnos:latest from main since item 189 P20). Same
# process ownership as docker-entrypoint.sh: one desktop supervisor owns
# Xvfb/x11vnc, one browser session bridge keeps manual verification in Python
# (UC/selenium), and the Go binary is the web/orchestration process. The Python
# bridge exposes the frozen /internal/browser/* loopback contract that Go
# proxies to. The data directory contract (JAVSP_WEB_DATA_DIR=/app/data and
# the frozen data/ file names) is identical to the Python image.

# Include administrator-mounted proxy / enterprise CAs in the trusted bundle.
if [ "$(id -u)" = "0" ]; then
    update-ca-certificates
fi

# JAVSP_APP_DIR defaults to the image layout (/app); the override exists so
# the entrypoint contract can be exercised outside the container.
app_dir="${JAVSP_APP_DIR:-/app}"
cd "$app_dir"

export DISPLAY="${DISPLAY:-:99}"
export JAVSP_GOOGLE_BROWSER_VNC=1
export JAVSP_WEB_DOCKER=1
export JAVSP_WEB_HOST="${JAVSP_WEB_HOST:-0.0.0.0}"
export JAVSP_WEB_PORT="${JAVSP_WEB_PORT:-8090}"
export JAVSP_WEB_DATA_DIR="${JAVSP_WEB_DATA_DIR:-/app/data}"
export JAVSP_VENDOR_DIR="${JAVSP_VENDOR_DIR:-/app/vendor/JavSP}"
export JAVSP_PYTHON="${JAVSP_PYTHON:-/usr/local/bin/python3}"
export JAVSP_BROWSER_BRIDGE_PORT="${JAVSP_BROWSER_BRIDGE_PORT:-8095}"
# The desktop control socket is a three-party contract: the supervisor binds
# it, Go's EnsureDesktop dials it, and the readiness gate below probes it.
# Pin the same default for all three (operator overrides still win).
export JAVSP_XDESKTOP_CONTROL="${JAVSP_XDESKTOP_CONTROL:-/tmp/javsp-xdesktop.sock}"
# Keep /app on PYTHONPATH even when the operator supplies their own value: Go
# runs Python subprocesses (scraper, health_probe, bridge) from vendor/JavSP.
export PYTHONPATH="$app_dir${PYTHONPATH:+:$PYTHONPATH}"

# Sidecar lifecycle (item 212). The Python browser bridge imports Selenium and
# costs ~53 MiB RSS even when nobody runs manual verification, while the
# container HEALTHCHECK (30s), the admin UI poller (15s idle) and the noVNC
# authorization tick only ever read /health or /internal/browser/sessions.
# The loopback gateway answers those reads itself and starts the real bridge on
# the first /internal/browser/fetch, then stops it again once it has no session
# and has been idle past JAVSP_BRIDGE_IDLE_SECONDS (default 300).
# JAVSP_BRIDGE_LAZY=0 restores the original eager bridge + desktop layout
# byte-for-byte (rollback switch). JAVSP_DESKTOP_LAZY=1 additionally moves the
# desktop supervisor behind the same gateway; it stays opt-in until PSS is
# measured on the target host.
export JAVSP_BRIDGE_LAZY="${JAVSP_BRIDGE_LAZY:-1}"
export JAVSP_DESKTOP_LAZY="${JAVSP_DESKTOP_LAZY:-0}"
export JAVSP_BROWSER_BRIDGE_SCRIPT="${JAVSP_BROWSER_BRIDGE_SCRIPT:-$app_dir/scripts/go_browser_bridge.py}"

# One process owns the desktop: Xvfb stays up for headed Chromium, x11vnc is
# started when a viewer asks for it (same contract as the Python image). The
# supervisor is respawned if it dies (crash / OOM kill): a stale control
# socket with no live owner would otherwise leave noVNC without a backend for
# the rest of the container's life. Single ownership is unchanged — the
# supervisor itself holds the desktop flock, and when another owner already
# answers on the control socket this loop stands down instead of competing.
# With JAVSP_DESKTOP_LAZY=1 the gateway owns this supervision instead.
start_desktop_supervisor() {
    (
        trap 'exit 0' TERM INT
        delay=1
        while :; do
            started=$(date +%s)
            # A non-zero exit is exactly the case this loop exists for (crash /
            # OOM kill); it must not trip set -e and abort the respawn loop.
            python3 -m javsp_web.browser_manager --desktop-supervisor || true
            if python3 - "$JAVSP_XDESKTOP_CONTROL" <<'PY'
import socket, sys
try:
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
        connection.settimeout(2)
        connection.connect(sys.argv[1])
        connection.sendall(b'status\n')
        raise SystemExit(0 if connection.recv(64) else 1)
except OSError:
    raise SystemExit(1)
PY
            then
                exit 0  # Another owner already supervises this desktop.
            fi
            now=$(date +%s)
            if [ "$((now - started))" -ge 30 ]; then delay=1; fi
            sleep "$delay"
            delay=$((delay * 2))
            if [ "$delay" -gt 30 ]; then delay=30; fi
        done
    ) &
}

# Supervised loopback gateway: it answers the bridge contract on
# JAVSP_BROWSER_BRIDGE_PORT (and, with JAVSP_DESKTOP_LAZY=1, the desktop
# control socket). A crash is respawned with the same 1s..30s backoff; the
# gateway's own lock decides whether another owner already supervises the
# sidecars, and exit code 75 means an external bridge owns the port.
start_sidecar_gateway() {
    (
        trap 'exit 0' TERM INT
        delay=1
        while :; do
            started=$(date +%s)
            rc=0
            python3 "$app_dir/scripts/go_sidecar_gateway.py" || rc=$?
            if [ "$rc" -eq 75 ]; then
                exit 0
            fi
            if python3 "$app_dir/scripts/go_sidecar_gateway.py" --owner-check; then
                exit 0  # Another gateway already owns the sidecars.
            fi
            now=$(date +%s)
            if [ "$((now - started))" -ge 30 ]; then delay=1; fi
            sleep "$delay"
            delay=$((delay * 2))
            if [ "$delay" -gt 30 ]; then delay=30; fi
        done
    ) &
}

if [ "$JAVSP_BRIDGE_LAZY" = "1" ]; then
    if [ "$JAVSP_DESKTOP_LAZY" != "1" ]; then
        start_desktop_supervisor
    fi
    start_sidecar_gateway
else
    start_desktop_supervisor
    # Python browser-session bridge: Go's HTTPBrowserBackend calls
    # /internal/browser/{fetch,result,sessions,scopes/close} here.
    python3 "$JAVSP_BROWSER_BRIDGE_SCRIPT" &
fi

display_number="${DISPLAY#:}"
display_number="${display_number%%.*}"
display_path="${JAVSP_X11_SOCKET_DIR:-/tmp/.X11-unix}/X${display_number}"
if [ "$JAVSP_BRIDGE_LAZY" != "1" ] || [ "$JAVSP_DESKTOP_LAZY" != "1" ]; then
    attempt=0
    while [ ! -e "$display_path" ]; do
        attempt=$((attempt + 1))
        if [ "$attempt" -ge 100 ]; then
            echo "warning: X display ${DISPLAY} did not become ready" >&2
            break
        fi
        sleep 0.1
    done
fi

# Wait for the desktop owner's control socket before serving: Go's
# EnsureDesktop asks it to start x11vnc when a viewer connects. A missing
# owner only degrades the remote desktop (warning), never the web service.
if ! python3 - "$JAVSP_XDESKTOP_CONTROL" <<'PY'
import socket, sys, time
for _ in range(100):
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as connection:
            connection.settimeout(1)
            connection.connect(sys.argv[1])
            connection.sendall(b'status\n')
            if connection.recv(64):
                raise SystemExit(0)
    except OSError:
        pass
    time.sleep(0.1)
raise SystemExit(1)
PY
then
    echo "warning: desktop supervisor ${JAVSP_XDESKTOP_CONTROL} did not become ready; remote desktop is unavailable" >&2
fi

if ! python3 - "$JAVSP_BROWSER_BRIDGE_PORT" <<'PY'
import json, sys, time, urllib.request
port = sys.argv[1]
for _ in range(100):
    try:
        with urllib.request.urlopen(f'http://127.0.0.1:{port}/health', timeout=1) as response:
            if json.loads(response.read() or b'{}').get('status') == 'ok':
                raise SystemExit(0)
    except Exception:
        pass
    time.sleep(0.1)
raise SystemExit(1)
PY
then
    echo "warning: browser bridge 127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT} did not become ready; manual verification is unavailable" >&2
fi

# Go proxies manual-browser calls to the Python bridge through this base URL
# (sidecar.HTTPBrowserBackend appends /internal/browser/...).
export JAVSP_MANUAL_BROWSER_URL="http://127.0.0.1:${JAVSP_BROWSER_BRIDGE_PORT}"

exec "$app_dir/javsp-go" \
    --data-dir "$JAVSP_WEB_DATA_DIR" \
    --web-dir "$app_dir/javsp_web/web" \
    --vendor-dir "$JAVSP_VENDOR_DIR" \
    --novnc-dir /usr/share/novnc \
    --python "$JAVSP_PYTHON" \
    --deployment docker