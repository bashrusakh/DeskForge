# Organization portal stage 6 evidence (issue #123)

Verification and visual acceptance evidence for the organization portal
hardening stage: delegated roles/permissions, organization-administrator MFA,
organization lifecycle management and guarded delete, registration policy,
license expiry, concurrency, benchmark, product-archive restore drill and the
stage-6 Admin UI.

## Tested revisions and environment

- **Feature base:** `5360b95562c4edc4d3a1c4bd73e1e019305ed575` (`origin/main`,
  stage 5 merged, schema 314).
- **Implementation commits:** `fa0fa066` and `5d952aac` (6A roles/permissions),
  `d9381dfc` (6B MFA/registration), `1632f72c` (6C hard delete), `bbaa30e2`,
  `d9e8ac13`, `53f2ab92`, `4f3dbae8` (6D Admin UI), `18c22651`, `fad1d44d`,
  `8fdf5651` (6E benchmark/tests/drill), `18aa8801` (browser scenarios) and
  `57108440` (visual matrix test scripts; this evidence/documentation commit
  follows).
- **Admin UI build tested:** `/tmp/opencode/wt-123-stage6/admin-ui/dist`, built
  from the UI source at `18aa8801` (UI source is unchanged at `57108440`; that
  commit changes visual test scripts only). **Visual report head:** `18aa8801`;
  **base dist:** `/tmp/opencode/stage6-base-src/admin-ui/dist`, built from
  `5360b955`.
- **Visual report:** `/tmp/opencode/stage6-visual/org/report.json` and
  `geometry.json`; browser run log: `/tmp/opencode/stage6-admin-ui-browser.log`.
- **Environment:** Linux amd64, `TZ=UTC`, bundled Chromium via Playwright 1.66,
  mock API only. The full browser/visual run used
  `TZ=UTC DESKFORGE_VISUAL_BASE_DIST=/tmp/opencode/stage6-base-src/admin-ui/dist bash tests/admin_ui_browser.sh`
  and exited 0 with 657 `PASS` lines and 0 `FAIL`.
- **Final verification:** package runs were made at the commits above. Full
  SQLite and cross-engine/CI verification on the final PR HEAD is run
  separately by the tester/CI pipeline.

## Mock/live scope

**Mock only for Admin UI:** built Admin UI against Playwright route
interception (`OrgMockAPI` and existing fixtures); no live Go/Rust API, HBBS or
HBBR. Go evidence below is live execution against temp SQLite and disposable
MySQL/PostgreSQL containers (synthetic data only). No secrets, production
tokens, private keys or passwords appear in this directory.

## Admin UI results

- **Unit tests:** `cd admin-ui && bun test --isolate --parallel --timeout 120000 tests/*.test.mjs`
  — **625 pass**, 0 fail, 82 files (current code).
- **Browser/visual suite:** `TZ=UTC DESKFORGE_VISUAL_BASE_DIST=... bash tests/admin_ui_browser.sh`
  — exit 0, 657 PASS lines. Its scripts include `admin_ui_browser.py` (all
  checks), `admin_ui_org_browser.py` (28 organization scenarios), Swagger UI
  (2 checks), server visual (386 rendered views), list visual (116 rendered
  lists), access visual (92 rendered views), table visual (48 rendered
  contexts) and organization visual (1,083 rendered captures across 21 org
  matrix contexts + 21 stage-6 contexts, mock API only).
- **Organization visual report:** 1,083 captures (base 86, head 997; 84 base/head
  comparisons; 12 scenario records; all passed geometry/assertion checks). The
  matrix covers 1280×800, 1920×1080 and 3440×1440 × light/dark × en/ru/zh-CN,
  plus narrow 390×844 ru/light, 768×900 zh-CN/dark and 640×400 en/light, all
  org views, audit tabs, key dialogs/drawers, management list/dialogs/states,
  operator/auditor read-only views, expired-license banner, disabled-org gate,
  login/MFA wording and flag-on product settings.
- **Intentional base/head differences:** the flag-on global-admin sidebar adds
  the **Organizations** section/route (`AdminOrganizations`/`OrganizationList`)
  after Users and groups and before Address Book; flag-off base and head render
  identically (no Organizations/org menu, switcher, badge or routes; `/org/users`
  and `/admin/organizations` render 404 without org API calls). The base
  `5360b955` bundle predates the other stage-6 surfaces (management
  list/dialogs/states, role controls/read-only views, layout expired banner,
  gate management link, login disabled-org alert, org-admin MFA warning/MyInfo/
  enrollment wording, flag-on product-settings row and org-closed registration
  help), so those are head-only captures verified across the head matrix.
  Base/head shared consumers cover flag-off global views, flag-on shell, admin
  MFA warning, MyInfo and login across representative contexts.
- **Defects found/fixed during UI verification:** an earlier browser run found
  a row-actions collision in the Organizations management view; it was fixed
  with `organizationRowActions`. No new UI defects were found in the final
  visual review (`U-D2`).
