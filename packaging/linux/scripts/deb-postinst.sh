#!/bin/sh
# Debian postinst (nfpm writes it verbatim as DEBIAN/postinst).
set -e

/usr/libexec/deskforge/setup

# Apply the packaged directory modes/ownership now, not only at next boot.
if command -v systemd-tmpfiles >/dev/null 2>&1; then
    systemd-tmpfiles --create /usr/lib/tmpfiles.d/deskforge.conf || true
fi

if [ -d /run/systemd/system ]; then
    systemctl daemon-reload || true
    # On upgrade ($2 = old version) restart only what the admin already runs.
    if [ -n "${2:-}" ]; then
        systemctl try-restart deskforge.target || true
    fi
fi
exit 0
