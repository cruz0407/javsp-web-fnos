#!/bin/sh
set -eu

# Include administrator-mounted proxy / enterprise CAs in the trusted bundle.
if [ "$(id -u)" = "0" ]; then
    update-ca-certificates
fi

export DISPLAY="${DISPLAY:-:99}"
export JAVSP_GOOGLE_BROWSER_VNC=1

# One process owns the desktop: Xvfb stays up for headed Chromium, x11vnc is
# started when a viewer asks for it. Restarting the app never leaks a stale
# X lock into the next Xvfb start.
python -m javsp_web.browser_manager --desktop-supervisor &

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

exec python -m javsp_web.app_supervisor