- **Browser-layer caveat:** `TZ=UTC` is required for reproducible date
  assertions in the pre-existing access visual check (a non-UTC host timezone
  produced a date-format mismatch there; the final run with `TZ=UTC` passed).
  The earlier pre-fix browser log is not the final result.

## Go verification results

Package verification results recorded at the implementation commits:

| Area | Commit(s) | Scope and result |
| --- | --- | --- |
| Organization permissions/roles | `fa0fa066`, `5d952aac` | Role model, service guards/revalidation, route matrix (25 org routes × 8 actors), payload contract, legacy dual-role isolation. Full SQLite `go test ./...` passed at 6A (`fa0fa066`/`5d952aac`). |
| Org-admin MFA + registration policy | `d9381dfc` | Policy predicate/config/product setting/configdoctor, MFA login/enrollment/disable-block/recovery routes, registration closed/login-options false flag-on. Full SQLite `go test ./...` passed. |
| Organization hard delete | `1632f72c` | Service transaction/preconditions/default/history/audit rollback, router access/flag-off/errors. Full SQLite `go test ./...` passed. |
| Benchmark | `18c22651` | `BenchmarkOrgUserList10k` and CI job `go-org-user-list`; benchmark validation passed. |
| Concurrency + expiry tests | `fad1d44d` | `TestStage6*AcrossEngines` (two-admin, disable/update vs user mutation, profile update, permission revocation, delete races), `TestStage6OrgExpiryMatrixAcrossEngines`, `org_portal_expiry_test.go`; targeted/full service/cmd/router runs passed. |
| Restore drill + external dump/restore | `8fdf5651` | `TestOrganizationProductArchiveRestoreDrill` passed (**4.33 s**); `TestMySQLDumpRestoreIntegration`/`TestPostgresDumpRestoreIntegration` org fixtures passed via container client wrappers. |
| Stage-6 browser/visual | `18aa8801`, `57108440` | Results above. |

**Cross-engine:** disposable MySQL 8.4 and PostgreSQL 16 runs of the stage-5
reads (`TestStage5OrgPortalReadsAcrossEngines`) and stage-6 role/expiry/race/
delete tests (`TestStage6.*AcrossEngines`) in the `deskforge_stage6` database
all passed. These ran via the updated
`tests/protocol-credential-upgrade.sh` stage-6 phase and disposable containers;
the final full script is part of final-HEAD verification.

### BenchmarkOrgUserList10k

Command:

```sh
(cd api && go test ./service -run '^$' -bench '^BenchmarkOrgUserList10k' -benchtime 1x -count 1 -timeout 10m)
```

Recorded result (SQLite/WAL, synthetic 10,000 enabled `org_member` users in one
organization plus decoy org/org-0 rows):

| Sub-benchmark | ns/op | queries/op |
| --- | --- | --- |
| `BenchmarkOrgUserList10k/unfiltered_page1` | ~19,667,656 | 3.000 |
| `BenchmarkOrgUserList10k/username_filter_page1` | ~17,869,946 | 3.000 |

The three statements are the enabled-organization load, member count and page
select; `queries/op` guards against accidental N+1. CI job `go-org-user-list`
in `.github/workflows/capacity-metrics.yml` runs the benchmark on demand with
the same validation. Scope/limits: single-node SQLite/WAL, synthetic read-only
first page, no MySQL/PostgreSQL or concurrent writers; a reproducible regression
signal, not an SLA.

### Product-archive restore drill

`TestOrganizationProductArchiveRestoreDrill` (`api/cmd`) builds a temporary
deployment with a migrated schema-314 SQLite database containing enabled and
disabled organizations, `org_admin`/member roles, MFA secrets/recovery/failure
/step state and pending challenges, active/expired/deleted sessions, device
tokens and deployments, login/audit/server-audit rows, address-book data and
both backfill markers. It exports an age-encrypted product archive, closes the
source connection, restores into clean destination directories with matching
app version/commit, and verifies all organization/status/role/MFA/session/audit
state, schema 314 and markers, idempotent migration with no re-attribution,
and that archive/log output does not leak secrets. Result: **passed in 4.33 s**.

