#!/bin/sh
# RPM %postun. Equivalent to the systemd postun macro: reload the manager;
# product data is never removed here.
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload || true
fi
exit 0
