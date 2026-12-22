#!/bin/sh
# RPM %post. nfpm writes the scriptlet directly into the RPM header, so the
# systemd RPM macros are not expanded; this performs the same actions
# (daemon-reload, restart on upgrade) explicitly.
/usr/libexec/deskforge/setup || exit $?

# Apply the packaged directory modes/ownership now, not only at next boot.
if command -v systemd-tmpfiles >/dev/null 2>&1; then
    systemd-tmpfiles --create /usr/lib/tmpfiles.d/deskforge.conf || true
fi

if [ -d /run/systemd/system ]; then
    systemctl daemon-reload || true
    # $1 is the number of packages remaining after the transaction:
    # 1 = install, 2+ = upgrade.
    if [ "${1:-0}" -ge 2 ] 2>/dev/null; then
        systemctl try-restart deskforge.target || true
    fi
fi
exit 0
