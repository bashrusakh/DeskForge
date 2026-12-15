# DeskForge Web Client UI

Vue 3 + Pinia + Element Plus (on-demand subset) admin-less web client, built by
Vite and served by the Go API under `/webclient/ui/`; `/webclient/` redirects
there. It replaces the legacy Flutter/Dart page; this document records the swap
checklist.

The RustDesk-compatible core stays in `../api/resources/web/js/src` and is
imported through the `@core` alias. Nothing in this package re-implements the
protocol: it owns reactive UI state, the session chrome and the browser
adapters around the core `Connection`.

## Development

From `web-client-ui/`:

```bash
npm ci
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
- `src/session/connect-flow.ts` - pure `#/?id=...&share_token=...` bootstrap
  (prefill, share exchange, auto-connect decision).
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

## Phase 4 swap checklist

Goal: serve the Vue UI at `/webclient/` instead of `/webclient/ui/` and retire
the Dart page. Everything below is a plan, not yet applied.

> Phase 4 S1 kept the built UI at `/webclient/ui/` and made `/webclient/`
> redirect there. It also deleted the Dart page assets, the legacy `js/dist`
> bundle and the old browser MFA harness. Items below that assume the build
> moves to the web root are not part of S1.

- [ ] **Vite base/output.**
  - `base: '/webclient/ui/'` -> `base: '/webclient/'` in `vite.config.ts`.
  - `build.outDir`: `../api/resources/web/ui` -> `../api/resources/web`.
  - **Do not keep `emptyOutDir: true` with the new outDir**: it would delete
    the core source tree (`api/resources/web/js/src`) and shared media deps.
    Set it to `false` and delete the retired Dart files explicitly (below), or
    build to a staging directory and copy only `index.html` + `assets/`.
  - Keep `window.__DESKFORGE_WEB_ROOT__ = '/webclient/'` in `index.html`
    (classic inline script before the module entry). Worker/media files live
    at the web root in both layouts, and the core resolves their URLs against
    it, falling back to `document.baseURI`.
  - Update `.gitignore`: `api/resources/web/ui/` disappears; ignore the new
    generated entry points (`/api/resources/web/index.html`,
    `/api/resources/web/assets/`) without ignoring tracked sources.
- [ ] **Delete the Dart page assets** from `api/resources/web/` after the new
  build is in place:
  - `main.dart.js`
  - `auth.js` (MFA/login now lives in `src/api/account-login.ts`)
  - old `index.html` entry (replaced by the Vite build; the old script tags for
    `auth.js` and `js/dist/index.js` go with it)
  - `flutter_service_worker.js`
  - `manifest.json`, `icons/`, `assets/`, `version.json`, `favicon.svg`
  - `js/dist/` (the compiled bundle for the Dart entry) once nothing loads it
  - Keep the shared media/runtime files used by the core: `ogvjs-1.8.6/`,
    `yuv-canvas-1.2.6.js`, `yuv.js`, `yuv.wasm`, `libopus.js`, `libopus.wasm`.
- [ ] **Service worker.** The current `index.html` unregisters the legacy
  `/webclient/` SW and deletes `flutter-*` caches. Plan: ship a no-op
  `flutter_service_worker.js` (self-unregistering) for one release, keep the
  inline cleanup snippet meanwhile, then remove both. Verify in a browser that
  had the old Dart client installed.
- [ ] **Retire `js/dist`.** Delete `api/resources/web/js/dist/` and any build
  scripts/CI references that only produce it. `api/resources/web/js/src`
  remains the `@core` source of truth.
- [ ] **Go routing.** `api/http/router/router.go` already serves
  `/webclient` from `resources/web`; no route change is expected. Verify
  `/webclient/` returns the new `index.html` and `/webclient/ui/` is gone.
- [ ] **Caching header decision - pending owner.** `StaticFS`/`http.FileServer`
  currently sets no explicit cache policy. Decide whether `index.html` (and the
  hashed `assets/`) need `Cache-Control: no-store`/immutable headers before the
  swap; do not change Go headers without that decision.
- [ ] **Docker.** `docker/Dockerfile` copies
  `web-client-ui-builder:/build/api/resources/web/ui` to `/app/resources/web/ui/`.
  After the outDir swap, copy the built files over `/app/resources/web/`
  instead, keeping the `COPY api/resources /app/resources` ordering so the new
  entry wins.
- [ ] **Docs/CI.** Update `CONTRIBUTING.md`, `docs/DEPLOYMENT.md`, this README
  and any path classifier entries that still assume `/webclient/ui/`.
- [ ] **Verification.** `npm run typecheck && npm test && npm run build`; build
  the Docker image and open `/webclient/` (connect, login, MFA, guest share,
  chat, settings, fullscreen); confirm no 404s for media deps and that the old
  SW/caches are gone.
