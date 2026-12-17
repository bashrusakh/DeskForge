#!/bin/bash
set -euo pipefail
export DISPLAY=:99 XDG_SESSION_TYPE=x11 GDK_BACKEND=x11 LIBGL_ALWAYS_SOFTWARE=1
export XDG_RUNTIME_DIR=/tmp/xdg-runtime
mkdir -p "$XDG_RUNTIME_DIR"
chmod 700 "$XDG_RUNTIME_DIR"
mkdir -p ~/.config/rustdesk
cat > ~/.config/rustdesk/RustDesk.toml <<EOF
id = '$TEST_ID'
enc_id = ''
password = '$TEST_PASSWORD'
salt = ''
EOF
cat > ~/.config/rustdesk/RustDesk2.toml <<EOF
rendezvous_server = '$TEST_HOST:21116'
[options]
custom-rendezvous-server = '$TEST_HOST:21116'
relay-server = '$TEST_HOST:21117'
key = '$TEST_KEY'
approve-mode = 'password'
verification-method = 'use-permanent-password'
allow-hide-cm = 'Y'
enable-keyboard = 'Y'
EOF
if [ "$TEST_ROLE" = controller ] && [ "$TEST_RENDERER" = software ]; then
  cat > ~/.config/rustdesk/RustDesk_local.toml <<EOF
[options]
use-texture-render = 'N'
EOF
fi
exec dbus-run-session -- bash -c '
set -eu
printf "export DBUS_SESSION_BUS_ADDRESS=%q DISPLAY=%q XDG_RUNTIME_DIR=%q XDG_SESSION_TYPE=x11 GDK_BACKEND=x11 LIBGL_ALWAYS_SOFTWARE=1\n" "$DBUS_SESSION_BUS_ADDRESS" "$DISPLAY" "$XDG_RUNTIME_DIR" > /tmp/session.env
# Keep the display alive across short-lived readiness probes.
Xvfb :99 -noreset -screen 0 1024x768x24 -ac +extension RANDR +extension GLX -nolisten tcp >/tmp/xvfb.log 2>&1 &
for i in $(seq 1 50); do
  if xdpyinfo >/dev/null 2>&1; then break; fi
  sleep .1
done
if ! xdpyinfo >/dev/null; then
  cat /tmp/xvfb.log >&2
  exit 1
fi
openbox >/tmp/openbox.log 2>&1 &
# Wait for the EWMH window manager before starting either desktop.
for i in $(seq 1 50); do
  if wmctrl -m >/dev/null 2>&1; then break; fi
  sleep .1
done
if ! wmctrl -m >/dev/null; then
  cat /tmp/xvfb.log /tmp/openbox.log >&2
  exit 1
fi
if [ "$TEST_ROLE" = target ]; then
  rustdesk --server >/tmp/rustdesk.log 2>&1 &
  exec python3 /e2e/desktop.py
else
  exec rustdesk
fi
'
