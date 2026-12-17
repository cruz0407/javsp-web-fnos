#!/bin/sh
set -eu

# Go runtime preview entrypoint (item 189 · B7). Same process ownership as
# docker-entrypoint.sh: one desktop supervisor owns Xvfb/x11vnc, one browser
# session bridge keeps manual verification in Python (UC/selenium), and the Go
# binary is the web/orchestration process. The Python bridge exposes the frozen
# /internal/browser/* loopback contract that Go proxies to.

# Include administrator-mounted proxy / enterprise CAs in the trusted bundle.
if [ "$(id -u)" = "0" ]; then
    update-ca-certificates
fi

cd /app

export DISPLAY="${DISPLAY:-:99}"
export JAVSP_GOOGLE_BROWSER_VNC=1
export JAVSP_WEB_DOCKER=1
export JAVSP_WEB_HOST="${JAVSP_WEB_HOST:-0.0.0.0}"
export JAVSP_WEB_PORT="${JAVSP_WEB_PORT:-8090}"
export JAVSP_WEB_DATA_DIR="${JAVSP_WEB_DATA_DIR:-/app/data}"
export JAVSP_VENDOR_DIR="${JAVSP_VENDOR_DIR:-/app/vendor/JavSP}"
export JAVSP_PYTHON="${JAVSP_PYTHON:-/usr/local/bin/python3}"
export JAVSP_BROWSER_BRIDGE_PORT="${JAVSP_BROWSER_BRIDGE_PORT:-8095}"
# Keep /app on PYTHONPATH even when the operator supplies their own value: Go
# runs Python subprocesses (scraper, health_probe, bridge) from vendor/JavSP.
export PYTHONPATH="/app${PYTHONPATH:+:$PYTHONPATH}"

# One process owns the desktop: Xvfb stays up for headed Chromium, x11vnc is
# started when a viewer asks for it (same contract as the Python image).
python3 -m javsp_web.browser_manager --desktop-supervisor &

# Python browser-session bridge: Go's HTTPBrowserBackend calls
# /internal/browser/{fetch,result,sessions,scopes/close} here.
python3 /app/scripts/go_browser_bridge.py &

display_number="${DISPLAY#:}"
display_number="${display_number%%.*}"
display_path="${JAVSP_X11_SOCKET_DIR:-/tmp/.X11-unix}/X${display_number}"
attempt=0
while [ ! -e "$display_path" ]; do
    attempt=$((attempt + 1))
    if [ "$attempt" -ge 100 ]; then
        echo "warning: X display ${DISPLAY} did not become ready" >&2
        break
    fi
    sleep 0.1
done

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

exec /app/javsp-go \
    --data-dir "$JAVSP_WEB_DATA_DIR" \
    --web-dir /app/javsp_web/web \
    --vendor-dir "$JAVSP_VENDOR_DIR" \
    --novnc-dir /usr/share/novnc \
    --python "$JAVSP_PYTHON" \
    --deployment docker