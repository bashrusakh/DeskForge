# Custom Client visual evidence

Before/after screenshots for the Custom Client settings rework
(`fix/custom-client-settings-layout`, head `29713a09`, base `cb78010b`).

## Capture setup

- `admin-ui/dist` was built from both revisions and served statically on
  loopback: head under `/admin/`, base under `/base/admin/`, mirroring the
  serving logic in `tests/admin_ui_browser.sh`.
- Headless Chromium through Playwright. 1280x800 unless the file name says
  otherwise; English and light theme unless the file name says otherwise.
- The admin API is mocked by `tests/admin_ui_fixtures`; no live Go backend is
  involved. Head captures come from the committed `verify_custom_client` flow
  in `tests/admin_ui_browser.py`. Base captures and the per-tab pairs come from
  a one-off local driver reusing the same harness helpers; it is not committed.
- `after-branding-journey-*` is the state after visiting all five tabs;
  `after-connection-server-error-*` shows the server-owned field error.
- Head additionally covers 899x800, 1920x1080, 3440x1440 and ru/zh_CN/dark.
  Base was captured at 1280x800 (all five tabs) and at 1920x1080/3440x1440
  (Client tab, English, light).

Naming: `before-`/`after-` + view + width x height + theme + locale.
