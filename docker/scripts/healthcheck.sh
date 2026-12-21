#!/bin/sh
# DeskForge container healthcheck.
#
# Verifies each supervised service's TCP listener. This checks local listener
# readiness, not public reachability or the availability of an ACME certificate.
#
# Why port-probe, not s6-svstat -o up,ready: our services (hbbs, hbbr,
# apimain) do not use s6-notifywhenup. s6-notifywhenup is not shipped in
# the standard s6-overlay v3 image (verified — only s6-notify-fd-from-socket
# and s6-notifyoncheck are present), so without adding it as a build step
# and propagating a notification-fd through every run script, every service
# would report ready=false and the healthcheck would always fail.
# Port-probe is the equivalent semantic check that requires no daemon-side
# changes and works the same way for all backends.
#
# We use nc (BusyBox netcat, -z flag) for the probe. /dev/tcp/host/port is
# a bash-only feature and does not work in BusyBox ash, which is /bin/sh
# in this image.
#
# Caveat: hbbs also listens on UDP on the configured HBBS port (NAT type
# test). The TCP probe on that port is sufficient because hbbs binds TCP and
# UDP on the same socket via SO_REUSEADDR; if TCP binds, UDP is bound too.

set -eu

HBBS_PORT="${HBBS_PORT:-21116}"
HBBR_PORT="${HBBR_PORT:-21117}"

probe_port() {
    host="$1"; port="$2"; name="$3"
    # BusyBox nc -z: scan for listening daemons without sending data.
    # Returns 0 if the connect succeeds, non-zero otherwise.
    if ! nc -z "$host" "$port" 2>/dev/null; then
        echo "healthcheck: $name not listening on $host:$port" >&2
        exit 1
    fi
}

if [ -n "${DESKFORGE_DOMAIN:-}" ]; then
    probe_port 127.0.0.1 80 acme-http
    # A bare TCP connection to HTTPS causes a TLS handshake EOF. Checking
    # the listener also avoids initiating ACME issuance from the healthcheck.
    if ! netstat -lnt | awk '
        $1 ~ /^tcp/ && $6 == "LISTEN" && ($4 == "0.0.0.0:443" || $4 == "127.0.0.1:443" || $4 == ":::443" || $4 == "::ffff:127.0.0.1:443") { found = 1 }
        END { exit !found }'; then
        echo "healthcheck: api-https not listening on 127.0.0.1:443" >&2
        exit 1
    fi
else
    probe_port 127.0.0.1 21114 api
fi
probe_port 127.0.0.1 "${HBBS_PORT}" hbbs
probe_port 127.0.0.1 "${HBBR_PORT}" hbbr

exit 0
