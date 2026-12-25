# DeskForge Admin UI

Vue 3 admin panel for [DeskForge](../README.md) — a unified, self-hosted, RustDesk-compatible server.

UI changes must comply with [UI Rules](../rules/UI_RULES.md) and [UI Component Rules](../rules/UI_COMPONENT_RULES.md).

## Tech stack

Vue 3.5 · TypeScript 5.9 · Vite 8 · Element Plus 2.8 · Pinia · Vue Router · Sass

## TypeScript

TypeScript is the standard for all admin-ui source: `.ts` scripts and
`<script setup lang="ts">` in every SFC. `strict` is enabled, there are no `.js`
or `.mjs` sources left under `src/`, and `allowJs` stays off. A test
(`tests/typescript-migration.test.mjs`) fails if a JavaScript module or an
untyped SFC is added back.

```bash
bun run typecheck     # vue-tsc --noEmit: TS scripts and SFC templates
bun run typecheck:js  # tsc --noEmit -p tsconfig.json: plain-TS program over src
```

Do not suppress errors with `@ts-ignore`, `@ts-expect-error` or `@ts-nocheck`,
and do not introduce explicit `any`. Model unknown API values as `unknown` and
narrow or cast them once at the boundary where the runtime contract is known.

## Development

```bash
bun install --frozen-lockfile --ignore-scripts
# @deskforge/api-client resolves to ../packages/api-client/src, so that
# package's dependencies must be installed in its own tree too.
(cd ../packages/api-client && bun install --frozen-lockfile --ignore-scripts)
bun run dev     # local dev server
bun run build   # production build → dist/, served by the Go API at /admin/
```

The dev server proxies API calls and both Swagger URL prefixes to the Go backend;
see `vite.config.js` for the proxy target.

The API documentation menu links to the API's own Swagger pages rather than
embedding another UI. See [Deployment](../docs/DEPLOYMENT.md#interactive-api-documentation)
for the feature flag and access conditions.

To run the Chromium smoke tests from the repository root, build both the admin
UI and the shared Swagger distribution:

```bash
(cd admin-ui && bun install --frozen-lockfile --ignore-scripts)
(cd packages/api-client && bun install --frozen-lockfile --ignore-scripts)
(cd admin-ui && bun run build)
(cd api/swagger-ui && bun install --frozen-lockfile --ignore-scripts)
(cd api/swagger-ui && bun run build)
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

## API client

Admin API calls go through the shared generated client in
[`packages/api-client`](../packages/api-client/README.md).

- `src/api/client.ts` is the one app-owned client for the Admin surface. It
  builds `@deskforge/api-client`'s `adminClient` with the API origin from
  `VITE_SERVER_API` (`/api`; generated paths already include the `/admin`
  mount), the `api-token` header from the user store or `localStorage`, the UI
  language and no-cache headers, and the timeout, envelope rejection, toast and
  401/403 policy through `adminRequest`.
- Endpoint functions are typed `adminApi` calls wrapped in `adminRequest`,
  grouped by resource. Call sites import them from `@/api/client`.
- `isAdminApiError` identifies a rejection the client already surfaced, so a
  call site can distinguish it from an unexpected JS error before logging.

## Layout

- `src/views/` — page modules
- `src/components/ui/` — shared design-system primitives (`DataTable`, `AppDialog`, `AppTabs`, `FilterBar`, `PageHeader`, `PageSection`, `DangerZone`, …)
- `src/store/` — Pinia stores
- `src/api/` — the generated Admin API client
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
