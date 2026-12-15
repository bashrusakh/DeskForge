# DeskForge Web Client UI

Vue 3 + Pinia + Element Plus (on-demand subset) admin-less web client, built by
Vite and served by the Go API under `/webclient/ui/`; `/webclient/` redirects
there. It replaced the legacy Flutter/Dart page; this document records the
current deployment layout and the optional full-root swap.

The RustDesk-compatible core stays in `../api/resources/web/js/src` and is
imported through the `@core` alias. Nothing in this package re-implements the
protocol: it owns reactive UI state, the session chrome and the browser
adapters around the core `Connection`.

## Development

From `web-client-ui/`:

```bash
npm ci
# @core resolves to ../api/resources/web/js/src, so that shared package's
# dependencies must be installed in its own tree too (CI and Docker do this).
(cd ../api/resources/web/js && npm ci)
npm run dev        # Vite on :8889, proxies /api, /ws and /webclient-* to :21114
npm run typecheck  # vue-tsc --noEmit (TS + SFC templates)
npm test           # node --test tests/*.test.mjs
npm run build      # writes ../api/resources/web/ui (gitignored)
npm run preview
```

`VITE_DEV_API_TARGET` overrides the dev proxy target (default
`http://127.0.0.1:21114`). The dev server needs a running API for login and
remote sessions, but the connect screen renders without one.

## Architecture

- `src/store/session.ts` - Pinia store with plain UI state only: phase,
  peer/display metadata, permissions, chat, msgbox queue, settings mirror,
  MFA/guest/account state and the UI language. Core `Connection`, workers,
  canvases and decoded frames never live in the store.
- `src/session/remote-session.ts` - singleton facade over the one core
  `Connection` (close-then-create lifecycle). It installs the Vue sink before
  creating the connection and exposes the small command surface used by the
  chrome.
- `src/session/vue-sink.ts` - `SessionSink` implementation translating core
  events into store mutations. Video frames go straight to the frame bus,
  audio packets to the core audio module, cursor bitmaps to the cursor cache.
- `src/session/frame-bus.ts` - frame sink singleton; `RemoteCanvas` attaches
  its canvas and draws decoded frames without touching Pinia.
- `src/session/session-actions.ts` - pure command layer between chrome
  components and the facade, so node tests can assert exact payloads.
- `src/session/connect-flow.ts` - pure `#/?id=...&share_token=...` / `#/<id>`
  bootstrap (prefill, share exchange, auto-connect decision).
- `src/session/keymap.ts` / `pointer.ts` / `cursor-cache.ts` - browser event to
  core input mapping and cursor bitmap cache.
- `src/api/account-login.ts` - login/MFA/logout port of the legacy auth adapter;
  challenge secrets stay in memory.
- `src/i18n/` - custom `{Key:{One,Other}}` catalog (`en`/`ru`/`zh`) plus
  `t()`. No vue-i18n dependency; the shape matches the admin panel.
- `src/App.vue` - boots the store, prefills the hash id, warms zstd, exchanges a
  share token and wraps the app in `ElConfigProvider` for the Element Plus
  locale.
- `src/main.ts` - Element Plus on-demand registration (components + theme CSS)
  and Pinia install.

Core modules consumed from `@core`: `connection`, `audio`, `share`,
`server-conf`, `peers-store`, `common`, `message`, `session-sink` and the
generated key/version helpers.

## Internationalization

- Catalogs: `src/i18n/en.json`, `ru.json`, `zh.json`; every key exists in all
  three (enforced by `tests/i18n.test.mjs`).
- Language source: `localStorage 'lang'` -> `navigator.language` -> `en`.
  `zh-CN`/`zh-cn` map to `zh`; the stored value is written back as `zh-CN` so
  the admin panel (same origin) keeps understanding it.
- The selector lives in the connect screen footer so it is reachable before
  login or a session; the choice applies to session chrome as well.
