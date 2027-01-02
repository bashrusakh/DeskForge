#!/usr/bin/env bash
# Serve the freshly built admin-ui/dist under /admin/ on loopback and run the
# headless Chromium smoke tests against it and the packaged Swagger UI.
# No Docker image or live Go API. Build admin-ui and api/swagger-ui first (CI does).
set -euo pipefail

test -f admin-ui/dist/index.html || {
  echo "admin-ui/dist/index.html missing; run (cd admin-ui && bun install --frozen-lockfile --ignore-scripts && bun run build) first" >&2
  exit 1
}

test -f api/resources/swagger/index.html || {
  echo "Swagger UI assets missing; run (cd api/swagger-ui && bun install --frozen-lockfile --ignore-scripts && bun run build)" >&2
  exit 1
}

tmp=$(mktemp -d)
www="$tmp/www"
server_pid=""
cleanup() {
  if [[ -n "$server_pid" ]]; then
    kill "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT

mkdir -p "$www/admin" "$www/swagger" "$www/admin/swagger"
for entry in "$PWD"/admin-ui/dist/*; do
  ln -s "$entry" "$www/admin/"
done
if [[ -n "${DESKFORGE_VISUAL_BASE_DIST:-}" ]]; then
  base_dist=$(realpath "$DESKFORGE_VISUAL_BASE_DIST")
  test -f "$base_dist/index.html"
  mkdir -p "$www/base/admin"
  for entry in "$base_dist"/*; do
    ln -s "$entry" "$www/base/admin/"
  done
fi
for prefix in "$www/swagger" "$www/admin/swagger"; do
  for asset in "$PWD"/api/resources/swagger/*; do
    ln -s "$asset" "$prefix/"
  done
done
ln -s "$PWD/api/docs/api/api_openapi.json" "$www/swagger/doc.json"
ln -s "$PWD/api/docs/admin/admin_openapi.json" "$www/admin/swagger/doc.json"

port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$www" >/dev/null 2>&1 &
server_pid=$!

ready=0
for _ in $(seq 1 60); do
  if curl -fsS "http://127.0.0.1:$port/admin/" >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 0.5
done
test "$ready" = 1

# Reuse an already-importable Playwright (local dev); otherwise provision the
# same pinned package the WebClient browser action installs on the runner.
if python3 -c 'import playwright' >/dev/null 2>&1; then
  python=python3
else
  python3 -m venv "$tmp/venv"
  python="$tmp/venv/bin/python"
  timeout 120s "$python" -m pip install playwright==1.66.0
fi

"$python" tests/admin_ui_visual_base_test.py

# The ubuntu CI runner ships Google Chrome; prefer it when present and fall
# back to Playwright's bundled Chromium locally.
if command -v google-chrome >/dev/null 2>&1; then
  export DESKFORGE_TEST_BROWSER_CHANNEL="${DESKFORGE_TEST_BROWSER_CHANNEL:-chrome}"
fi

DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_browser.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_org_browser.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/swagger_ui_browser.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_server_visual.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_list_visual.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_access_visual.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_table_visual.py
DESKFORGE_TEST_URL="http://127.0.0.1:$port" "$python" tests/admin_ui_org_visual.py
