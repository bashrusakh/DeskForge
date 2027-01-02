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
The organization visual report resolves the base commit from the git worktree
containing that bundle; set `DESKFORGE_VISUAL_BASE_SHA` to the base commit SHA
to override it or supply it for a copied bundle outside a worktree, otherwise
the report records `unknown`.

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

## Organization portal and management

When `organizations_enabled` is true, the UI projects two flag-gated areas;
both are absent with the flag off, including for a wildcard global admin:

- **Organization portal** at `/org/*`: `OrgHome`, `OrgUsers` (`/org/users`),
  hidden `OrgUserAdd`/`OrgUserEdit` routes (`/org/users/add`,
  `/org/users/edit/:id`), `OrgLicense`, `OrgAudit`, `OrgDevices` and
  `OrgDeviceGroups`, under the Organization menu. Menu entries and routes come
  from `route_names`; landing derives from the permitted org routes (`OrgHome`
  first, otherwise the first permitted org route, otherwise the personal
  surface). `org_member` makes no org-context API call and stays on the personal
  surface; `utils/orgRoles.ts` holds the `org_admin`/`org_operator`/
  `org_auditor`/`org_member` catalog (unknown roles show their raw value).
- **Global organization management** at `/admin/organizations`
  (`AdminOrganizations`/`OrganizationList`, menu **Organizations**):
  global-admin-only list with pagination, create/edit (`name` 1–128 trimmed,
  `seat_limit` ≥ 0), disable/re-enable confirmations (including the
  lowest-id/default-organization provisioning warning), and delete for disabled
  rows with typed-name confirmation and inline server-precondition mapping.
  Non-global principals and flag-off return `/404` with no API calls. The
  header organization switcher keeps its all-organizations loader; the
  management list uses its own paginated loader and refreshes both the list and
  switcher caches after mutations.

Login/current responses populate `org_permissions` and `org_assignable_roles`
(see [API contract](../api/README.md#role-and-permission-contract)). The user
and org stores persist them with identity/role reset. `store/org.ts` exposes
`can(permission) = isGlobalAdmin || org_permissions.includes(permission)` and
`isOrgPrincipal` (flag-on self-service account with valid role/id and non-empty
permissions, equivalently an org route in `route_names`). Org views use `can()`
to hide or disable creation, edit, status, delete, password-reset, device,
device-group and role controls while keeping read-only lists and detail views;
role select options come from `org_assignable_roles` (read-only fallback when
absent). The server remains the authority for every operation. Only a global
administrator sends `org_id`; organization principals never send it.

Additional stage-6 UI surfaces:

- `AdminMfaWarning` and `MfaSettings` use the server `required` status and the
  principal (`admin` via `app.require-admin-mfa`; flag-on `org_admin` via
  `app.require-org-admin-mfa`); non-subjects see no warning. Login handles the
  enrollment challenge/recovery flow and shows the localized inline
  `LoginOrganizationDisabled` alert only for the bounded server `101` message
  `organization is disabled`, clearing it when the user edits the form.
- `ProductSettingsEditor` shows the `app.require-org-admin-mfa` Security row and
  the registration org-closed help only while organizations are enabled;
  flag-off settings are unchanged.
- A shared `OrgLicenseExpiredBanner` renders once in the layout above org views
  except `OrgHome`/`OrgLicense`, which keep their own license presentation;
  links preserve the global admin's `org_id`. Cached license state never
  pre-disables controls; 402 responses remain authoritative.
- The disabled-organization gate distinguishes a known-disabled org from an
  unknown one; a global administrator gets the management link to
  `/admin/organizations`, while an org principal keeps the forbidden/disabled
  gate.

### Organization UI tests and evidence

```bash
(cd admin-ui && bun test --isolate --parallel --timeout 120000 tests/*.test.mjs)
# Browser + visual (mock API; no running Go API/Docker needed)
(cd admin-ui && bun run build)
(cd api/swagger-ui && bun install --frozen-lockfile --ignore-scripts && bun run build)
TZ=UTC bash tests/admin_ui_browser.sh
# Base/head comparison using the stage-6 base 5360b955 dist:
TZ=UTC DESKFORGE_VISUAL_BASE_DIST=/path/to/5360b955/admin-ui/dist \
  DESKFORGE_VISUAL_BASE_SHA=5360b95562c4edc4d3a1c4bd73e1e019305ed575 \
  DESKFORGE_VISUAL_OUTPUT=/tmp/opencode/stage6-visual bash tests/admin_ui_browser.sh
```

`TZ=UTC` is required for reproducible visual date assertions (the host timezone
affects pre-existing access visual checks). The browser suite runs mocked-API
Playwright scenarios (Admin UI, organization browser, Swagger, and server/list/
access/table/organization visual matrices) in Chromium. The full stage 6
organization matrix, selected screenshots, counts and limitations are recorded
in [Stage 6 organization portal evidence](../docs/evidence/org-portal-stage6/README.md).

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
