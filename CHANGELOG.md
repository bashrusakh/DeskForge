# Changelog

Notable project changes. This is a project changelog, not a GitHub Release record.
There is no version or release date implied by these entries.

## 2026-12-12

### Deployment and images

- Added a root-level installer and Compose deployment for the published
  `ghcr.io/bashrusakh/deskforge` image. The install flow downloads Compose
  configuration and does not install Docker; deployment and migration limits are
  documented in [DEPLOYMENT.md](docs/DEPLOYMENT.md). First GHCR
  package-publication setup is recorded in the
  [main integration commit](https://github.com/bashrusakh/DeskForge/commit/299bd1efbba91d19cf00c9ec9f1b7591935824b3).
- Kept source builds separate from the published-image flow: the source Compose
  overlay builds and runs a local image without pulling or overwriting the
  published image. See [source build](docs/DEPLOYMENT.md#source-build) and the
  [main implementation commit](https://github.com/bashrusakh/DeskForge/commit/299bd1efbba91d19cf00c9ec9f1b7591935824b3).
- Updated the root README as a concise showcase and quick start, and
  distinguished published-image install from source builds in contributor
  commands ([main commit](https://github.com/bashrusakh/DeskForge/commit/c912d4e7704bd860d8e2dedb1acd34773d4737d0)).
- Published the native `linux/amd64` + `linux/arm64` public index from main;
  `latest` and `sha-8b7e4cdc91e5478dd1a513c5cb876b85cbf5b51e` resolved to the
  same anonymous index. An anonymous amd64 pull and isolated installer health
  check/admin HTTP 200 passed
  ([Actions run](https://github.com/bashrusakh/DeskForge/actions/runs/48946806699);
  [main workflow commit](https://github.com/bashrusakh/DeskForge/commit/8b7e4cdc91e5478dd1a513c5cb876b85cbf5b51e)).

## 2026-11-24

- Simplified project documentation and corrected historical records. The full
  earlier changelog—including detailed reviews, check commands, benchmarks,
  tracker provenance, and dated corrections—is preserved at the immutable
  [2026-12-12 baseline revision](https://github.com/bashrusakh/DeskForge/blob/8b7e4cdc91e5478dd1a513c5cb876b85cbf5b51e/CHANGELOG.md).
- PR #59's prior open/dirty status was historical: it merged on 2026-08-20 as
  `bfc2a4c`. Detailed workflow-guard evidence and its limits remain in the
  baseline archive; see [PLAN.md §2](PLAN.md#2-architecture) for the current
  evidence boundary.
- `libs/hbb_common` was re-pinned to the recorded `fae47e02` source plus the
  retained patch set. See [`UPSTREAM.md`](libs/hbb_common/UPSTREAM.md) for the
  canonical pin and patch record.

## 2026-10-13

- Added custom-client schema 284 provenance snapshots and schema 285 branding
  preflight. SQLite migration evidence is recorded in [PLAN.md §2](PLAN.md#2-architecture);
  MySQL/PostgreSQL migration and read/write coverage remain unverified.

## 2026-08-10

### Current-state reconciliation — 2026-08-10

- At this dated reconciliation, the published RustDesk client source/ref was
  1.4.8 and the published DeskForge API schema was 272. Windows alone was
  admitted by the production API capability gate; Linux/Android remained gated.
- `GOWORK=off go vet ./...` and `GOWORK=off go test ./...` were recorded passing
  on 2026-08-11. Redis integration tests and benchmarks were opt-in; no live
  Redis run was recorded. These are historical results, not current-state
  verification.

## 2026-06-28

- Removed the production image's dependency on the upstream
  `rustdesk/rustdesk-server-s6` image. The image now downloads pinned s6-overlay
  assets and builds `rustdesk-utils` from project source. This removes that one
  image dependency only; active third-party source dependencies remain.
  Rationale and the dated pin snapshot: [UPSTREAM_DEPENDENCY_REMOVAL.md](docs/UPSTREAM_DEPENDENCY_REMOVAL.md).

## 2026-06-22

- A batch of API, admin UI, server, and security fixes landed through PR #30.

## 2026-06-17

- Earlier security, API, server, and admin UI remediation rounds.
