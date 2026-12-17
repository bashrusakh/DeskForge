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
| `origin/main` merge | `c08e1aaf` (then `origin/main`) merged into this branch at `c9fe74be` (2026-12-18) | Git (`c9fe74be` parents are `71a3f7f` and `c08e1aaf`) |
| Device Management v1.4 merge | `8dda232`; DM tip `571065f` | Git (`8dda232^2` is `571065f`) |
| Shared library pin | `hbb_common` `fae47e0` | [libs/hbb_common/UPSTREAM.md](../libs/hbb_common/UPSTREAM.md) |
| Server version | `1.1.14` | `server/Cargo.toml` |
| API schema | `296` | `DatabaseVersion` in `api/cmd/apimain.go`, [API README](../api/README.md#secrets-and-schema) |
| Work branch | `feat/licensing-resource-governance` | `git branch --show-current` |
| Workspace state | `HEAD c9fe74be`, clean tree; pushed to `origin/feat/licensing-resource-governance` | `git status`, `git rev-parse @{u}` |
| Pull request | [#493](https://github.com/bashrusakh/DeskForge/pull/493), open and explicitly not to be merged | Program owner |

The branch is pushed and has an open pull request,
[#493](https://github.com/bashrusakh/DeskForge/pull/493), which is explicitly
not to be merged: the results below describe the branch state at `c9fe74be`,
not a published artifact.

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
- **Branch-only.** Results are for the branch tip `c9fe74be` (clean tree), not a
  published artifact or release.
- **No client matrix.** No real RustDesk client (stock or fork) was run against
  this build.
- **No MySQL/PostgreSQL servers.** `DESKFORGE_TEST_MYSQL_DSN` and
  `DESKFORGE_TEST_POSTGRES_DSN` were unset, so those migration subtests skipped.
- **No clippy.** The clippy component is not installed in this environment.

## Runs performed (2026-12-18)

| Area | Command | Result |
| --- | --- | --- |
| Rust unit suite | `cd server && cargo test --lib` | **183 passed**, 0 failed (12.37 s) |
| Load harness | `cd server && DESKFORGE_LOAD_TEST=1 cargo test --test load_limits -- --ignored --nocapture` | **8/8 scenarios, all pinned criteria passed** (130.02 s) |
| API core | `cd api && GOTOOLCHAIN=go1.27.5 go test -count=1 ./service/ ./internalcmd/ ./config/ ./http/middleware/` | All packages `ok` |
| API routes/controllers | `cd api && GOTOOLCHAIN=go1.27.5 go test -count=1 ./http/router/ ./http/controller/admin/` | Both packages `ok` |
| Migrations | `cd api && GOTOOLCHAIN=go1.27.5 go test -count=1 ./cmd/ -run 'TestLicenseTablesMigrateThroughStartupGate\|TestAuditFileColumnsMigrateAndPreserveRows\|TestDatabaseEngines'` | SQLite tests pass; MySQL/PostgreSQL subtests **skipped** (no DSNs) |

The table records the targeted runs behind the acceptance rows, made before the
`origin/main` merge. The final post-merge matrix was re-run on `c9fe74be`
(2026-12-18): server **197 lib + 92 hbbr + 2 CLI + 7 integration** tests,
`hbb_common` **112** tests, `go vet` and `go test` across all API packages, and
the admin-ui build. Docker, MySQL and PostgreSQL integration runs were not
executed on the merged tree.

The Go commands need `GOTOOLCHAIN=go1.27.5` here: `go.work` requires Go 1.27.5
while the system toolchain is 1.27.4, and the newer toolchain is already in the
module cache.

## Acceptance matrix

| ID | Criterion | Status | Evidence and remaining gap |
| --- | --- | --- | --- |
| L-A01 | Client compatibility | **PARTIAL** | No mandatory new client wire protocol: the `libs/hbb_common` pin (`fae47e0`) is unchanged, the relay grant is internal loopback IPC ([DEPLOYMENT.md](DEPLOYMENT.md#relay-admission-limits)), and the commercial members extend only the internal API-to-HBBS answer ([API README](../api/README.md#relay-grants)). The client-feature patch merged from `main` touches `libs/hbb_common` at that same pin but does not affect the relay-grant/admission wire contract or require a new client field. Not executed: the real-client matrix (stock + fork, anonymous/authenticated, P2P/relay/fallback, web/WS). |
| L-A02 | License/login/GUID/ACL independence | **PASS** | `TestACLAuthoritativeUnderProLicense` (a Pro license cannot grant access the ACL denies), `TestPolicyHandlerRelayContext` (an anonymous Free target is still admitted while a Pro license is active, and a Pro operator is admitted), `TestLDAPLoginEntryNotTariffGated` (login entry never gated), `TestDecideAdmissionMatrix`/`TestDecideAdmissionSessionRules` (GUID-keyed admission without license input). GUID independence is structural: the license is evaluated in the API and never in registration or peer-identity paths. |
| L-A03 | Server-side Free/Pro enforcement and lifecycle | **PASS** | `TestFeatureGatePolicyIsBounded` and `TestGatedRoutesRespectProfile` (each gated feature in the policy table probed through a representative route in the real route tree: rejected on Free, preserved with the profile off, restored by a Pro license; admin console, license management and login entry never gated), `TestFeatureGatePerFeature`, `TestRequireFeature*`, `TestDowngradeKeepsExistingRows` (data kept), `TestACLAuthoritativeUnderProLicense` (ACL kept), `TestLicenseLifecycle`, `TestLicenseRestartRecovery`, `TestLicenseRevocation`, `TestLicenseWatermarkBoundedAndResettable`, `TestStatusReportsOverQuota`, `TestLicenseEndpointsAreAdminOnly`. |
| L-A04 | Relay quota correctness | **PARTIAL** | Proven: RAII scope counters at N and N+1 with release (`scope_cap_enforced_at_n_and_n_plus_one_and_released`, `scope_cap_rejects_the_second_pair_and_releases_at_relay_end`), the scope-entry bound (`the_scope_entry_bound_refuses_new_scopes_and_recovers`), and two-node aggregate enforcement in harness scenarios 7 (each node relays exactly its 3/2 share, over-share refused per node, aggregate never above the quota) and 8 (HBBS pushes each entry its own share). Not proven: counters are per HBBR process and reset on restart; the documented churn bound is the 30 s grant/parked-leg lifetime plus the scope-map bound; there is no accounting independent of the HBBS partition. |
| L-A05 | No bypass/direct HBBR/replay/spoofing | **PASS** | `an_ungranted_first_leg_is_closed_and_never_parked`, `a_wrong_or_expired_grant_is_closed`, `a_grant_expiring_between_the_legs_closes_both`, `grants_are_create_once_expire_and_stay_capped`, `a_repeated_push_does_not_extend_the_grant_and_a_cross_target_push_is_refused`, `relay_response_requires_a_live_authorized_attempt`, `relay_response_binds_the_sender_target_session_and_is_forced_and_consumed`, `a_punch_attempt_cannot_be_consumed_by_a_relay_response`, and Go `TestRelayGrantIsMirroredButNeverAdminSendable` (admin injection blocked). Documented local-trust boundary: grants travel over the loopback command port, HBBR cannot verify target/subject against the legs, and a split relay fails closed ([API README](../api/README.md#relay-grants)). |
| L-A06 | Anonymous Free budget | **PASS** | Rust `anonymous_scope_request_uses_the_configured_pool` and `anonymous_pairs_share_one_global_pool`; Go `TestRelayCommercialContextFree` and `TestPolicyHandlerRelayContext` (anonymous stays in the Free pool even while Pro is active). `RELAY_ANON_FREE_CHANNELS` is documented in [DEPLOYMENT.md](DEPLOYMENT.md#relay-admission-limits). |
| L-A07 | Fair share | **PARTIAL** | Unit tests prove the computation and hysteresis (`fair_share_without_pro_pairs_gives_free_the_whole_total`, `fair_share_reserves_pro_demand_within_the_share`, `fair_share_is_never_negative_and_never_reserves_above_the_total`, `fair_share_hysteresis_holds_small_changes`, `fair_share_applies_the_computed_value_to_the_free_pool`). Harness scenario 6 measured this run: Free 389 916 bit/s, Pro 780 788 bit/s, pool 524 288 bit/s, under loose machine-specific bounds. Not verified: real desktop/file-transfer quality at the 5 Mbit/s Free cap; no release build. |
| L-A08 | Flood/load bounds | **PASS** (with the limits above) | The harness run covers connection, pending and active caps, the registration flood (256 accepted / 64 refused, second flood wrote nothing), and clean-client latency under load (p95 **3.97 ms**, bound 500 ms) with FDs/RSS inside the pinned bounds. API request bounds: `TestRateLimitedRouteHierarchy` plus the service/middleware suites. Caveats: debug build, machine-specific numbers, harness not wired into CI. |
| L-A09 | Observability | **PASS** | Rust `metrics_is_one_json_line_with_the_documented_aggregate_fields`, `metrics_counters_track_admission_state`, `metrics_omits_unavailable_fields_instead_of_zeroing_them`, `metrics_command_parses_through_the_admin_cli`, `metrics_track_commercial_pairs_and_release_them`, `metrics_relay_counters_track_a_paired_session`, `limits_reports_the_commercial_configuration`; Go `service/metrics_test.go`, `TestAdminMetricsRouteWiring`, `TestAdminMetricsPrivilege`. The documents are aggregate-only ([DEPLOYMENT.md](DEPLOYMENT.md#server-metrics-admin-cli)): no peer id, IP, UUID, session id or payload. P2P never traverses HBBR, so relay counters cannot include it, and no payment/billing field or subsystem exists. |
| L-A10 | Upgrade/restart/rollback/multi-DB | **PARTIAL** | Proven on SQLite: startup migration (`TestLicenseTablesMigrateThroughStartupGate`), audit-column migration preserving rows (`TestAuditFileColumnsMigrateAndPreserveRows`), restart recovery (`TestLicenseRestartRecovery`), downgrade keeping rows. **NOT VERIFIED here:** MySQL/PostgreSQL (`TestDatabaseEnginesMigration` skipped without DSNs), rollback after a migration (no test, none executed; [DEPLOYMENT.md](DEPLOYMENT.md#updates-and-backups) requires restoring matching pre-upgrade data), and Docker image smoke (not rerun in this session). |

## Pre-implementation prerequisites

| Prerequisite | State | Evidence |
| --- | --- | --- |
| Pinned base SHA | **Done** | `c4c3604`, the baseline `main` above |
| Client contracts | **Documented, no fixed pin** | [FORKS-AND-PINS.md](FORKS-AND-PINS.md) names the client fork; this repository pins no client SHA. The shared library pin is `fae47e0`. |
| Load profile and capacity | **Done** | [`server/tests/load_limits.rs`](../server/tests/load_limits.rs) plus the measured run above |
| Numeric criteria | **Done** | Constants at the top of `load_limits.rs`, pinned before measurement and printed with their justification at the start of every run |

## Open limitations

- **Relay WebSocket bounds:** HBBR bounds the first relay message (1 MiB) but accepts the paired WebSocket stream with tungstenite defaults (64 MiB message, 16 MiB frame); only HBBS configures explicit WS bounds (`server/src/rendezvous_server.rs`). See [DEPLOYMENT.md](DEPLOYMENT.md#relay-admission-limits).
- **Per-process relay counters:** scope counters, the anonymous pool and fair-share state live in one HBBR process and reset on restart; the channel share is enforced per node by the HBBS partition.
- **Quota accounting is process-local:** `quotaMu` serializes count-check-create within one API process, so a multi-process API can overshoot by one operation per process (comment in `api/service/license_entitlements.go`).
- **Audit writes share the sensitive budget** with uploads, server commands and provider calls ([DEPLOYMENT.md](DEPLOYMENT.md#endpoint-class-rate-limits)).
- **Clock watermark limits:** it detects an honest clock rollback; it is not protection from a machine owner who controls the clock and files ([DEPLOYMENT.md](DEPLOYMENT.md#clock-rollback-and-its-limits)).
- **Harness RSS bounds are coarse:** they are retention-aware safety bounds, not proof of leak-freedom (constant comments in `load_limits.rs`).
- **Clippy not run locally:** the clippy component is unavailable in this environment.
- **L2 review findings N1-N4:** reported open by the program owner. The L2 review record is not part of this repository, so this document does not restate or re-verify them.
