#!/bin/sh
# Debian prerm.
set -e
if [ -d /run/systemd/system ] && [ "${1:-}" = remove ]; then
    systemctl stop deskforge.target || true
    systemctl disable deskforge.target || true
fi
exit 0
