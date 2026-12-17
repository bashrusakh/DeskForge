#!/bin/sh
# Validate deployment configuration and complete schema initialization once
# before either native service starts.
# Failures must exit nonzero so s6 halts the container and Docker's restart
# policy can retry it.
set -eu
cd /app
exec /command/s6-envdir /run/s6/container_environment ./apimain prepare-native
