#!/bin/sh
# Run only from an audited root-owned checkout; never enable or start a unit here.
set -eu
umask 077
[ "$(id -u)" = 0 ] && [ "$(uname -s)" = Linux ] && [ "$#" = 0 ] || exit 1
cd "$(dirname "$0")/../.."
app=/opt/javsp-update
cfg=/etc/javsp-update
state=/var/lib/javsp-update
units=/etc/systemd/system
for path in "$app" "$cfg" "$state" "$units/javsp-update.socket" "$units/javsp-update.service"; do
    if [ -e "$path" ] || [ -L "$path" ]; then echo 'Existing installation: stop and review manually.' >&2; exit 1; fi
done
/usr/bin/python3 -c 'import hashlib,sys; sys.exit(sys.version_info < (3,11) or not hasattr(hashlib,"scrypt"))'
install -d -m 0700 "$app" "$app/console" "$cfg" "$state"
install -m 0600 scripts/fnos-upgrade scripts/fnos_cutover.py scripts/fnos_doctor.py scripts/fnos_probe.py scripts/fnos_release.py scripts/update_host.py scripts/update_api.py "$app/"
install -m 0600 scripts/console/index.html scripts/console/app.js scripts/console/app.css "$app/console/"
install -m 0600 deploy/inapp-update/manager.example.json "$cfg/manager.json"
install -m 0644 deploy/inapp-update/javsp-update.service deploy/inapp-update/javsp-update.socket "$units/"
echo 'Installed disabled. Review site, keys, hook, proxy, ACL and recovery before activation.'
