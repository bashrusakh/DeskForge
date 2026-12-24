# WebRTC browser acceptance and rollout

Acceptance procedure and rollout checklist for the browser WebRTC direct
transport with WSS relay fallback (issue #464, stage D). The automated matrix
runs in CI without live peers; live-peer rows need a real RustDesk client and
network control. **The automated matrix does not establish interoperability
with unchanged RustDesk clients** - that is a live-peer result.

Transport behavior is documented in the
[web client README](../web-client-ui/README.md#transport-selection) and the
deployment settings in [Deployment](DEPLOYMENT.md#web-client). This page owns
the acceptance evidence and the rollout/rollback record.

## Controls

| Control | Where it lives | Default | Effect |
| --- | --- | --- | --- |
| Direct attempt | web client code | automatic | Active by default when the browser exposes `RTCPeerConnection` and rendezvous signaling is `wss://`. There is no separate WebRTC toggle. |
| `STUN` | HBBS environment or CLI ([STUN responder](DEPLOYMENT.md#stun-responder), `.env`) | off | Answers STUN on the HBBS UDP port so browsers gather server-reflexive candidates for NAT traversal; it does not enable or disable direct attempts. |
| `ALWAYS_USE_RELAY` | HBBS environment or CLI (`.env`) | off | Suppresses the WebRTC offer and forces the relay path: the relay-only kill switch and rollback control. |
| Web client | Server settings → General; fallback `RUSTDESK_API_APP_WEB_CLIENT` | on | Serves the browser client at `/webclient/`. |
| WS gateway marker | Same-origin gateway (`window.deskforgeWsProxy`) | n/a | When the deployment enables STUN (`STUN=Y`) and serves the ID server UDP port on the public origin host, the browser uses `stun:<public-origin-host>:<HBBS UDP port>`; with `STUN=N` or unset the default gateway configures no STUN server (no UDP path) and the WSS relay remains the fallback. |

A direct path is never required: the WSS relay remains the fallback whenever
HBBS offers a relay leg, and an identity or security failure never falls back.

## Automated acceptance

From the repository root, with Bun, Playwright and a Chromium browser available:

```bash
python3 tests/webclient_webrtc_browser.py --matrix
```

The CI web client job runs the same script with `--matrix` on pull requests
that touch the web client and uploads the `webrtc-acceptance-matrix` artifact:
`acceptance-matrix.json` and `acceptance-matrix.md`, one row per invariant with
its evidence. Set `DESKFORGE_WEBRTC_ACCEPTANCE_DIR` to write it elsewhere. The
job fails on any `FAIL` row; a `BLOCKED` suite row also fails in CI.

| ID | Stage | Invariant |
| --- | --- | --- |
| AUTO-01 | C1 | Signaling envelope and ICE candidate wire contract; malformed endpoints rejected. |
| AUTO-02 | B/C2 | Ordered reliable bootstrap channel, signed identity bound to the DTLS certificate, framing, backpressure and reassembly. |
| AUTO-03 | B | Authenticated WebRTC session handshake and messages over real DTLS. |
| AUTO-04 | C3 | A verified direct pair wins the relay race; the losing relay is cancelled without post-cancel writes. |
| AUTO-05 | C3 | An unverified direct attempt is held for the preference window; relay wins and the losing peer closes. |
| AUTO-06 | C4 | The reported route is the browser's actual selected ICE pair. |
| AUTO-07 | C4 | Route classification: a relayed side is decisive, unknown is never direct. |
| AUTO-08 | C3 | Relay-only ICE is never reported direct and the attempt stays bounded. |
| AUTO-09 | C4 | Reconnect budget: 3 attempts, 1/2/4 s backoff, cancel/reset/block. |
| AUTO-10 | B | Malformed fragments and oversized messages fail closed. |
| AUTO-11 | D | STUN servers derive from the rendezvous endpoint or enabled gateway config only, never public defaults. |
| AUTO-12 | B/C | web-client-ui WebRTC transport suites. |
| AUTO-13 | C3/C4 | web-client-ui connection selection, lifecycle and reconnect suites. |

The rows run the shipped browser code against a real loopback `RTCPeerConnection`
pair (browser ICE, DTLS and SCTP, no STUN) plus the focused `web-client-ui`
suites. Server-side relay policy also has Rust tests in `server/`
(`cargo test`), for example
`always_use_relay_overrides_peer_ice_policy_and_force_relay`.

## Live-peer acceptance

### Prerequisites

- A DeskForge deployment reachable over HTTPS with the web client enabled.
- An unchanged native RustDesk 1.5.5 host registered to the same HBBS with the
  DeskForge public key configured, and an older peer for LIVE-14.
- A Chromium-based browser (record the exact version) with DevTools.
- Control over the HBBS environment (`STUN`, `ALWAYS_USE_RELAY`) and over the
  network path (UDP blocking, a second network for NAT rows, IPv6 for LIVE-03).

### Common procedure

Steps 1-3 apply to every row; the row then adds its own action and expected
result.

1. Open `https://<origin>/webclient/` and connect to the host ID.
2. Keep the DevTools console open filtered by `[DeskForge]`.
3. Record the route line of the established session
   (`[DeskForge] transport route: ...`), confirm the session is usable (video,
   keyboard, clipboard as permitted), and confirm authentication succeeded
   against the expected device identity. A `direct (...)` line is only printed
   for a verified non-relayed pair; `relay` is the WSS relay leg.

Route values to expect: `direct (local host, remote host)` on one LAN,
`direct (local srflx, remote srflx)` or with `prflx` through NAT, and `relay`
(or `relay (local relay, remote host)` for a relayed ICE pair).

### LIVE-01 Direct on the same LAN

- **Set up:** browser and host on the same subnet; `STUN=Y` optional.
- **Steps:** common procedure.
- **Expected:** `direct` with `host` candidate types on both sides; no relay
  session; the authenticated session works.
- **Evidence:** console route line, `chrome://webrtc-internals` selected pair,
  hbbs/hbbr log excerpt.

### LIVE-02 Direct through NAT (srflx/prflx)

- **Set up:** host behind a cone NAT; browser on a different network (mobile
  hotspot or VM); `STUN=Y`; UDP allowed.
- **Steps:** common procedure.
- **Expected:** `direct` with `srflx` and/or `prflx` candidate types; relay is
  cancelled when direct verifies.
- **Evidence:** route line, selected pair types, hbbr log excerpt (any relay
  session ends when direct wins).

### LIVE-03 Direct over IPv6

- **Set up:** HBBS reachable over IPv6, host and browser with IPv6.
- **Steps:** common procedure.
- **Expected:** `direct` with IPv6 host/srflx candidates; session works.
- **Evidence:** route line, selected pair addresses from webrtc-internals.

### LIVE-04 Symmetric NAT is not treated as a prohibition

- **Set up:** host or browser behind symmetric NAT; no TURN server.
- **Steps:** common procedure.
- **Expected:** the server neither promises nor forbids P2P; the browser either
  verifies a direct pair (often via `prflx`) or falls back to relay after the
  bounded attempt. It never reports direct without a verified pair.
- **Evidence:** route line, webrtc-internals ICE state history, relay usage.

### LIVE-05 Blocked UDP falls back to the WSS relay

- **Set up:** block outbound UDP from the browser network (firewall or
  `iptables -A OUTPUT -p udp -j REJECT` in a test VM); relay reachable over TCP.
- **Steps:** common procedure; start the connection with UDP blocked.
- **Expected:** direct never verifies; a relayed result is held at most 2.5 s
  for a still-racing direct attempt, then the WSS relay session establishes.
  The direct attempt itself stays bounded (15 s for answer, ICE and stats, 12 s
  for the handshake). Route `relay`; authentication is unchanged.
- **Evidence:** route line, timing from connect to session, hbbr relay log.

### LIVE-06 Forced relay policy

- **Set up:** `ALWAYS_USE_RELAY=Y` on HBBS and recreate the containers;
  confirm the startup log `ALWAYS_USE_RELAY=Y`.
- **Steps:** common procedure.
- **Expected:** HBBS suppresses the WebRTC offer, so no direct attempt can
  succeed; route `relay`; session works.
- **Evidence:** hbbs startup log, browser route line, absence of a WebRTC
  answer in hbbs debug logs.

### LIVE-07 WSS-only network

- **Set up:** only TCP 443 allowed; UDP and other TCP ports blocked.
- **Steps:** common procedure.
- **Expected:** no ICE candidates that can reach the peer; route `relay`;
  session works through the WSS relay.
- **Evidence:** route line, webrtc-internals candidate list, network rules.

### LIVE-08 Identity mismatch fails closed

- **Set up:** in a staging deployment, make the peer identity disagree with
  what the browser trusts (for example a signaling proxy that rewrites the SDP
  fingerprint, or a host registered with a different HBBS key than the browser
  trusts).
- **Steps:** attempt the connection.
- **Expected:** the connection is rejected with an identity/security error;
  there is no relay fallback and no session; the error dialog is the existing
  one. The browser never downgrades authentication.
- **Evidence:** console error, absence of an hbbr relay session, screenshot of
  the dialog.

### LIVE-09 Framing failure fails closed

- **Set up:** a controlled peer or intermediary that can corrupt a DataChannel
  frame (test build only - an unchanged RustDesk client sends valid frames).
- **Steps:** establish a session, then inject an invalid header or an oversized
  message.
- **Expected:** the stream terminates the session with a framing error and no
  partial message is delivered; nothing is forwarded to the peer.
- **Evidence:** console error, session end, hbbr/hbbs logs.

### LIVE-10 Concurrent attempts

- **Set up:** two browser tabs connected to the same host.
- **Steps:** connect in both tabs, then close one.
- **Expected:** each tab owns its transport and route; closing one does not
  affect the other; no cross-session input or video.
- **Evidence:** route line per tab, hbbr session list, host-side session list.

### LIVE-11 Reconnect after transport loss

- **Set up:** an established session.
- **Steps:** drop the network for ~1 s and restore it; repeat until the budget
  ends, then connect manually.
- **Expected:** `[DeskForge] transport lost; retrying in ...` followed by at most
  three fresh attempts with 1 s, 2 s and 4 s backoff; a successful retry
  re-reports the route; a terminal identity failure stops retrying; the error
  dialog appears once when the budget is exhausted; a manual reconnect resets
  the budget.
- **Evidence:** full console log, timeline of attempts, hbbs/hbbr logs.

### LIVE-12 Sharing and permissions

- **Set up:** a share token session (`#/?id=...&share_token=...`) and a
  permission-denied input (keyboard or clipboard not granted).
- **Steps:** connect through the share, try a denied input and a permitted one.
- **Expected:** the share supplies a device credential, not an account
  authorization; denied input stays denied; the route is reported honestly.
- **Evidence:** route line, permission dialog, input behavior.

### LIVE-13 Reverse proxy compatibility

- **Set up:** (a) the bundled same-origin WS gateway; (b) a TLS reverse proxy
  without the gateway marker.
- **Steps:** common procedure in both layouts.
- **Expected:** (a) with `STUN=N` or unset no STUN is configured and the relay
  is used unless host candidates suffice; with `STUN=Y` and the ID server UDP
  port reachable on the public origin host, the browser uses that HBBS STUN
  endpoint and the relay remains the fallback when no direct pair verifies;
  (b) the derived STUN port may not answer, so ICE may have no server-reflexive
  candidates and relay remains the fallback. No mixed content and no WSS
  downgrade in either layout.
- **Evidence:** route line, browser security panel (wss), deployment config.

### LIVE-14 Older peer

- **Set up:** a RustDesk peer older than 1.5.5 (no WebRTC answer).
- **Steps:** common procedure.
- **Expected:** no WebRTC answer is received; the legacy WSS relay behavior is
  unchanged; route `relay`; session works.
- **Evidence:** route line, hbbs log (no WebRTC answer), session proof.

### LIVE-15 Performance

- **Set up:** a reachable host, direct and relay paths, a repeatable workload
  (for example a 30 s video + input session).
- **Steps:** at least 10 runs per variant, alternating direct and relay.
- **Expected:** comparable metrics reported with actual numbers, not a claim
  of equivalent latency; direct should not regress the relay path.
- **Evidence:** metrics table in the PR, method and environment, limitations
  (issue #464 per-PR performance policy).

## Evidence capture

For each row attach to the issue or PR:

- the browser console excerpt with the `[DeskForge]` route and reconnect lines;
- a `chrome://webrtc-internals` dump (or screenshots of the selected pair) for
  ICE rows;
- the relevant hbbs/hbbr log excerpt and the effective non-secret settings
  (`STUN`, `ALWAYS_USE_RELAY`); never attach keys, tokens or a full `.env`;
- the browser version, the native client version and the network conditions.

## Rollout checklist

Direct attempts are active by default when signaling is available, so this
checklist is an evidence gate for declaring interoperability accepted or
production-validated, not an enable switch. Do not make that claim until every
item is evidenced on the candidate commit; use `ALWAYS_USE_RELAY=Y` if a
deployment must stay relay-only while evidence is pending:

- [ ] all automated rows (`AUTO-*`) PASS in CI, and the uploaded artifact has
      no `FAIL` or `BLOCKED` row;
- [ ] LIVE-01 to LIVE-07 executed with unchanged RustDesk 1.5.5, each with its
      route line and session proof;
- [ ] LIVE-08 to LIVE-11 executed: identity and framing fail closed, concurrent
      sessions are independent, reconnect is bounded;
- [ ] LIVE-12 to LIVE-14 executed: sharing/permissions, both reverse-proxy
      layouts, an older peer;
- [ ] LIVE-15 performance evidence published in the PR;
- [ ] every untested environment is reported as untested in the PR.

### Direct connectivity and STUN in a deployment

1. Confirm the deployment serves the web client over HTTPS/WSS. Direct attempts
   run by default when signaling is available; no separate WebRTC toggle is
   needed.
2. Optionally set `STUN=Y` in the HBBS environment (`.env`) and recreate the
   containers (`docker compose up -d`); confirm `STUN=Y` in the HBBS startup
   log. STUN only adds server-reflexive candidates for NAT traversal: host
   candidates can still connect directly on a LAN without it. In the bundled
   same-origin WS gateway, `STUN=Y` configures the browser to use
   `stun:<public-origin-host>:<HBBS UDP port>`; the public origin host must
   serve and forward the ID server UDP port (`compose.standalone.yaml`
   publishes `21116/udp`). With `STUN=N` or unset, the default gateway has no
   UDP path for STUN and the WSS relay remains the fallback. Only the browser's
   ICE uses this HBBS STUN endpoint in gateway mode; a native host keeps its own
   ICE/STUN configuration.
3. Connect from the browser and confirm a `direct (...)` route line for a
   verified direct path.
4. If the network has no UDP path, direct cannot verify; the WSS relay fallback
   stays in place and the acceptance rows for that environment are reported as
   such.

### Rollback

1. Set `ALWAYS_USE_RELAY=Y` in the HBBS environment and recreate the
   containers. HBBS then suppresses the WebRTC offer, so browsers use the WSS
   relay.
2. Confirm `ALWAYS_USE_RELAY=Y` in the HBBS startup log and a
   `[DeskForge] transport route: relay` line in the browser.
3. `STUN=N` additionally removes server-reflexive candidates, but host
   candidates can still connect directly on a LAN; `ALWAYS_USE_RELAY` is the
   complete relay-only kill switch.
4. To revert the browser bundle itself, redeploy the previous image tag.

## What still requires live clients

The automated matrix proves the C1-C4 invariants in one Chromium build on
loopback. It cannot prove: interoperability with unchanged RustDesk 1.5.5,
real NAT/IPv6 traversal, blocked-UDP fallback timing, forced-relay behavior of a
real deployment, WSS-only networks, staged identity/framing failures with a
real peer, reconnect under real packet loss, sharing/permissions, reverse-proxy
layouts, older peers, or performance. Those are the LIVE rows above, executed
by a human with real clients.
