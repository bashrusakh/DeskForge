#!/bin/sh
# Debian postinst (nfpm writes it verbatim as DEBIAN/postinst).
set -e

/usr/libexec/deskforge/setup

if [ -d /run/systemd/system ]; then
    systemctl daemon-reload || true
    # On upgrade ($2 = old version) restart only what the admin already runs.
    if [ -n "${2:-}" ]; then
        systemctl try-restart deskforge.target || true
    fi
fi
exit 0