- Element Plus locale packs switch together with the catalog through
  `ElConfigProvider` (same pattern as admin-ui's layout).
- Core-provided message text (msgbox bodies/titles, login errors) stays in the
  language the core/API produced; the UI translates only its own labels.

## Accessibility notes

- Toolbar toggle buttons expose `aria-pressed`; the overflow button exposes
  `aria-expanded`/`aria-controls`.
- Dialogs and drawers use Element Plus focus traps. Escape precedence: browser
  fullscreen exit first, then the topmost dialog/drawer, and only then remote
  input (keydowns focused inside an overlay are never forwarded).
- The session container is `role="application"` with a translated label and a
  "click to capture keyboard" hint when it loses focus.
- While the session owns focus, Tab is forwarded to the remote. Esc is still
  sent to the remote, then releases local capture (a visible hint says so) and
  the canvas leaves the tab order until it is clicked again, so keyboard-only
  users can reach the toolbar and drawers. Fullscreen keeps Esc for the
  browser, and dialogs/drawers keep their own Esc handling.
- IME composition is not forwarded key-by-key; the composed text is sent once
  on `compositionend` through the core string-input path (empty compositions
  are ignored).
- The chat log is a live region only while the drawer is open.
- `prefers-reduced-motion` disables CSS animations/transitions globally.

## Tests

`npm test` runs the node:test suites against the TS sources directly (Node type
stripping): store/sink behavior, connect flow, pointer mapping, keymap, MFA
state, session chrome and i18n completeness/fallback/persistence.

Repository-level web client checks (from the repository root):

```bash
node --test admin-ui/tests/websocket-url.test.mjs tests/webcodecs.test.mjs tests/webclient-core.test.mjs
```

## Deployment layout

The Vue UI is served at `/webclient/ui/`; `/webclient` and `/webclient/`
redirect there (`api/http/router/router.go`, `api/http/router/webclient_test.go`).
The shared media/worker files stay at the web root next to the UI directory:
`ogvjs-1.8.6/`, `yuv-canvas-1.2.6.js`, `yuv.js`, `yuv.wasm`, `libopus.js`,
`libopus.wasm`. `index.html` sets `window.__DESKFORGE_WEB_ROOT__ =
'/webclient/'` so the core resolves them there (falling back to
`document.baseURI`). `vite.config.ts` keeps `base: '/webclient/ui/'` and builds
into `../api/resources/web/ui` (gitignored).

Applied with the Vue client swap:

- The Dart page assets are deleted: `main.dart.js`, `auth.js`, the old
  `index.html`, `manifest.json`, `icons/`, `assets/`, `version.json`,
  `favicon.svg`, and the compiled `js/dist/` bundle. The browser MFA harness is
  gone too (login/MFA lives in `src/api/account-login.ts`).
- `flutter_service_worker.js` stays at its old URL as a self-neutralizing
  worker: it installs no fetch handler, deletes the `flutter-*` caches and
  claims open pages. The inline snippet in `index.html` additionally
  unregisters the legacy `/webclient/` worker and deletes its caches.
- Docker builds this package in the `web-client-ui-builder` stage and copies
  the output to `/app/resources/web/ui/`.
- `CONTRIBUTING.md` and `docs/DEPLOYMENT.md` describe the same layout.

### Optional: future full-root swap

Not applied. Serving the UI directly at `/webclient/` instead of
`/webclient/ui/` would additionally need:

- `base: '/webclient/'` and `build.outDir: '../api/resources/web'` in
  `vite.config.ts` - with `emptyOutDir: false` (or a staging directory), since
  the new outDir contains the core source tree and shared media files.
- `.gitignore` updates for the new generated entry points, and removal of the
  Go redirect.
- A cache-policy decision for `index.html` and the hashed assets; `StaticFS`
  currently sets no explicit `Cache-Control`.
- Browser verification that no legacy service worker or caches remain, plus
  the full connect/login/MFA/guest-share/chat/settings/fullscreen checklist.
