# ADR 0001: Server language choice (Rust network core + Go API)

- **Status:** Proposed
- **Branch:** `chore/arch-optimization` (experimental; base `acca779`)
- **Date recorded:** 2026-12-15

> Status note: the repository has no pre-existing ADR directory or status
> convention to follow, and the recommendation below is a preliminary one
> recorded on an experimental branch. This ADR is therefore **Proposed**, not
> Accepted, until the project owner confirms it. Recording this ADR does not
> authorize any rewrite.

## Context

DeskForge runs two server toolchains side by side (see
[Architecture](../ARCHITECTURE.md)):

- A **Rust network core** — `hbbs` (rendezvous/ID) and `hbbr` (relay) in
  `server/`, built on the tracked shared-library copy in `libs/hbb_common/`
  (protobuf rendezvous protocol, framed TCP/UDP/WebSocket streams, Ed25519
  key handling, the SQLite peer registry). This side is wire-compatible with
  upstream RustDesk clients by construction; its shape is inherited from that
  ecosystem rather than chosen freely.
- A **Go API** (`apimain` in `api/`) — native-client REST API, admin API,
  account/OIDC/LDAP/MFA/audit/address-book services, the loopback
  server-command channel to `hbbs`/`hbbr`, the HS256 JWT contract, and the
  GitHub-Actions-based Client Builder.

The split creates real seams that must be maintained by hand: identical JWT
claims in two languages ([`api/lib/jwt/jwt.go`](../../api/lib/jwt/jwt.go) /
[`server/src/jwt.rs`](../../server/src/jwt.rs)), a shared Ed25519 public-key
file, a text command protocol over loopback TCP, and two databases that model
overlapping peer concepts without synchronizing. It also means two build
chains (Cargo + Go modules, both in one Docker image under s6).

### Measured sizes (at `f09b2be`, `wc -l`)

| Codebase | Lines | Method |
| --- | --- | --- |
| `server/src/*.rs` | 3,529 | `find server/src -name '*.rs' \| xargs wc -l` |
| `libs/hbb_common/src/*.rs` (all) | 13,434 | same, over the tracked library |
| `libs/hbb_common/src` server-used (approx.) | ~9,597 | total minus `websocket.rs` (914) and `webrtc.rs` (2,923), which are feature-gated off in the server build (`default-features = false`); still includes `#[cfg(feature = "client")]` branches in `stream.rs`/`socket_client.rs`, so this is an upper bound on compiled server code, not an exact figure |
| `api` production Go | 32,711 | `find api -name '*.go' ! -name '*_test.go' -not -path 'api/docs/*'` (excludes generated Swagger docs, 11,993 lines, and non-doc test lines, 22,989; total `*_test.go` is 23,102, of which 113 sit under `api/docs`) |
| `libs/hbb_common/protos/rendezvous.proto` | 310 | the wire protocol definition a port must reproduce byte-for-byte |

By this measure the Rust network core to be reimplemented in a Go-only move
is roughly 13k lines (`server/` + server-used `hbb_common`) plus the protobuf
contract; a Rust-only move would have to reimplement roughly 33k lines of Go
production code including the Client Builder's GitHub dispatch/polling
machinery. The Vue admin UI (~34k lines under `admin-ui/src`) is unaffected
by either move except through the HTTP API contract.

### Optimization effects measured so far on this branch

These were obtained without changing the language split:

