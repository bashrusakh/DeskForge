# DeskForge Web Client UI

Browser client built with Vue, Pinia, Element Plus and Vite. It owns UI state,
session controls and browser adapters; the RustDesk protocol lives in the shared
`@core` source at `../api/resources/web/js/src`.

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

| Area | Responsibility |
| --- | --- |
| `src/store/` | Plain UI state only; no core connections, workers, canvases or decoded frames. |
| `src/session/` | One core connection (close before creating another); install the Vue event sink before connecting. Pure commands/input mapping and hash bootstrap (`#/?id=...&share_token=...`, `#/<id>`). |
| Media | Video goes directly to the canvas through the frame bus; audio to the core audio module, cursor bitmaps to the cursor cache. None goes through Pinia. |
| `src/api/` | Account login, MFA and logout; challenge secrets stay in memory. |
| `src/i18n/` | Shared catalog shape with the admin UI; no vue-i18n dependency. |

## Session video and quality monitor

Settings offer Auto or a preferred codec among the browser's advertised
capabilities. Auto ranks WebCodecs-supported codec configurations using
browser-reported smoothness and power efficiency when available, rechecking
on connection and remote display changes. MediaCapabilities is advisory
(container playback, using a representative 30 FPS workload when the stream
rate is unknown). The codec level is chosen for the requested picture size
and frame rate using the existing profiles; this is a capability estimate,
not bitstream-level negotiation. A hardware preference is not proof of
hardware decoding. On decoder failure the worker retries the accepted
default configuration once before declaring the codec dead. Changed
configurations replace only the affected decoder at the next key frame.
RustDesk negotiates the actual stream; a preference is not a forced encoder
selection. WebCodecs requires a secure browser context; OGV software VP9
remains available when WebCodecs cannot decode the stream. Fatal decoder
failures remain excluded until reconnect.
Where supported, decoded VideoFrames are transferred directly to the visible
canvas without explicit I420 readback. The decode worker retains at most one
pending decoded frame alongside one extraction or unconsumed result; obsolete
pending frames are discarded without affecting encoded-frame acknowledgements.
If native transfer or drawing fails, browser ImageBitmap conversion is
attempted before readback of actual I420 frames; unsupported readback
formats follow the existing codec failure/recovery policy. I420 is not
requested as a conversion target from arbitrary decoded formats.
Native/2D and legacy WebGL rendering use separate canvas contexts, with only
the last successfully drawn surface visible. The WebGL path retains direct
YUV rendering without an additional canvas-to-canvas copy.
Decoder FPS reflects output counts reported by the worker, which may arrive
later under load; canvas draw FPS does not measure compositor refresh or
end-to-end latency.
The optional local quality monitor uses peer TestDelay messages as its sample
clock and reports the incoming codec, decoded FPS, local canvas draw FPS, encoded video payload
bitrate, peer-reported delay and target bitrate. Missing measurements show —.

## Internationalization

Catalogs in `src/i18n/` cover English, Russian and Chinese with matching keys
(enforced by `tests/i18n.test.mjs`). Language preference: local storage `lang`,
browser language, then English. Normalize Chinese to `zh-CN` in storage for
admin UI compatibility.

The selector is available before login or a session. Apply the same language
to the session chrome and Element Plus locale; core/API messages retain their
original language.

## Accessibility notes

- Toolbar toggle buttons expose `aria-pressed`; the overflow button exposes
  `aria-expanded`/`aria-controls`.
- Dialogs/drawers trap focus; overlay keystrokes never reach the remote. Escape
  priority: browser fullscreen, topmost overlay, then remote input.
- The session container has `role="application"`, a translated label and a
  keyboard-capture hint. When captured, Tab goes to the remote; Esc goes to the
  remote and then releases capture, removing the canvas from tab order until
  clicked again. Local controls remain keyboard-accessible.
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

`/webclient` and `/webclient/` redirect to `/webclient/ui/`. Vite builds into
`../api/resources/web/ui`; shared media/worker assets remain under `/webclient/`.
`window.__DESKFORGE_WEB_ROOT__` points the core there, falling back to
`document.baseURI`. Keep the Vite base and Go redirect aligned.

Docker builds this package in the `web-client-ui-builder` stage and copies its
output to `/app/resources/web/ui/`. See [Deployment](../docs/DEPLOYMENT.md#web-client)
for the operator configuration.
