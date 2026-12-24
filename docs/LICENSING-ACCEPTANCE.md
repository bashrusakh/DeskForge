# Licensing and resource governance acceptance

Program state of **DeskForge Licensing & Resource Governance v1.0**. It records
what was executed and what remains unverified; it does not replace the
deployment contract in [DEPLOYMENT.md](DEPLOYMENT.md) or the API contract in
[api/README.md](../api/README.md).

## Identity

| Item | Value | Where verified |
| --- | --- | --- |
| Program | DeskForge Licensing & Resource Governance v1.0 | Program name from the owner; there is no in-repo spec file |
| Baseline `main` | `848b1888` (2026-12-21), the `main` commit this rebuilt branch was cut from; `8b557d48` was merged into it at `e56732cf`, and `origin/main` has since moved to `05d79fb6` | Git (`git merge-base 848b1888 HEAD`, `git rev-parse e56732cf^2`, `git rev-parse origin/main`) |
| Shared library pin | `hbb_common` `fae47e0` | [libs/hbb_common/UPSTREAM.md](../libs/hbb_common/UPSTREAM.md) |
| Server version | `1.1.14` | `server/Cargo.toml` |
| API schema | `307` | `DatabaseVersion` in `api/cmd/apimain.go`, [API README](../api/README.md#secrets-and-schema) |
| Work branch | `feat/licensing-resource-governance-v2` | `git branch --show-current` |
| Tip verified by the final matrix | `934a8d16` (this document is committed on top of it) | `git rev-parse HEAD`, `git status` |
| Pull request | [#637](https://github.com/bashrusakh/DeskForge/pull/637) | Program owner |

This is the rebuilt line on current `main`: it supersedes the old
`feat/licensing-resource-governance` branch and its pull request
[#493](https://github.com/bashrusakh/DeskForge/pull/493), which is closed and was
not merged. The old branch stays as reference; the acceptance statuses below
were re-validated against the current tree and the final matrix recorded under
[Runs performed](#runs-performed-2026-12-21).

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
  loopback) or the GitHub `ubuntu-26.04` runner and are safety bounds, not
  hardware promises.
- **Branch-only.** Results are for the final-run tree (see Identity), not a
  published artifact or release.
- **No client matrix.** No real RustDesk client (stock or fork) was run against
  this build.
- **No MySQL/PostgreSQL servers.** `DESKFORGE_TEST_MYSQL_DSN` and
  `DESKFORGE_TEST_POSTGRES_DSN` were unset, so those migration subtests skipped.
- **Clippy unavailable locally.** The clippy component is not installed in this
  environment. CI runs `cargo clippy --all-targets` for `server/` without
  `-D warnings`, so clippy is non-gating until the warning baseline is cleaned.

## Runs performed (2026-12-21)

Final matrix on the rebuilt v2 tree (`934a8d16`, after the last `main` merge):

| Area | Command | Result |
| --- | --- | --- |
| Rust server | `cd server && SQLX_OFFLINE=true cargo fmt --check && SQLX_OFFLINE=true cargo test` | `fmt` clean; **338 lib + 128 hbbr + 2 CLI + 7 libsodium-compat integration + 1 WS-only smoke passed**, 0 failed (1 lib test and the load harness ignored) |
| Shared library | `cd libs/hbb_common && cargo test --lib` | **116 passed**, 0 failed |
| API | `cd api && GOWORK=off GOTOOLCHAIN=auto go vet ./... && GOWORK=off GOTOOLCHAIN=auto go test ./... -count=1` | `go vet` clean; **all 22 packages `ok`**, 0 failed |
| Admin UI | `cd admin-ui && bun install --frozen-lockfile --ignore-scripts && bun run build` | Bun `1.5.0` (the `.bun-version` pin): install reported no changes; build succeeded |
| Projection benchmark | `cd api && go test ./service -run '^$' -bench BenchmarkPeerProjection10k -benchtime 1x -count 5` (also run by [capacity-metrics.yml](../.github/workflows/capacity-metrics.yml)) | **10 024 -> 44 queries/op**, measured locally and on GH: the batched projection replaces the per-page query storm |
| Capacity harness | [capacity-metrics.yml](../.github/workflows/capacity-metrics.yml) `rust-load` job, 5 runs | **5/5 GH runs on v2 fail the RSS-retention criteria**, the same ones the baseline failed: RSS after a cycle and growth between identical cycles exceed the allocator-retention-aware bounds. FD, counters and p95 stayed within their bounds. The job records criterion failures without failing itself, so this is **not a pass**. |

The targeted runs behind individual acceptance rows were made on the earlier
line; the matrix above is the final run of the rebuilt v2 tree, and this
document re-checks every cited test name against the current tree. Docker,
MySQL and PostgreSQL integration runs were not executed on the rebuilt tree.
The capacity-harness RSS-retention failure applies to every harness-derived
number quoted in the matrix below.

The Go commands run with `GOWORK=off GOTOOLCHAIN=auto`: the installed
toolchain is Go 1.27.4 while `api/go.mod` requires 1.27.5, so
`GOTOOLCHAIN=auto` selects the required (already cached) toolchain outside the
workspace.

## Acceptance matrix

| ID | Criterion | Status | Evidence and remaining gap |
| --- | --- | --- | --- |
| L-A01 | Client compatibility | **PARTIAL** | No mandatory new client wire protocol: the `libs/hbb_common` pin (`fae47e0`) is unchanged, the relay grant is internal loopback IPC ([DEPLOYMENT.md](DEPLOYMENT.md#relay-configuration)), and the commercial members extend only the internal API-to-HBBS answer ([API README](../api/README.md#relay-grants)). The client-feature patch merged from `main` touches `libs/hbb_common` at that same pin but does not affect the relay-grant/admission wire contract or require a new client field. Not executed: the real-client matrix (stock + fork, anonymous/authenticated, P2P/relay/fallback, web/WS). |
| L-A02 | License/login/GUID/ACL independence | **PASS** | `TestACLAuthoritativeUnderProLicense` (a Pro license cannot grant access the ACL denies), `TestPolicyHandlerRelayContext` (an anonymous Free target is still admitted while a Pro license is active, and a Pro operator is admitted), `TestLDAPLoginEntryNotTariffGated` (login entry never gated), `TestDecideAdmissionMatrix`/`TestDecideAdmissionSessionRules` (GUID-keyed admission without license input). GUID independence is structural: the license is evaluated in the API and never in registration or peer-identity paths. |
| L-A03 | Server-side Free/Pro enforcement and lifecycle | **PARTIAL** | `TestFeatureGatePolicyIsBounded` and `TestGatedRoutesRespectProfile` (each gated feature in the policy table probed through a representative route in the real route tree: rejected on Free, preserved with the profile off, restored by a Pro license; admin console, license management and login entry never gated; unauthenticated `/api/server-config` is an auth failure, never a license rejection), `TestFeatureGatePerFeature`, `TestRequireFeature*`, `TestDowngradeKeepsExistingRows` (data kept), `TestACLAuthoritativeUnderProLicense` (ACL kept), `TestLicenseLifecycle`, `TestLicenseRestartRecovery`, `TestLicenseRevocation`, `TestLicenseClockRollback` (rollback detection, skew tolerance, grace clamp and catch-up; the current equivalent of the former watermark test), `TestUnknownProfileAppliesFreeQuotas` (a corrupted persisted profile applies Free quotas and rejects N+1; the current equivalent of the former corrupt-quota test), `TestStatusReportsOverQuota`, `TestLicenseEndpointsAreAdminOnly`. Not exercised: LDAP administration gating - the former `TestLDAPProductAdministrationRequiresLDAPFeature` no longer exists and no current test probes `ldapAdministrationEnabled`; LDAP sign-in itself is still proven ungated by `TestLDAPLoginEntryNotTariffGated`. |
| L-A04 | Relay quota correctness | **PARTIAL** | Proven: RAII scope counters at N and N+1 with release (`scope_cap_enforced_at_n_and_n_plus_one_and_released`), the scope-entry bound (`the_scope_entry_bound_refuses_new_scopes_and_recovers`), and two-node aggregate enforcement in harness scenarios 7 (each node relays exactly its 3/2 share, over-share refused per node, aggregate never above the quota) and 8 (HBBS pushes each entry its own share), as recorded by an earlier v2 harness run. The former `scope_cap_rejects_the_second_pair_and_releases_at_relay_end` is no longer in the tree; the N/N+1 test covers cap and release. Not proven: counters are per HBBR process and reset on restart; the documented churn bound is the 30 s grant/parked-leg lifetime plus the scope-map bound; there is no accounting independent of the HBBS partition. |
| L-A05 | No bypass/direct HBBR/replay/spoofing | **PARTIAL** | Relay-response replay/spoofing: `relay_response_requires_a_live_authorized_attempt`, `relay_response_binds_the_sender_target_session_and_is_forced_and_consumed`, `admission_attempts_are_route_bound_expire_consume_and_stay_bounded` (a punch attempt never satisfies a relay reply, a match is consumed once, mismatched uuid/target/sender are refused, expired attempts are purged). Punch-initiated path: `a_punch_attempt_authorizes_one_punch_initiated_relay_response` (the current equivalent of the removed `a_punch_attempt_cannot_be_consumed_by_a_relay_response`: one punch attempt authorizes exactly one relay response, a repeat mints no second grant and forwards nothing), `a_denied_punch_initiated_relay_answers_a_generic_failure`, `a_local_attempt_authorizes_a_punch_initiated_relay_response`, `a_failed_punch_relay_admission_leaves_the_attempt_reusable`, `a_failed_forward_leaves_the_punch_attempt_reusable`, `a_re_registered_target_does_not_inherit_a_punch_relay_attempt`. Grant lifecycle: `a_waiting_leg_wakes_on_a_grant_push_and_times_out_without_one`, `a_first_relay_leg_pairs_when_its_grant_arrives_shortly_after`, `a_first_relay_leg_without_a_grant_closes_after_the_wait`, `relay_grant_is_pushed_before_the_request_is_forwarded`, `a_failed_grant_push_refuses_the_relay_request`, `the_scope_entry_bound_refuses_new_scopes_and_recovers`, `active_cap_rejection_leaves_the_parked_leg_and_grant_usable`, `scope_cap_rejection_leaves_the_parked_leg_and_grant_usable`, and Go `TestRelayGrantIsMirroredButNeverAdminSendable` (admin injection blocked). Remaining gap: the former wrong/expired-grant, create-once-expire-capped and repeated-push/cross-target unit tests were removed with the upstream punch-path restoration; the current suite covers attempt expiry/consume and single-use grants, but not every former negative. Documented local-trust boundary: grants travel over the loopback command port, HBBR cannot verify target/subject against the legs, and a split relay fails closed ([API README](../api/README.md#relay-grants)). |
| L-A06 | Anonymous Free budget | **PASS** | Rust `anonymous_scope_request_uses_the_configured_pool` and `anonymous_pairs_share_one_global_pool`; Go `TestRelayCommercialContextFree` and `TestPolicyHandlerRelayContext` (anonymous stays in the Free pool even while Pro is active). `RELAY_ANON_FREE_CHANNELS` is documented in [DEPLOYMENT.md](DEPLOYMENT.md#commercial-relay-context). |
| L-A07 | Fair share | **PARTIAL** | Unit tests prove the computation and hysteresis (`fair_share_without_pro_pairs_gives_free_the_whole_total`, `fair_share_reserves_pro_demand_within_the_share`, `fair_share_is_never_negative_and_never_reserves_above_the_total`, `fair_share_hysteresis_holds_small_changes`, `fair_share_applies_the_computed_value_to_the_free_pool`, `fair_share_held_reservation_is_reclamped_after_a_total_decrease`). An earlier v2 harness run measured scenario 6 with four Free pairs and one Pro pair: Free aggregate 642 672 bit/s, Pro 1 019 790 bit/s, pool 524 288 bit/s, under loose machine-specific bounds (harness RSS caveat above). Not verified: real desktop/file-transfer quality at the 5 Mbit/s Free cap; no release build. |
| L-A08 | Flood/load bounds | **PARTIAL** | Connection, pending and active caps, per-IP release and reservations: `connection_cap_enforced_at_n_and_n_plus_one`, `pending_cap_enforced_at_n_and_n_plus_one`, `active_cap_enforced_at_n_and_n_plus_one`, `per_ip_cap_enforced_and_released`, `ip_reservation_transfer_never_double_counts`, `reservations_release_when_a_connection_task_ends`; registration flood and queue bounds: `registration_overload_is_bounded_and_answered_immediately`, `tcp_registration_overload_is_bounded_and_answered_immediately`, `bounded_control_queue_drops_instead_of_growing`; API request bounds: `TestRateLimitedRouteHierarchy` plus the service/middleware suites. On GH the capacity harness kept FD, counters and p95 within their pinned bounds, but 5/5 runs failed the RSS-retention criteria (allocator retention - see [Runs performed](#runs-performed-2026-12-21)); the p95 3.76 ms from the earlier v2 local debug run is not a current pass of the RSS bound. Caveats: debug build, machine-specific numbers, harness not wired into CI as a gate. |
| L-A09 | Observability | **PARTIAL** | Rust `metrics_and_limits_commands_report_aggregates` (HBBR and HBBS: one JSON line, documented aggregate fields, `limits` output, no peer id/IP/UUID), `metrics_track_commercial_pairs_and_release_them` (relay scope pair counters), `counters_return_to_zero`; Go `service/metrics_test.go` (JSON, Prometheus, availability, escaping, size bounds), `TestAdminMetricsEndpoint` (wiring: unauthenticated and non-admin refused, admin JSON and Prometheus, unknown format rejected, unavailable servers reported instead of zeroed - the current equivalent of the former wiring and privilege tests). The documents are aggregate-only ([DEPLOYMENT.md](DEPLOYMENT.md#server-metrics-admin-cli)): no peer id, IP, UUID, session id or payload. P2P never traverses HBBR, so relay counters cannot include it, and no payment/billing field or subsystem exists. Remaining gap: the former relay paired-session counter test was removed upstream (see [Open limitations](#open-limitations)); no current test asserts relay session counters. |
| L-A10 | Upgrade/restart/rollback/multi-DB | **PARTIAL** | Proven on SQLite: startup migration (`TestLicenseTablesMigrateThroughStartupGate`), audit-column migration preserving rows (`TestAuditFileColumnsMigrateAndPreserveRows`), restart recovery (`TestLicenseRestartRecovery`), downgrade keeping rows (`TestDowngradeKeepsExistingRows`). **NOT VERIFIED here:** MySQL/PostgreSQL (the cited `TestDatabaseEnginesMigration` no longer exists; other suites have engine subtests, but the license migration is exercised only on SQLite here), rollback after a migration (no test, none executed; [DEPLOYMENT.md](DEPLOYMENT.md#updates-and-backups) requires restoring matching pre-upgrade data), and Docker image smoke (not rerun in this session). |

## Pre-implementation prerequisites

| Prerequisite | State | Evidence |
| --- | --- | --- |
| Pinned base SHA | **Done** | `848b1888`, the baseline `main` above |
| Client contracts | **Documented, no fixed pin** | [FORKS-AND-PINS.md](FORKS-AND-PINS.md) names the client fork; this repository pins no client SHA. The shared library pin is `fae47e0`. |
| Load profile and capacity | **Done (harness); RSS retention not passing** | [`server/tests/load_limits.rs`](../server/tests/load_limits.rs) plus the GH capacity runs above (5/5 fail the RSS-retention criteria) |
| Numeric criteria | **Done** | Constants at the top of `load_limits.rs`, pinned before measurement and printed with their justification at the start of every run |

## Open limitations

- **Relay WebSocket transport bounds:** on framed TCP, HBBR bounds the first relay request to 128 KiB before decoding. A WebSocket connection is accepted with its transport limits instead (64 MiB message, 16 MiB frame, 30 s handshake), so its first relay request and the paired stream share those bounds; raw-mode relays keep raw framing. HBBS bounds its control WebSocket to `MAX_MESSAGE_KB` (default 64 KiB) per message and frame. See [DEPLOYMENT.md](DEPLOYMENT.md#message-and-relay-limits).
- **Per-process relay counters:** scope counters, the anonymous pool and fair-share state live in one HBBR process and reset on restart; the channel share is enforced per node by the HBBS partition.
- **Quota accounting is process-local:** `quotaMu` serializes count-check-create within one API process, so a multi-process API can overshoot by one operation per process (comment in `api/service/license_entitlements.go`).
- **Single-process API license snapshot:** the evaluated snapshot is cached per API process and invalidated only by the process that imports, revokes, changes the profile or resets the clock; a multi-process API is not supported for commercial mode because another process keeps serving the old entitlements until it restarts ([DEPLOYMENT.md](DEPLOYMENT.md#commercial-licensing)).
- **Audit writes share the sensitive budget** with uploads, server commands and provider calls ([DEPLOYMENT.md](DEPLOYMENT.md#endpoint-class-rate-limits)).
- **Clock watermark limits:** it detects an honest clock rollback; it is not protection from a machine owner who controls the clock and files ([DEPLOYMENT.md](DEPLOYMENT.md#clock-rollback-and-its-limits)).
- **Harness RSS bounds are coarse:** they are retention-aware safety bounds, not proof of leak-freedom (constant comments in `load_limits.rs`). The v2 GH runs fail the RSS-retention criteria while FD, counters and p95 stay bounded, which is consistent with allocator retention but is not a pass.
- **Relay paired-session counter test removed:** the former `metrics_relay_counters_track_a_paired_session` (a known flake) no longer exists after the upstream punch-path restoration; current metrics tests assert aggregate fields and commercial scope counters, not a paired relay session.
- **Clippy is non-gating in CI:** it runs for `server/` without `-D warnings`, so warnings do not fail the job until the warning baseline is cleaned; the clippy component is also unavailable in this local environment.
- **Batch address-book pre-check TOCTOU:** the batch create pre-checks the address-book quota before writing, but each row is inserted under its own quota lock; a concurrent writer can consume the remaining quota in between, so the batch can be partially created before a row is rejected (the pre-check is advisory, not atomic for the batch).
- **Grant-map eviction under one admitted client:** the relay grant map is capped (4096 entries) and evicts the entry closest to expiry; one admitted client pushing enough grants can evict other in-flight parked legs' grants, whose pairing then fails closed.
- **Same-uuid retry attribution:** grants and parked legs are keyed by the client-chosen relay uuid, so a retry reusing it cannot be distinguished from the original attempt: while the first grant is live, the retry's push is a no-op that keeps the first context, and a stale park sleeper is only generation-guarded. Counters and logs attribute both attempts to the same uuid (`server/src/relay_server.rs`).
- **L2 review findings N1-N4:** reported open by the program owner. The L2 review record is not part of this repository, so this document does not restate or re-verify them.