- **Server lockfile:** `grep -c '^\[\[package\]\]' server/Cargo.lock` went
  539 (`1d40135`, pre-branch ancestor, pre-optimization state) → 474 (`de09a83`,
  unused deps incl. the git `reqwest` dropped, sqlx macros → runtime
  queries) → 465 (`33f197e`, tungstenite 0.29 unification + `hbb_common`
  `client` profile) → 488 (`82b6161`, Rust crate update). Git-sourced
  packages at that snapshot: 7 — for the current inventory, see
  [Git-sourced dependencies](../FORKS-AND-PINS.md#git-sourced-dependencies-server-build).
- **Go workspace removed:** `3a51dd6` deleted the empty root
  `go.mod`/`go.work`/`go.work.sum`; the `api` module builds standalone.
- **npm lockfile:** `admin-ui/package-lock.json` `packages` entries went
  265 → 187 (`29fec83`) → 182 (`f09b2be`, clipboard package replaced by the
  native API) → 176 (`cbacd9f`) → 190 (`1f627a8`, dependency update) →
  177 (`fda794a`, HEAD; dead webclient modules removed).
- **Dummy DB gone:** `de09a83` converted the four compile-time sqlx macros
  to runtime queries and `dd6bf40` removed the dummy-DB/`DATABASE_URL`
  build steps from CI and the Dockerfile; Rust check/test no longer need a
  compile-time database.

## Options considered

| Option | What it means | Benefits | Costs / risks (from the code above) |
| --- | --- | --- | --- |
| **A. Keep Rust + Go (status quo)** | Rust `hbbs`/`hbbr` + `hbb_common`; Go `apimain` + admin UI | Zero protocol risk: the rendezvous/relay wire format, key files, and peer DB stay exactly as upstream-compatible clients expect. Both sides already have working tests/fixtures for the seams (shared JWT fixture, server command transport tests). Optimization work (lockfile diet, feature gating) is demonstrably effective without a rewrite. | Two toolchains and two dependency ecosystems to keep current; hand-maintained cross-language contracts (JWT, key file, command socket, two DBs) remain permanent maintenance surface. |
| **B. Go-only** | Port `hbbs`/`hbbr` + server-used `hbb_common` to Go; one binary/toolchain with the API | Single language, single module, shared types for JWT/key/command handling; removes Cargo from the image and the git-dependency inventory. | Largest protocol risk: ~13k lines of Rust (protobuf rendezvous, framed streams, relay pairing/limiting, NAT test, WebSocket endpoints and frame/message-cap semantics, SQLite peer registry, Ed25519/SecretBox wire formats) must be reproduced byte-compatibly against released RustDesk clients or every client breaks. The `hbb_common` client-facing `websocket`/`webrtc` code is out of scope only because the server build gates it off — a Go port must not silently change that. |
| **C. Rust-only** | Port the Go API (admin API, native-client API, Client Builder) to Rust | Single toolchain on the side that already owns the protocol; could share `hbb_common` types directly. | Largest surface to reimplement: ~33k lines of production Go including OIDC/LDAP/MFA, GORM models over three database engines, audit/address-book services, and the GitHub Actions dispatch/polling/artifact pipeline — none of which exists in the Rust tree today. The admin UI's HTTP contract would have to be preserved or the UI ported too. |

## Effort estimate

**Order-of-magnitude planning ranges, not committed schedules.** These come
from the measured line counts above plus the known hidden complexity
(byte-compatible protocol, NAT/punch-hole behavior, crypto and wire formats,
rendezvous/relay semantics, and a multi-client regression matrix). Confidence
is **LOW** for every port: line counts are a proxy, and the PoC must measure
actual throughput before any decision. Assumptions common to the ranges:
engineers already familiar with this codebase; the existing Rust/Go test
fixtures and interop harness are available; no new product features during a
port; the RustDesk client (Rust) stays unchanged in every option.
The effort ranges include integration and multi-client regression
contingency beyond the raw line-rate basis; line count ÷ rate is a floor,
not the quoted range.

| Option | Effort (engineer-months) | Confidence | Basis |
| --- | --- | --- | --- |
| **A. Keep Rust + Go** | Near zero migration effort now; ongoing cost is two toolchains and two dependency ecosystems (qualitative, not sized here) | High for "no port needed" | No port; the cross-language maintenance cost is already part of normal operations. |
| **B. Go-only server** | **PoC 2–4**, then **production 12–24** | LOW | PoC covers the network core only (rendezvous, relay pairing, key handling, framed/WebSocket streams, command channel, peer DB, client interop). Production then reproduces ~13k Rust lines byte-compatibly (3.5k `server/` + ~9.6k upper-bound server-used `hbb_common`) at an assumed effective 1–2k lines/engineer-month including tests, plus roughly 3–6 engineer-months of multi-client/platform regression and deployment integration. Excludes client-side Rust, which stays. |
| **C. Rust-only server** | **Production 24–48** | LOW | ~33k Go production lines (32.7k measured) reimplemented in Rust at a similar assumed rate, including auth/MFA/LDAP/OIDC, GORM models and migrations across SQLite/MySQL/PostgreSQL, audit/address-book services, Client Builder/GitHub dispatch/polling and admin UI HTTP contracts. Largest surface and highest regression risk of the three. Excludes the Vue admin UI (~34k lines), unaffected unless the HTTP contract changes. |

These ranges are planning inputs only. None of them authorizes a port, and
they should be replaced by PoC measurements before any decision.

## Recommendation

Keep **Option A (Rust + Go)** now. The measured optimization work on this
branch shows the split's costs shrinking (lockfile 539 → 488 packages, root
Go workspace removed, npm lock 265 → 177, dummy-DB build steps removed)
without accepting protocol risk, and neither single-language option has a
cost profile that justifies a rewrite of the working, client-compatible core.

If the question is ever reopened, the first step must be a bounded
proof-of-concept port of the **network core only** (Option B's hard part),
before any decision: rendezvous + relay + key handling in Go, proven against
real clients. Suggested PoC scope and success criteria:

- Implement `hbbs` registration/punch-hole and `hbbr` relay pairing from
  `libs/hbb_common/protos/rendezvous.proto` (310 lines) with byte-compatible
  framing, and load an existing `/data/id_ed25519` pair (and generate a new
  one) exactly as `server/src/common.rs` does.
- Interoperate with an unmodified upstream RustDesk client: register,
  punch hole (direct and relayed), NAT-test listener behavior, and the
  WebSocket endpoints with the same message/frame caps.
- Reproduce the loopback text command channel (`check_cmd` semantics on
  `port - 1` / relay port) and the `db_v2.sqlite3` peer table schema so an
  existing data directory keeps working.
- Pass the existing interop fixtures that the Rust suite pins (e.g. the
  shared HS256 JWT fixture in `server/src/jwt.rs` / `api/lib/jwt/jwt_test.go`)
  from the Go side.
- Success = a stock client completes direct and relayed sessions against
  the PoC servers using a pre-existing keypair and peer database, with a
  written list of any protocol deviations found. Anything less is not
  evidence that a full port is safe.

**The PoC has not been executed.** It is a precondition for revisiting this
decision, not a step that has been taken.

## Conditions to revisit

- Sustained maintenance pain from the cross-language seams (JWT drift,
  command-channel breakage, dual dependency churn) that optimization no
  longer reduces, evidenced by concrete failures rather than preference.
- A completed network-core PoC meeting the success criteria above.
- A staffing/tooling change that makes one toolchain materially cheaper to
  operate (e.g. loss of Rust build capacity).
- Upstream RustDesk direction making the Rust core's compatibility advantage
  disappear.

## Explicit non-authorization

This ADR records a recommendation only. **No rewrite — Go-only, Rust-only, or
PoC-as-production — is authorized by this document**, and no option above
should be started on the basis of it. Any such work needs its own owner
decision superseding this ADR.
