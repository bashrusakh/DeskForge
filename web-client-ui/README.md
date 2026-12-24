# DeskForge Web Client UI

Browser client built with Vue, Pinia, Element Plus and Vite. It owns UI state,
session controls and browser adapters; the RustDesk protocol lives in the shared
`@core` source at `../api/resources/web/js/src`. See the
[protocol baseline](../api/resources/web/js/protos/PROVENANCE.md) and
[update policy](../docs/FORKS-AND-PINS.md#updating-the-browser-protocol).

## Development

From `web-client-ui/`:

```bash
bun install --frozen-lockfile --ignore-scripts
# @core resolves to ../api/resources/web/js/src, so that shared package's
# dependencies must be installed in its own tree too (CI and Docker do this).
(cd ../api/resources/web/js && bun install --frozen-lockfile --ignore-scripts)
# @deskforge/api-client resolves to ../packages/api-client/src; install its
# dependencies in the package tree as well.
(cd ../packages/api-client && bun install --frozen-lockfile --ignore-scripts)
bun run dev        # Vite on :8889, proxies /api, /ws and /webclient-* to :21114
bun run typecheck  # vue-tsc --noEmit (TS + SFC templates)
bun run test           # bun test --isolate --parallel tests/*.test.mjs
bun run build      # writes ../api/resources/web/ui (gitignored)
bun run preview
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

## Session layout

The remote session fills the viewport: `.session-screen` is an absolute
`inset: 0` surface containing the full-size canvas, the bottom status stack
passes pointer input through, and the session controls are a centered overlay
rather than a layout row. The overlay sits at the top of the session viewport
(`top: max(12px, env(safe-area-inset-top))`, width `max-content`, capped at
`calc(100% - 16px)`) above the bottom stack, so the canvas and Match viewer
geometry are not reduced. The panel container passes pointer events through, so
clicks on its padding reach the remote canvas; the control groups and open
poppers/drawers remain interactive.

The overlay uses a dark translucent glass surface with light ink and restyled
Element Plus controls in light and dark application themes. Its corner radius
is capped at 18 px on desktop and 16 px on coarse pointers and viewports up to
720 px, so single-row desktop panels keep a pill shape while wrapped rows and
their controls stay inside the rounded glass. Desktop controls are compact
(24 px). Mute audio and Fullscreen/Exit fullscreen display localized inline
labels on fine-pointer viewports above 720 px; other buttons remain icon-only
with tooltips and `aria-label`s, while the Ctrl+Alt+Del text button and select
value labels keep their text. On coarse pointers and viewports up to 720 px,
toolbar buttons use 40 × 40 px touch targets with compact spacing and hide
those labels; the other icon buttons stay icon-only, and Ctrl+Alt+Del and
select values keep their text. At 767 px and below, a More button toggles the
secondary controls inside the panel at full width; leaving that narrow layout
closes an open overflow menu and resumes auto-hide. Between 768 px and 1100 px
the controls wrap as needed; at 1101 px and wider they stay in one row. The
reveal button at top center has a hit target of at least 24 px on fine pointers
and 40 px on touch/compact viewports, and its visual bar stays clear of the
top edge.

The panel starts expanded; pinning is off by default. A pin toggle
(`.toolbar__pin`, `aria-pressed`) keeps the panel open and hides the reveal
button; pin state is stored in `localStorage` under
`web-client-toolbar-pinned` as `'1'` (pinned) or `'0'` (unpinned). Toggling the
pin keeps focus on the pin control and does not focus the remote stage or arm
keyboard capture. When unpinned, the panel auto-hides after 2400 ms once
capture is ready, focus and pointer are outside the panel, no drawer or
overflow menu is open, and no Element Plus popper, overlay or dialog is
visible. The pointer blocker covers the panel's full visual bounds, including
its pass-through padding and gaps. Interaction with the panel, drawers or
dropdowns pauses/resets the timer; leaving or closing them starts it again.
Stage pointer presses outside panel controls, Escape from the panel, or the
auto-hide timer collapse an unpinned panel; a pinned panel stays open.

Collapsed state adds `toolbar--collapsed` to the labeled `<nav id="toolbar">`,
sets `inert` and `aria-hidden="true"`, removes pointer events from the whole
panel subtree, and fades to `opacity: 0; visibility: hidden` while leaving the
remote canvas clickable at the top edge. Only the reveal button remains. A
pointer click on the reveal button expands the panel and restores focus to the
remote session screen; keyboard activation expands it and focuses the first
control in the panel. Escape from the expanded panel collapses it when unpinned
and moves focus to the stage without forwarding the key; while pinned, Escape
returns focus to the stage and keeps the panel open. The panel controls precede
the session screen in the DOM so Tab moves from the last panel control to the
session screen. While the session screen has keyboard capture, Tab and
Shift+Tab are forwarded to the remote peer (`preventDefault` is called) rather
than moving local focus; Escape forwards to the peer and releases capture,
removing the screen from tab order until clicked again. When capture is
released, an uncaptured focused screen returns via Shift+Tab to the last
toolbar control when expanded or the reveal button when collapsed. Drawers and
overlay surfaces keep pointer interaction while the canvas remains
full-viewport.

## Transport selection

A session prefers a direct WebRTC path only when one is verified: the client
offers WebRTC over encrypted (`wss://`) rendezvous signaling, trickles ICE
candidates, and reports `direct` only when the selected ICE pair is confirmed
non-relayed on both sides. The direct attempt is bounded at 15 s for answer
application, ICE and stats; the authenticated WebRTC handshake that follows has
its own 12 s bound.

The reported route is the actual selected one: `connection_ready` carries an
optional `route` (`direct` with both candidate types, or `relay`) and a
`[DeskForge]` console line names it. A missing or unknown candidate type is not
evidence: it is retried until the direct deadline and never reported as direct.
A relayed ICE pair is rejected with its actual route; the WSS relay leg reports
`relay`. The quality monitor shows this route as Direct or Relay without
candidate addresses.

The direct attempt races the legacy relay transport only when hbbs offers a
relay leg (`RelayResponse`); a relayed result is then held briefly (2.5 s) so a
still-racing direct attempt can win. A punch-only answer (`PunchHoleResponse`
with a WebRTC answer) carries no relay uuid, but when it names a relay server a
failed direct attempt (network failure only) gets one recovery: a fresh
rendezvous socket requests a relay leg (`RequestRelay` with a fresh uuid and
`secure`) and waits for hbbs's `RelayResponse` within one 15 s bound that
includes the socket open. The relay key exchange that follows authenticates
with the peer key from the punch answer: hbbs forwards a controller-initiated
relay response unsigned, while a response that carries its own key keeps
precedence. The recovery leg must authenticate: a non-secure result is an
identity failure, never a session, so it never downgrades. A refusal, missing
relay server or timeout keeps the existing error dialog; once a session was
established, bounded reconnect is the client-side recovery. An identity or
security failure of the direct attempt never requests the relay.

An established session (a `PeerInfo` was received) whose transport fails is
re-connected at most 3 times as fresh attempts, with exponential backoff (1 s,
2 s, 4 s). Retries stop on a terminal identity/security failure and are
cancelled by `close()`; a delivered session or a manual reconnect resets the
budget. Retrying is silent (console diagnostics only), and once a session has
authenticated a reconnect never selects a non-secure relay leg. The existing
error dialog is shown once when the budget is exhausted; an initial connect
that never established a session keeps its existing error behavior.

A direct path benefits from the deployment's STUN responder: hbbs answers STUN
on its UDP port when `STUN=Y`. In the same-origin WS gateway mode, the browser
uses `stun:<public-origin-host>:<HBBS UDP port>` only when the deployment
enables that opt-in; the public origin host must serve (forward) the ID server
UDP port, and the standalone Compose deployment already publishes `21116/udp`.
With `STUN=N` or unset, gateway mode configures no STUN server, so ICE gathers
no server-reflexive candidates and the WSS relay remains the fallback. Behind a
TLS reverse proxy without the same-origin WS gateway marker, the derived STUN
port may not answer: ICE then has no server-reflexive candidates either and the
WSS relay remains the fallback. The client never contacts public STUN servers.
Only the browser uses this HBBS STUN endpoint in gateway mode; a native host
keeps its own ICE/STUN configuration.

## Session video and quality monitor

Display settings distinguish local scaling (fit or actual size, one decoded
pixel per physical viewer pixel) from remote resolution. Actual size provides
native scrollbars and a toolbar toggle for local navigation with touch, wheel
and keyboard input; local navigation does not forward these gestures.
Local scaling is saved in browser storage and does not change the decoded
canvas backing store. Remote resolution is an explicit per-session command,
available on peers from 1.2.4 with advertised modes and keyboard permission.
Match viewer selects the closest advertised mode to the physical viewer size
once; resizing or reconnecting never sends a resolution request. The current
resolution follows peer events, including independent monitor topology updates;
a missing confirmation is reported separately and cleared on a matching late
report. macOS modes use the peer-reported capture size and display scale;
Match viewer estimates the closest logical mode using the current scale,
which may change when the requested mode is applied.

Input is paused when the active capture changes, and resumes only after a
frame of the confirmed capture generation is presented with its new layout.
A topology update is not a video-stream confirmation. Playback continues
while desktop input is suspended. If the peer does not confirm the new target,
select a display or reconnect. Previously forwarded
buttons and keys are released on capture invalidation, cancellation and
focus loss. The software YUV worker tags its actual coalesced output with
the generation and frame size; late conversions cannot reopen input or
overwrite a newer capture. When available, that worker transfers an
ImageBitmap for direct canvas drawing and falls back to RGBA pixels for the
putImageData path when bitmap creation is unavailable or fails. Peers from
1.2.4 identify the video source in
each frame, so queued frames for the previous monitor are acknowledged and
discarded before decoding. Older peers retain their legacy single-display
stream behavior; their frames cannot be disambiguated by source index.

The toolbar is the video profile editor; the settings drawer shows the active
preference and explains the trade-offs. Profiles use the existing per-peer
`image-quality` preference and RustDesk `OptionMessage` quality/FPS requests:
Economy (existing `low`, Low/15 FPS), Balanced (`balanced`, Balanced/30 FPS),
Smoothness (`smooth`, Low/30 FPS), and Clarity (`best`, Best/30 FPS). Balanced
remains the default. These are requested targets, not guaranteed frame rates.
Older peers may ignore the FPS field; RustDesk remains responsible for native
adaptation. No browser-side QoS controller is introduced.

Settings offer Auto or a preferred codec that both this browser can decode and
the remote host can encode. Auto advertises the browser's supported codec
configurations and the OGV VP9 baseline, and sends the RustDesk Auto preference
so the host chooses the encoder with its hardware-aware policy. Explicit choices
are selectable only when the browser's advertised capabilities include the codec
and the peer's `PeerInfo.encoding` reports host support; VP9 is the implicit
baseline and older peers without an encoding payload are not restricted. A
stored preference the peer cannot encode is shown and reported as effective
Auto, and explicit selection is ignored. Explicit choices send the selected
codec as the preference while it is supported, alive, and encodable by the
peer; when it is unavailable or becomes dead, browser probe ranking chooses
among the remaining supported codecs. A mid-session RustDesk
`Misc.supported_encoding` update replaces the cached peer encoding, refreshes
the available choices, and re-advertises the preference and abilities when they
changed. Capabilities are rechecked on connection and remote display changes.
MediaCapabilities is advisory (container playback,
using a representative 30 FPS workload when the stream rate is unknown) and
only ranks that fallback order. The codec level is chosen for the requested
picture size and frame rate using the existing profiles; this is a capability
estimate, not bitstream-level negotiation. A hardware preference is not proof
of hardware decoding. On decoder failure the worker retries the accepted
default configuration once before declaring the codec dead. Changed
configurations replace only the affected decoder at the next key frame.
RustDesk negotiates the actual stream; a preference is not a forced encoder
selection. WebCodecs requires a secure browser context; OGV software VP9
remains available when WebCodecs cannot decode the stream. Fatal decoder
failures remain excluded until reconnect.
Where supported, the decode worker rasterizes decoded VideoFrames on an
OffscreenCanvas and transfers ImageBitmaps to the visible main-thread canvas,
so VideoFrame drawing stays off the UI thread. If OffscreenCanvas 2D or bitmap
transfer is unavailable or fails, or rasterized presentation fails, the worker
falls back to transferring VideoFrames directly for main-thread drawing. If
that transfer or drawing fails, browser ImageBitmap conversion is attempted
before readback of actual I420 frames; unsupported readback formats follow the
existing codec failure/recovery policy. I420 is not requested as a conversion
target from arbitrary decoded formats.
The decode worker retains at most one pending decoded frame alongside one
extraction or unconsumed result; obsolete pending frames are discarded without
affecting encoded-frame acknowledgements. Decoded results are presented on the
main thread at most once per animation frame, newest wins: a superseded result
is released and still answered to the worker, adding at most one refresh of
latency.
Native/2D and legacy WebGL rendering use separate canvas contexts, with only
the last successfully drawn surface visible. The WebGL path retains direct
YUV rendering without an additional canvas-to-canvas copy.
Decoder FPS reflects output counts reported by the worker, which may arrive
later under load; canvas draw FPS does not measure compositor refresh or
end-to-end latency.
The optional local quality monitor uses peer TestDelay messages as its sample
clock and reports the active transport route, incoming codec, decoded FPS,
local canvas draw FPS, encoded video payload bitrate, peer-reported delay and
target bitrate. The Route row shows Direct or Relay from
`connection_ready.route.transport` when present, falls back to
`connection_ready.direct` for a transport that reports only its kind, and shows
— when no route is known; candidate types and addresses are not displayed. It
also shows the peak WebCodecs decode queue size and the number of frames the
decode worker dropped while awaiting a key frame or over the queue cap since
the previous sample; these worker diagnostics are separate from decoded and
presented FPS. Missing measurements show —.
Each sample also carries presentation attribution for the same interval:
worker-side decoded-result coalescing (replaced pending results, excluding
stream resets and teardown) and main-thread `FrameCoalescer` supersession
(excluding intentional cancellation), successful canvas draw timing
(average/maximum ms around the actual draw call), decoded-result arrival to
presentation-callback animation-frame wait timing (average/maximum ms), the
observed WebCodecs result path (`webcodecs:raster`, `webcodecs:native`,
`webcodecs:bitmap` or `webcodecs:yuv`), the canvas surface that received the
latest draw (`2d` or `webgl`), and that canvas's backing-store dimensions.
Timing, path, surface and dimension fields are null when nothing was observed
in the interval; coalescing counters are null when no corresponding telemetry
was observed. A decoded-versus-presented FPS gap can therefore come from worker
or main-thread coalescing, animation-frame scheduling, or canvas draw cost, not
only from `droppedFrames` (which counts only worker key-frame/queue-cap drops).

Input and delivery timing is attributed per interval as well:
`inputToPresentAvgMs`, `inputToPresentMaxMs` and `inputToPresentSamples`
measure discrete input sends (key events and mouse events with a nonzero
button/wheel mask; plain pointer moves are excluded) to the next successfully
presented WebCodecs result. The oldest unserved input is measured once by that
presentation; deltas over 1000 ms are discarded as stale (for example after a
static screen) and still clear the pending input. `frameGapAvgMs` and
`frameGapMaxMs` measure the interval between consecutive successful
presentations of current decode results, keeping the previous presentation time
across sample boundaries until a stream, source or connection reset.
Average/maximum fields are null when the interval measured nothing, and
`inputToPresentSamples` is then 0. `inputMessagesSent` counts the remote-input
messages actually sent in the interval (key events from `inputKey` and
`inputString`, and every `inputMouse` event including coalesced plain pointer
moves; `ctrlAltDel`, `lockScreen` and OS-password input are not counted), and
`sendBufferedMaxBytes` is the maximum outbound queue depth observed on the
session transport (`WebSocket.bufferedAmount` on the relay,
`RTCDataChannel.bufferedAmount` on direct WebRTC), read at each input send and
once per sample. Both are local observations, not network RTT. The latency and
gap fields cover WebCodecs presentation only: they exclude OGV VP9 fallback
draws, worker/main-thread coalescing, compositor refreshes and network or
encoder time, so they bound local input-to-canvas latency rather than full
end-to-end latency.

Hover-only pointer moves (no button held) are coalesced latest-wins to at
most one mouse-move message per animation frame while the local cursor
position updates per event. Pending hover moves are flushed or superseded by
exact positions before button, wheel and keyboard input, and discarded on
input release, pointer cancel/lost capture, focus loss, capture or display
mode invalidation and session close/unmount. Held-button drag moves, button
transitions and wheel/click order remain immediate.

## Session diagnostics

The Settings drawer has a Diagnostics section that downloads one JSON report
locally; nothing is uploaded. **Record 60 s** captures a live session, and
**Test quality profiles (4 × 20 s)** cycles the existing profiles
`low → balanced → smooth → best` every 20 s through a live-only
`remoteSession.setImageQuality(profile, false)` path. The live-only override is
session-scoped, so retry attempts resolve and send it without modifying
persisted peer options or browser storage, even when another option is toggled
during the sweep. The sweep sends the same RustDesk `OptionMessage` profile
changes. It records the active profile, restores the user's original live
profile on completion, early stop or session leave where the session is still
available, and restores the effective default `balanced` live-only when no
profile was stored. Normal UI profile selection remains persistent. While
either mode runs, **Stop & download** ends it early; completion, early stop and
real session end each auto-download the report, while a transient phase change
such as manual reconnect keeps the active recording and sweep profile alive;
**Download last** re-downloads the cached in-memory report. Download failures are non-fatal (the cached report
remains downloadable) and session-end listener failures are isolated from
session teardown. The section states that the report is generated locally and
contains no passwords or tokens.

While recording, a compact non-interactive countdown sits in the existing
bottom status stack so Settings can be closed and the remote session used
without changing pointer pass-through or the hint/quality-monitor layout. The
bottom status-stack countdown is `aria-hidden`; start, stop and profile-sweep
transitions are announced through a polite status region without announcing
every second.

Reports use schema `deskforge.webclient.diagnostics` version 1 and contain:
`mode` (`session` or `profile-sweep`), `startedAt`, `endedAt`, `durationMs`,
`stopReason` (`completed`, `stopped` or `session-ended`), a sanitized
environment summary (browser UA/platform/language/timezone, viewport, screen,
DPR, secure context, hardware concurrency/device memory when available and
WebCodecs availability), a sanitized session summary (peer version/platform/
encoding flags, connection secure/direct/route candidate types, decode path,
image quality, codec preference, display mode, remote/viewer geometry and
available codecs), one sample per second on a monotonic `tMs` with ISO `at`
timestamps plus the current quality status fields and connection/visibility/
focus/msgbox state, and an events timeline (start/stop, profile changes
including observed manual quality changes, profile restore, route/decode-path/
visibility/msgbox changes) whose timestamps remain monotonic even when
transport stats resolve slowly. Quality status fields include `decodedFps`,
`presentedFps`, `maxDecodeQueueSize`, `droppedFrames`, the presentation
attribution fields `workerCoalescedFrames`, `mainCoalescedFrames`, `drawAvgMs`,
`drawMaxMs`, `rafWaitAvgMs`, `rafWaitMaxMs`, `presentationPath` (bounded to
`webcodecs:raster`, `webcodecs:native`, `webcodecs:bitmap` or `webcodecs:yuv`),
`presentationSurface` (`2d` or `webgl`), `canvasWidth` and `canvasHeight`, the
input/delivery timing fields `inputToPresentAvgMs`, `inputToPresentMaxMs`,
`inputToPresentSamples`, `frameGapAvgMs` and `frameGapMaxMs`, and the outbound
queue fields `inputMessagesSent` and `sendBufferedMaxBytes`; unobserved fields
are `null`. `requestedFps` is the FPS target of the live effective quality
profile at capture time (a request, not a measurement, and not part of
`QualityStatus`). These additive nullable fields keep schema
version 1 compatible with existing v1 consumers; field names and meanings are
described in the quality monitor section above. The msgbox field is only a
bounded notice classification (`error`, `input-password`,
`re-input-password`, `connecting`, `success` or `other` for unknown types);
free-form notice title and text are never exported. Direct WebRTC samples
include selected candidate-pair RTT (ms), available outgoing bitrate, candidate
types, transport byte/packet counters and data-channel message/byte counters
when the browser exposes them; unsupported, missing or closed stats and WSS
relay sessions record `null`.
Per-second samples and profile slots are captured synchronously: a slow or
non-settling stats query never delays samples or profile transitions. At most
one stats request is in flight per run, and its result is attached only to the
requesting sample while that run is active; late results after stop or a new
run are discarded. A non-settling stats query never blocks scheduled completion
and download. Candidate IP addresses, passwords, access tokens, share
credentials, OS passwords, peer IDs, usernames, hostnames and raw `localStorage`
data are never exported.

## Internationalization

Catalogs in `src/i18n/` cover English, Russian and Chinese with matching keys
(enforced by `tests/i18n.test.mjs`). Language preference: local storage `lang`,
browser language, then English. Normalize Chinese to `zh-CN` in storage for
admin UI compatibility.

The selector is available before login or a session. Apply the same language
to the session chrome and Element Plus locale; core/API messages retain their
original language.

## Keyboard input

While the session screen has keyboard capture, printable keys follow the active
browser keyboard layout (`KeyboardEvent.key`), including Cyrillic and shifted
symbols. Ctrl/Alt/Meta chords, modifiers, navigation, function, numpad and
Space keys keep physical `KeyboardEvent.code` mapping; browser-reserved chords
remain unforwarded. A forwarded key reuses the name sent on key-down for
auto-repeat, key-up and capture release even if the layout changes while it is
held; `Dead`, `Process`, `Unidentified` and control key values are ignored. IME
composition is not forwarded key-by-key; the composed text is sent once on
`compositionend` through the core string-input path (empty compositions are
ignored).

## Accessibility notes

- The session toolbar is a labeled `<nav id="toolbar" aria-label="Session controls">`
  landmark with individual tab stops rather than a composite `toolbar` keyboard
  model. Enter and Space activate the focused control directly; tooltip trigger
  keys are disabled so tooltips do not intercept activation. Toggle buttons
  (including the pin) expose `aria-pressed`, the More button exposes
  `aria-expanded`/`aria-controls="toolbar-secondary"` and receives focus back
  when the overflow menu is closed by its button or Escape; outside clicks and
  leaving the narrow layout close the menu without returning focus to More. The
  reveal button is labeled with `aria-controls="toolbar"` and
  `aria-expanded="false"` while the panel is collapsed. The Mute audio and
  Fullscreen/Exit fullscreen buttons show a visible label matching their
  `aria-label` on fine-pointer viewports above 720 px; coarse pointers and
  viewports up to 720 px hide the label and keep the `aria-label` and tooltip.
  Toggling the pin leaves focus on the pin control, so keys are not forwarded
  to the peer until the stage is focused again.
- The collapsed panel is `inert` and `aria-hidden="true"` with all pointer
  interaction disabled; focus moves to `.session-screen` if it was inside the
  panel when the panel hides. A pointer click on the reveal button restores
  focus to `.session-screen`, while keyboard activation moves focus to the first
  panel control after rendering. When expanded, toolbar controls precede the
  session screen in DOM order; when collapsed, the reveal button is the only
  tab stop before the session screen. While the screen has keyboard capture,
  Tab and Shift+Tab are forwarded to the remote peer instead of moving local
  focus. After Escape releases capture, an uncaptured focused screen returns
  via Shift+Tab to the last toolbar control when expanded or the reveal button
  when collapsed, and Tab from the reveal button does not enter the inert
  collapsed toolbar.
- Auto-hide pauses while focus or the pointer is inside the panel, a drawer or
  overflow menu is open, or a popper/overlay/dialog is visible; it resumes when
  those blockers clear. The pointer blocker covers the panel's full visual
  bounds, including pass-through padding and gaps, and leaving the ≤767 px
  layout clears an open overflow menu and resumes auto-hide. Pin state persists
  via `localStorage['web-client-toolbar-pinned']` (`'1'`/`'0'`).
- Dialogs/drawers trap focus; overlay keystrokes never reach the remote. Escape
  priority: leave browser fullscreen to the browser; let the topmost
  drawer/dialog/overlay handle Escape; let an open select/Element Plus popper
  close first; close an open overflow menu and return focus to More; from the
  expanded toolbar, move focus to the remote screen (collapsing the panel when
  unpinned; pinned keeps it open) without forwarding that Escape to the peer;
  then remote input when `.session-screen` is focused (forwards Escape and
  releases capture). Escape collapse calls `preventDefault`/`stopPropagation`
  before focus moves so it is not forwarded.
- The session container has `role="application"`, a translated label and a
  keyboard-capture hint. While captured, Tab and Shift+Tab go to the remote
  peer rather than moving local focus; Escape goes to the remote and releases
  capture, removing the screen from tab order until clicked again. When
  capture is released, an uncaptured focused screen returns via Shift+Tab to
  the last toolbar control (expanded) or the reveal button (collapsed), and
  Tab from the reveal button does not enter the inert collapsed toolbar.
- The chat log is a live region only while the drawer is open.
- Diagnostics recording start/stop and profile-sweep changes announce through a
  polite status region; the per-second visual countdown is hidden from
  assistive technology.
- `prefers-reduced-motion` disables CSS animations/transitions globally.

## Tests

`bun run test` runs the node:test suites against the TS sources directly (Bun
executes TypeScript directly): store/sink behavior, connect flow, pointer mapping, keymap, MFA
state, session chrome and i18n completeness/fallback/persistence.

Repository-level web client checks (from the repository root):

```bash
bun test --isolate admin-ui/tests/websocket-url.test.mjs tests/webcodecs.test.mjs tests/webclient-core.test.mjs
```

## Deployment layout

`/webclient` and `/webclient/` redirect to `/webclient/ui/`. Vite builds into
`../api/resources/web/ui`; shared media/worker assets remain under `/webclient/`.
`window.__DESKFORGE_WEB_ROOT__` points the core there, falling back to
`document.baseURI`. Keep the Vite base and Go redirect aligned.

Docker builds this package in the `web-client-ui-builder` stage and copies its
output to `/app/resources/web/ui/`. See [Deployment](../docs/DEPLOYMENT.md#web-client)
for the operator configuration.
