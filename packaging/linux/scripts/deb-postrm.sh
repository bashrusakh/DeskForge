#!/bin/sh
# Debian postrm.
set -e
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload || true
fi
if [ "${1:-}" = purge ]; then
    # Configuration only, and only when no product data is left. The env file
    # holds the JWT/encryption keys: removing it while /data or /app/data still
    # exist would make the next install generate new keys and orphan the data.
    data_remains=false
    for dir in /data /app/data /rdgen-data /app/resources/public/upload; do
        [ -d "$dir" ] || continue
        if [ -n "$(find "$dir" -type f ! -name .gitkeep ! -empty -print -quit 2>/dev/null)" ]; then
            data_remains=true
        fi
    done
    if [ "$data_remains" = true ]; then
        echo "deskforge: product data remains; keeping /etc/deskforge/deskforge.env" >&2
        echo "deskforge: delete the data directories first if you intend a full purge" >&2
    else
        rm -rf /etc/deskforge
    fi
fi
exit 0