External MySQL/PostgreSQL dump/restore integration tests were extended with the
same organization/MFA/session/audit fixture and passed via container client
wrappers during implementation. Limits: automated drill is SQLite single-node
with synthetic secrets; operator restore drill steps and limits (secrets,
sessions as-of-backup, matching key/version/engine, overlay) are in the
[organization portal runbook](../../runbooks/organization-portal.md#backup-and-restore-drill).

## Retained screenshots

All files are full-page PNGs (viewport/full-page height varies); paths are
relative to this directory. Only these 20 key frames are committed; the full
1,083-capture set, `report.json` and `geometry.json` remain local under
`/tmp/opencode/stage6-visual/org` and can be regenerated with the command
above.

| File | View | Viewport / theme / locale | Shows |
| --- | --- | --- | --- |
| `head-stage6-1280x800-en-light-organizations.png` | Organizations management (`/admin/organizations`) | 1280×800, light / en | Global admin list with create/refresh, pagination and row actions |
| `head-stage6-1280x800-en-light-stage6-dialog-create.png` | Create organization dialog | 1280×800, light / en | Name/seat-limit fields, help text and Create/Cancel actions |
| `head-stage6-1280x800-en-light-stage6-dialog-edit.png` | Edit organization dialog | 1280×800, light / en | Populated name/seat-limit edit form and Save/Cancel actions |
| `head-stage6-1280x800-en-light-stage6-dialog-disable.png` | Disable confirmation | 1280×800, light / en | Named target, revocation consequences and default-organization provisioning warning |
| `head-stage6-1280x800-en-light-stage6-dialog-enable.png` | Re-enable confirmation | 1280×800, light / en | Named target and notice that revoked credentials/deployments stay revoked |
| `head-stage6-1280x800-en-light-stage6-dialog-delete.png` | Delete confirmation | 1280×800, light / en | Disabled-only/irreversible/backup warning and typed-name confirmation |
| `head-stage6-1280x800-en-light-org_operator-users.png` | Org users as `org_operator` | 1280×800, light / en | Read-only user directory and read-only notice; no mutation controls |
| `head-stage6-1280x800-en-light-org_operator-devices.png` | Org devices as `org_operator` | 1280×800, light / en | Device list with operator status/assign/delete actions available |
| `head-stage6-1280x800-en-light-org_auditor-devices.png` | Org devices as `org_auditor` | 1280×800, light / en | Read-only device directory with no mutation controls |
| `head-stage6-1280x800-en-light-org_auditor-audit.png` | Org audit as `org_auditor` | 1280×800, light / en | Read-only audit tabs and rows |
| `head-stage6-1280x800-en-light-expired-devices.png` | Org devices under expired license | 1280×800, light / en | Layout expired-license banner above the device list with license link |
| `head-stage6-1280x800-en-light-login-disabled-org.png` | Login rejected for disabled org | 1280×800, light / en | Localized inline alert after bounded `organization is disabled` response |
| `head-stage6-1280x800-en-light-mfa-warning.png` | Org-admin MFA warning | 1280×800, light / en | Policy-off/new-account warning on an org view for `org_admin` |
| `head-stage6-1280x800-en-light-myinfo-mfa.png` | Org-admin MyInfo / MFA settings | 1280×800, light / en | Required-policy wording and factor controls for `org_admin` |
| `head-stage6-1280x800-en-light-login-enroll.png` | Required enrollment login | 1280×800, light / en | Org-admin enrollment challenge with QR/secret/proof step |
| `head-stage6-1280x800-en-light-product-settings-org.png` | Server product settings (security) | 1280×800, light / en | Flag-on organization administrator MFA row and org-closed registration help |
| `head-stage6-1280x800-en-light-gate-disabled.png` | Org context gate for disabled org | 1280×800, light / en | Disabled-organization gate with management link for global admin |
| `head-stage6-1280x800-ru-light-organizations.png` | Organizations management | 1280×800, light / ru | Localized Russian management list |
| `head-stage6-1280x800-zh-CN-dark-org_auditor-users.png` | Org users as `org_auditor` | 1280×800, dark / zh-CN | Localized Chinese dark-theme read-only role view |
| `head-stage6-390x844-ru-light-organizations.png` | Organizations management (narrow) | 390×844, light / ru | Narrow Russian management list without horizontal page overflow |

## Limitations

- **Mock API only** for all Admin UI/visual evidence (Playwright interception);
  no live Go/Rust services, HBBS/HBBR, real devices or native client.
- **Chromium only** (Playwright 1.66 bundled Chromium on Linux); no WebKit,
  Firefox, real touch or screen-reader testing; keyboard/dialog-focus and zoom
  coverage is limited to the scripted scenarios and narrow viewports.
- **Base `5360b955`** is the stage-6 base (stage 5 merged): base/head
  comparisons cover shared flag-off global consumers, flag-on shell, admin MFA
  warning, MyInfo and login; stage-6 surfaces are head-only. Base/head global
  comparisons are representative contexts, not every matrix cell.
- **Screenshots are full-page PNGs plus geometry assertions**, not pixel-diff
  baselines. Deterministic mock fixtures were used; the visual matrix has no
  live 10,000-organization/10,000-user dataset (benchmark and behavior tests
  cover scale/pagination).
- **TZ=UTC required** for reproducible pre-existing access visual date
  assertions.
- **Go verification scope:** benchmark is single-node synthetic SQLite/WAL;
  cross-engine runs were disposable local containers (MySQL 8.4/PostgreSQL 16)
  with synthetic data; restore drill is SQLite product archive plus external
  engine dump/restore fixture tests. Final full-suite verification on the final
  PR HEAD is performed separately; no unrun check is claimed as passed.
- **Only 20 of 1,083 visual captures are committed**; the full set with
  `report.json`/`geometry.json` stays local under
  `/tmp/opencode/stage6-visual/org`.
