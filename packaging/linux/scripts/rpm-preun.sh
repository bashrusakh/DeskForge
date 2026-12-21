#!/bin/sh
# RPM %preun. Equivalent to the systemd preun macro: stop and disable only on
# final removal, leave running services alone during an upgrade.
if [ "${1:-0}" = 0 ] && [ -d /run/systemd/system ]; then
    systemctl stop deskforge.target || true
    systemctl disable deskforge.target || true
fi
exit 0
