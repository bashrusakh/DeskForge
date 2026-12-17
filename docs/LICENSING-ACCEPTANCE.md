# Licensing and resource governance acceptance

Program state of **DeskForge Licensing & Resource Governance v1.0**. It records
what was executed and what remains unverified; it does not replace the
deployment contract in [DEPLOYMENT.md](DEPLOYMENT.md) or the API contract in
[api/README.md](../api/README.md).

## Identity

| Item | Value | Where verified |
| --- | --- | --- |
| Program | DeskForge Licensing & Resource Governance v1.0 | Program name from the owner; there is no in-repo spec file |
| Baseline `main` | `c4c3604` (2026-12-16), the program baseline | Git |
| `origin/main` merge 1 | `c9fe74be` (2026-12-18): `origin/main` at `c08e1aaf` | Git (`c9fe74be` parents are `71a3f7f` and `c08e1aaf`) |
| `origin/main` merge 2 | `e3785203` (2026-12-18): `origin/main` at `84a421b7` | Git (`e3785203` parents are `146c4b46` and `84a421b7`) |
| Device Management v1.4 merge | `8dda232` (2026-12-17); DM tip `571065f` | Git (`8dda232^2` is `571065f`) |
| Shared library pin | `hbb_common` `fae47e0` | [libs/hbb_common/UPSTREAM.md](../libs/hbb_common/UPSTREAM.md) |
| Server version | `1.1.14` | `server/Cargo.toml` |
| API schema | `296` | `DatabaseVersion` in `api/cmd/apimain.go`, [API README](../api/README.md#secrets-and-schema) |
| Work branch | `feat/licensing-resource-governance` | `git branch --show-current` |
| Tip at the time of the final run | `74aafba7` plus the grouped review fixes (uncommitted at run time; committed and pushed with this document) | `git rev-parse HEAD`, `git status` |
| Pull request | [#493](https://github.com/bashrusakh/DeskForge/pull/493), open and explicitly not to be merged | Program owner |

The branch has an open pull request,
[#493](https://github.com/bashrusakh/DeskForge/pull/493), which is explicitly
not to be merged: the results below describe the tree of the final run - the
branch tip at `74aafba7` plus the grouped review fixes committed with this
document - not a published artifact or release.

## Evidence discipline

| Status | Meaning |
| --- | --- |
| **PASS** | An executed command in this environment exercised the claim and passed. The row names the test or command. |
| **PARTIAL** | Some sub-claims are executed and passing, others are only structural/synthetic or were not exercised. The row names both. |
| **NOT VERIFIED** | No executed evidence in this environment. The row gives the reason. |

Limits that apply to every row:

- **Debug build.** The load harness runs the unoptimized `cargo test` binaries.
  CPU and latency figures are pessimistic versus a release deployment; memory
  and descriptor figures are far less build-sensitive. No release-build run was made.
- **Machine-specific.** Load numbers come from this machine (8 vCPU, 31 GiB RAM,
  loopback) and are safety bounds, not hardware promises.
- **Branch-only.** Results are for the final-run tree (see Identity), not a
  published artifact or release.
- **No client matrix.** No real RustDesk client (stock or fork) was run against
  this build.
- **No MySQL/PostgreSQL servers.** `DESKFORGE_TEST_MYSQL_DSN` and
  `DESKFORGE_TEST_POSTGRES_DSN` were unset, so those migration subtests skipped.
- **Clippy unavailable locally.** The clippy component is not installed in this
  environment. CI runs `cargo clippy --all-targets` for `server/` without
  `-D warnings`, so clippy is non-gating until the warning baseline is cleaned.

## Runs performed (2026-12-18)

Final matrix on the final-run tree:

| Area | Command | Result |
| --- | --- | --- |
| Rust server | `cd server && SQLX_OFFLINE=true cargo fmt --check && SQLX_OFFLINE=true cargo test` | `fmt` clean; **199 lib + 102 hbbr + 2 CLI + 7 integration passed**, 0 failed |
| Load harness | `cd server && DESKFORGE_LOAD_TEST=1 cargo test --test load_limits -- --ignored --nocapture` | **8/8 scenarios, all pinned criteria passed** (127.19 s); p95 clean round trip 3.19 ms |
| Shared library | `cd libs/hbb_common && cargo test --lib` | **112 passed**, 0 failed |
| API | `cd api && GOWORK=off GOTOOLCHAIN=auto go vet ./... && GOWORK=off GOTOOLCHAIN=auto go test ./... -count=1` | `go vet` clean; **all 22 packages `ok`**, 0 failed |
| Admin UI | `cd admin-ui && npm install && npm run build` | Build succeeded |
| CI scripts | `node --test .github/scripts/classify-ci.test.mjs .github/scripts/release-tag.test.mjs` | **67 passed**, 0 failed |

The targeted runs behind individual acceptance rows were made earlier, before
the `origin/main` merges; the matrix above is the final post-fix run. Docker,
MySQL and PostgreSQL integration runs were not executed on the merged tree.
The known pre-existing flake `metrics_relay_counters_track_a_paired_session`
passed in this run (see [Open limitations](#open-limitations)).

The Go commands run with `GOWORK=off GOTOOLCHAIN=auto`: the installed
toolchain is Go 1.27.4 while `api/go.mod` requires 1.27.5, so
`GOTOOLCHAIN=auto` selects the required (already cached) toolchain outside the
workspace.

## Acceptance matrix

| ID | Criterion | Status | Evidence and remaining gap |
| --- | --- | --- | --- |
| L-A01 | Client compatibility | **PARTIAL** | No mandatory new client wire protocol: the `libs/hbb_common` pin (`fae47e0`) is unchanged, the relay grant is internal loopback IPC ([DEPLOYMENT.md](DEPLOYMENT.md#relay-admission-limits)), and the commercial members extend only the internal API-to-HBBS answer ([API README](../api/README.md#relay-grants)). The client-feature patch merged from `main` touches `libs/hbb_common` at that same pin but does not affect the relay-grant/admission wire contract or require a new client field. Not executed: the real-client matrix (stock + fork, anonymous/authenticated, P2P/relay/fallback, web/WS). |
| L-A02 | License/login/GUID/ACL independence | **PASS** | `TestACLAuthoritativeUnderProLicense` (a Pro license cannot grant access the ACL denies), `TestPolicyHandlerRelayContext` (an anonymous Free target is still admitted while a Pro license is active, and a Pro operator is admitted), `TestLDAPLoginEntryNotTariffGated` (login entry never gated), `TestDecideAdmissionMatrix`/`TestDecideAdmissionSessionRules` (GUID-keyed admission without license input). GUID independence is structural: the license is evaluated in the API and never in registration or peer-identity paths. |
| L-A03 | Server-side Free/Pro enforcement and lifecycle | **PASS** | `TestFeatureGatePolicyIsBounded` and `TestGatedRoutesRespectProfile` (each gated feature in the policy table probed through a representative route in the real route tree: rejected on Free, preserved with the profile off, restored by a Pro license; admin console, license management and login entry never gated; unauthenticated `/api/server-config` is an auth failure, never a license rejection), `TestFeatureGatePerFeature`, `TestRequireFeature*`, `TestLDAPProductAdministrationRequiresLDAPFeature` (LDAP administration gated, LDAP sign-in not), `TestDowngradeKeepsExistingRows` (data kept), `TestACLAuthoritativeUnderProLicense` (ACL kept), `TestLicenseLifecycle`, `TestLicenseRestartRecovery`, `TestLicenseRevocation`, `TestLicenseWatermarkBoundedAndResettable`, `TestCorruptStoredQuotasFailClosed`, `TestStatusReportsOverQuota`, `TestLicenseEndpointsAreAdminOnly`. |
| L-A04 | Relay quota correctness | **PARTIAL** | Proven: RAII scope counters at N and N+1 with release (`scope_cap_enforced_at_n_and_n_plus_one_and_released`, `scope_cap_rejects_the_second_pair_and_releases_at_relay_end`), the scope-entry bound (`the_scope_entry_bound_refuses_new_scopes_and_recovers`), and two-node aggregate enforcement in harness scenarios 7 (each node relays exactly its 3/2 share, over-share refused per node, aggregate never above the quota) and 8 (HBBS pushes each entry its own share). Not proven: counters are per HBBR process and reset on restart; the documented churn bound is the 30 s grant/parked-leg lifetime plus the scope-map bound; there is no accounting independent of the HBBS partition. |
| L-A05 | No bypass/direct HBBR/replay/spoofing | **PASS** | `an_ungranted_first_leg_is_closed_and_never_parked`, `a_wrong_or_expired_grant_is_closed`, `a_grant_expiring_between_the_legs_closes_both`, `grants_are_create_once_expire_and_stay_capped`, `a_repeated_push_does_not_extend_the_grant_and_a_cross_target_push_is_refused`, `relay_response_requires_a_live_authorized_attempt`, `relay_response_binds_the_sender_target_session_and_is_forced_and_consumed`, `a_punch_attempt_cannot_be_consumed_by_a_relay_response`, and Go `TestRelayGrantIsMirroredButNeverAdminSendable` (admin injection blocked). Documented local-trust boundary: grants travel over the loopback command port, HBBR cannot verify target/subject against the legs, and a split relay fails closed ([API README](../api/README.md#relay-grants)). |
| L-A06 | Anonymous Free budget | **PASS** | Rust `anonymous_scope_request_uses_the_configured_pool` and `anonymous_pairs_share_one_global_pool`; Go `TestRelayCommercialContextFree` and `TestPolicyHandlerRelayContext` (anonymous stays in the Free pool even while Pro is active). `RELAY_ANON_FREE_CHANNELS` is documented in [DEPLOYMENT.md](DEPLOYMENT.md#relay-admission-limits). |
| L-A07 | Fair share | **PARTIAL** | Unit tests prove the computation and hysteresis (`fair_share_without_pro_pairs_gives_free_the_whole_total`, `fair_share_reserves_pro_demand_within_the_share`, `fair_share_is_never_negative_and_never_reserves_above_the_total`, `fair_share_hysteresis_holds_small_changes`, `fair_share_applies_the_computed_value_to_the_free_pool`, `fair_share_held_reservation_is_reclamped_after_a_total_decrease`). Harness scenario 6 measured this run with four Free pairs and one Pro pair: Free aggregate 643 662 bit/s, Pro 1 029 807 bit/s, pool 524 288 bit/s, under loose machine-specific bounds. Not verified: real desktop/file-transfer quality at the 5 Mbit/s Free cap; no release build. |
| L-A08 | Flood/load bounds | **PASS** (with the limits above) | The harness run covers connection, pending and active caps, the registration flood (256 accepted / 64 refused, second flood wrote nothing), and clean-client latency under load (p95 **3.19 ms**, bound 500 ms) with FDs/RSS inside the pinned bounds. API request bounds: `TestRateLimitedRouteHierarchy` plus the service/middleware suites. Caveats: debug build, machine-specific numbers, harness not wired into CI. |
| L-A09 | Observability | **PASS** | Rust `metrics_is_one_json_line_with_the_documented_aggregate_fields`, `metrics_counters_track_admission_state`, `metrics_omits_unavailable_fields_instead_of_zeroing_them`, `metrics_command_parses_through_the_admin_cli`, `metrics_track_commercial_pairs_and_release_them`, `metrics_relay_counters_track_a_paired_session` (a known pre-existing flake; it passed in the final run - see [Open limitations](#open-limitations)), `limits_reports_the_commercial_configuration`; Go `service/metrics_test.go`, `TestAdminMetricsRouteWiring`, `TestAdminMetricsPrivilege`. The documents are aggregate-only ([DEPLOYMENT.md](DEPLOYMENT.md#server-metrics-admin-cli)): no peer id, IP, UUID, session id or payload. P2P never traverses HBBR, so relay counters cannot include it, and no payment/billing field or subsystem exists. |
| L-A10 | Upgrade/restart/rollback/multi-DB | **PARTIAL** | Proven on SQLite: startup migration (`TestLicenseTablesMigrateThroughStartupGate`), audit-column migration preserving rows (`TestAuditFileColumnsMigrateAndPreserveRows`), restart recovery (`TestLicenseRestartRecovery`), downgrade keeping rows. **NOT VERIFIED here:** MySQL/PostgreSQL (`TestDatabaseEnginesMigration` skipped without DSNs), rollback after a migration (no test, none executed; [DEPLOYMENT.md](DEPLOYMENT.md#updates-and-backups) requires restoring matching pre-upgrade data), and Docker image smoke (not rerun in this session). |

## Pre-implementation prerequisites

| Prerequisite | State | Evidence |
| --- | --- | --- |
| Pinned base SHA | **Done** | `c4c3604`, the baseline `main` above |
| Client contracts | **Documented, no fixed pin** | [FORKS-AND-PINS.md](FORKS-AND-PINS.md) names the client fork; this repository pins no client SHA. The shared library pin is `fae47e0`. |
| Load profile and capacity | **Done** | [`server/tests/load_limits.rs`](../server/tests/load_limits.rs) plus the measured run above |
| Numeric criteria | **Done** | Constants at the top of `load_limits.rs`, pinned before measurement and printed with their justification at the start of every run |

## Open limitations

- **Relay WebSocket transport bounds:** on framed TCP, HBBR bounds the first relay request to 128 KiB before decoding. A WebSocket connection is accepted with its transport limits instead (64 MiB message, 16 MiB frame, 30 s handshake), so its first relay request and the paired stream share those bounds; raw-mode relays keep raw framing. HBBS bounds its control WebSocket to `MAX_MESSAGE_KB` (default 64 KiB) per message and frame. See [DEPLOYMENT.md](DEPLOYMENT.md#relay-admission-limits).
- **Per-process relay counters:** scope counters, the anonymous pool and fair-share state live in one HBBR process and reset on restart; the channel share is enforced per node by the HBBS partition.
- **Quota accounting is process-local:** `quotaMu` serializes count-check-create within one API process, so a multi-process API can overshoot by one operation per process (comment in `api/service/license_entitlements.go`).
- **Single-process API license snapshot:** the evaluated snapshot is cached per API process and invalidated only by the process that imports, revokes, changes the profile or resets the clock; a multi-process API is not supported for commercial mode because another process keeps serving the old entitlements until it restarts ([DEPLOYMENT.md](DEPLOYMENT.md#commercial-licensing)).
- **Audit writes share the sensitive budget** with uploads, server commands and provider calls ([DEPLOYMENT.md](DEPLOYMENT.md#endpoint-class-rate-limits)).
- **Clock watermark limits:** it detects an honest clock rollback; it is not protection from a machine owner who controls the clock and files ([DEPLOYMENT.md](DEPLOYMENT.md#clock-rollback-and-its-limits)).
- **Harness RSS bounds are coarse:** they are retention-aware safety bounds, not proof of leak-freedom (constant comments in `load_limits.rs`).
- **Clippy is non-gating in CI:** it runs for `server/` without `-D warnings`, so warnings do not fail the job until the warning baseline is cleaned; the clippy component is also unavailable in this local environment.
- **Pre-existing metrics-relay test flake:** `metrics_relay_counters_track_a_paired_session` has been observed to fail intermittently independent of this work; it passed in the final run and is not evidence of a regression either way.
- **Batch address-book pre-check TOCTOU:** the batch create pre-checks the address-book quota before writing, but each row is inserted under its own quota lock; a concurrent writer can consume the remaining quota in between, so the batch can be partially created before a row is rejected (the pre-check is advisory, not atomic for the batch).
- **Grant-map eviction under one admitted client:** the relay grant map is capped (4096 entries) and evicts the entry closest to expiry; one admitted client pushing enough grants can evict other in-flight parked legs' grants, whose pairing then fails closed.
- **Same-uuid retry attribution:** grants and parked legs are keyed by the client-chosen relay uuid, so a retry reusing it cannot be distinguished from the original attempt: while the first grant is live, the retry's push is a no-op that keeps the first context, and a stale park sleeper is only generation-guarded. Counters and logs attribute both attempts to the same uuid (`server/src/relay_server.rs`).
- **L2 review findings N1-N4:** reported open by the program owner. The L2 review record is not part of this repository, so this document does not restate or re-verify them.
