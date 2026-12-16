#!/bin/sh
# Complete schema initialization once before either native service starts.
set -eu
cd /app
exec /command/s6-envdir /run/s6/container_environment ./apimain prepare-native
