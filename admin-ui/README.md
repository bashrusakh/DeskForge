# DeskForge Admin UI

Vue 3 admin panel for [DeskForge](../README.md) — a unified, self-hosted, RustDesk-compatible server.

UI changes must comply with [UI Rules](../rules/UI_RULES.md) and [UI Component Rules](../rules/UI_COMPONENT_RULES.md).

## Tech stack

Vue 3.5 · Vite 6 · Element Plus 2.8 · Pinia · Vue Router · Axios · Sass

## Development

```bash
bun install --frozen-lockfile
npm run dev     # local dev server (Node.js)
npm run build   # production build → dist/, served by the Go API at /admin/
```

Bun installs dependencies using the repository-pinned version in `.bun-version`.
`npm run` is retained to execute the scripts with the pinned Node.js runtime.

The dev server proxies API calls and both Swagger URL prefixes to the Go backend;
see `vite.config.js` for the proxy target.

The API documentation menu links to the API's own Swagger pages rather than
embedding another UI. See [Deployment](../docs/DEPLOYMENT.md#interactive-api-documentation)
for the feature flag and access conditions.

To run the Chromium smoke tests from the repository root, build both the admin
UI and the shared Swagger distribution:

```bash
(cd admin-ui && bun install --frozen-lockfile)
(cd admin-ui && npm run build)
(cd api/swagger-ui && bun install --frozen-lockfile --ignore-scripts)
(cd api/swagger-ui && npm run build)
bash tests/admin_ui_browser.sh
```

The script serves local build artifacts and uses mocked API responses; no running
Go API or Docker container is needed. It checks admin navigation, menu visibility
and both Swagger specifications, including authenticated request construction.
The list regression matrix checks selection geometry and action availability
on rendered lists across the supported viewport, locale and theme combinations.
For comparable base/head screenshots and geometry reports, set
`DESKFORGE_VISUAL_BASE_DIST` to a built base revision's admin-ui/dist and
`DESKFORGE_VISUAL_OUTPUT` to an output directory before running the same script.

## Layout

- `src/views/` — page modules
- `src/components/ui/` — shared design-system primitives (`DataTable`, `AppDialog`, `AppTabs`, `FilterBar`, `PageHeader`, `PageSection`, `DangerZone`, …)
- `src/store/` — Pinia stores
- `src/api/` — REST client wrappers
- `src/utils/i18n/` — locale JSON (English, Russian, Chinese)

Selectable lists use the shared `ActionsToolbar` above `DataTable`. Keep
bulk actions visible in the same position, disabled with no selection or while
unavailable. The toolbar owns the selection count and its accessible live
announcement; action labels remain constant. Do not mount/unmount the toolbar
or insert selection-dependent content that shifts the table. Preserve each
consumer's authorization, confirmation and selection scope.

`AppTabs` wraps Element Plus tabs and applies the required localized `label` to the internal `role="tablist"`.


The authenticated shell (`src/layout/index.vue`, `.app-main`) owns the available
workspace and page gutters. Operational and configuration pages use that
workspace; constrain readable form rows, controls and diagnostic groups within
their sections rather than centering or capping the entire page.

## Theming

Light / Dark / Auto modes via CSS variables in `src/styles/style.scss`. Dark mode is toggled with `html[data-theme="dark"]`; never hardcode colors — use the tokens.
