#!/usr/bin/env bash
# Focused browser acceptance for video presentation changes. The test uses
# the real Vue session UI and shipped media assets, without a remote peer.
set -euo pipefail

root=$(pwd)
output="${RUNNER_TEMP:-/tmp}/deskforge-video-acceptance"
tmp=$(mktemp -d)
base=""
cleanup() {
  if [[ -n "$base" ]]; then git worktree remove --force "$base" || true; fi
  rm -rf "$tmp"
}
trap cleanup EXIT

if [[ -n "${VIDEO_BASE_SHA:-}" ]]; then
  git fetch --no-tags --depth=1 origin "$VIDEO_BASE_SHA"
  if git diff --quiet "$VIDEO_BASE_SHA" HEAD -- \
    api/resources/web/js/src/frame-coalescer.ts \
    api/resources/web/js/src/frame-sink.ts api/resources/web/js/src/webcodecs.js \
    api/resources/web/js/src/connection.ts api/resources/web/js/src/webrtc-session.ts \
    api/resources/web/js/src/transport-stats.ts api/resources/web/yuv.js \
    web-client-ui/src/components/RemoteCanvas.vue web-client-ui/src/components/QualityMonitor.vue \
    web-client-ui/src/components/SessionScreen.vue web-client-ui/src/components/SessionToolbar.vue \
    web-client-ui/src/components/PermissionBadges.vue \
    web-client-ui/src/components/SettingsDrawer.vue web-client-ui/src/main.ts web-client-ui/src/theme.ts \
    web-client-ui/src/i18n web-client-ui/src/session/frame-bus.ts \
    web-client-ui/src/session/overlay.ts \
    web-client-ui/src/session/remote-session.ts web-client-ui/src/session/diagnostics.ts \
    web-client-ui/src/session/diagnostics-controller.ts web-client-ui/src/session/diagnostics-announcements.ts \
    tests/webclient_video_browser.py; then
    echo "No video presentation changes"
    exit 0
  fi
fi
mkdir -p "$output"
if python3 -c 'import playwright' >/dev/null 2>&1; then
  python=python3
else
  python3 -m venv "$tmp/venv"
  python="$tmp/venv/bin/python"
  timeout 120s "$python" -m pip install playwright==1.66.0
fi
if command -v google-chrome >/dev/null 2>&1; then
  export DESKFORGE_TEST_BROWSER_CHANNEL="${DESKFORGE_TEST_BROWSER_CHANNEL:-chrome}"
fi
"$python" tests/webclient_video_browser.py "$root" "$output/head" head
if [[ -n "${VIDEO_BASE_SHA:-}" ]]; then
  # A stacked PR's base SHA can predate this test (and the UI it exercises);
  # the HEAD test cannot pass against such a base tree, so only compare when
  # the base carries the same test contract.
  if ! git cat-file -e "$VIDEO_BASE_SHA:tests/webclient_video_browser.py" 2>/dev/null; then
    echo "Skipping base comparison: $VIDEO_BASE_SHA does not contain tests/webclient_video_browser.py"
  else
    base="$tmp/base"
    git worktree add --detach "$base" "$VIDEO_BASE_SHA"
    (
      cd "$base/web-client-ui"
      bun install --lockfile-only --ignore-scripts
      bun install --frozen-lockfile --ignore-scripts
    )
    (
      cd "$base/api/resources/web/js"
      # The base revision predates the Bun migration and carries both npm and Yarn
      # locks. The original CI used package-lock.json; import that exact baseline.
      rm -f yarn.lock
      bun install --lockfile-only --ignore-scripts
      bun install --frozen-lockfile --ignore-scripts
    )
    # Older base revisions predate the shared API client package, so install
    # its locked dependencies only when the package and lockfile are present.
    if [[ -f "$base/packages/api-client/package.json" && -f "$base/packages/api-client/bun.lock" ]]; then
      (
        cd "$base/packages/api-client"
        bun install --frozen-lockfile --ignore-scripts
      )
    fi
    "$python" tests/webclient_video_browser.py "$base" "$output/base" base
  fi
fi
