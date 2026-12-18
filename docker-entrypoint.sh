#!/bin/sh
set -eu

# Include administrator-mounted proxy / enterprise CAs in the trusted bundle.
if [ "$(id -u)" = "0" ]; then
    update-ca-certificates
fi

export DISPLAY="${DISPLAY:-:99}"
export JAVSP_GOOGLE_BROWSER_VNC=1
# The desktop control socket is a three-party contract: the supervisor binds
# it, the VNC proxy dials it, and the readiness gate below probes it. Pin the
# same default for all three (operator overrides still win).
export JAVSP_XDESKTOP_CONTROL="${JAVSP_XDESKTOP_CONTROL:-/tmp/javsp-xdesktop.sock}"

# One process owns the desktop: Xvfb stays up for headed Chromium, x11vnc is
# started when a viewer asks for it. Restarting the app never leaks a stale
# X lock into the next Xvfb start. The supervisor is respawned if it dies
# (crash / OOM kill): a stale control socket with no live owner would otherwise
# leave the remote desktop without a backend for the rest of the container's
# life. Single ownership is unchanged — the supervisor itself holds the desktop
# flock, and when another owner already answers on the control socket this loop
# stands down instead of competing (same contract as docker-entrypoint-go.sh).
(
    trap 'exit 0' TERM INT
    delay=1
    while :; do
        started=$(date +%s)
        # A non-zero exit is exactly the case this loop exists for (crash /
        # OOM kill); it must not trip set -e and abort the respawn loop.
        python -m javsp_web.browser_manager --desktop-supervisor || true
        if python - "$JAVSP_XDESKTOP_CONTROL" <<'PY'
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

# Wait for the desktop owner's control socket before serving: the VNC proxy
# asks it to start x11vnc when a viewer connects. A missing owner only degrades
# the remote desktop (warning), never the web service.
if ! python - "$JAVSP_XDESKTOP_CONTROL" <<'PY'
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

exec python -m javsp_web.app_supervisor