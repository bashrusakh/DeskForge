# Organization portal UI evidence (issue #123 stage 5, PR #773)

Visual acceptance evidence for the organization portal (issue #123 stage 5,
PR #773).

## Tested revisions and environment

Screenshots were captured from the built Admin UI at candidate
`e900f6e10dc47df56fe8fc22ca28550355566b97` (`feat/123-org-portal-stage5`) with
base `75c7d2c8793c29c0616fa64e4c828c808e958969`. The full 454-capture set with
`report.json` and `geometry.json` was produced during local verification and is
not committed; only the 20 key frames in this directory are retained. The full
matrix can be reproduced with `tests/admin_ui_org_visual.py` using built head
and base Admin UI dists (`DESKFORGE_VISUAL_BASE_DIST` for the base bundle).

The visual run predates later branch commits: `9c897746` (test-only stale
row-actions menu fix), `0cdd6918` (this visual evidence), `7bdfd8c7` (CI timeout
adjustment for the browser/visual suite) and `b8b314d2` (bounded UX fixes: org
switcher retry context sync and last-tag close consistency). Those later
changes do not alter the rendered states in the 20 retained captures, and the
full browser and visual matrix is re-run in CI on the final head. This README
update is a documentation-only follow-up.

Environment: Linux, `TZ=UTC`, bundled Chromium via Playwright 1.66, mock API
only. Full matrix: 1280x800, 1920x1080 and 3440x1440 x light/dark x en/ru/zh-CN,
plus narrow 390x844 ru/light, 768x900 zh-CN/dark and 640x400 en/light; all 8 org
views, all four `OrgAudit` tabs and 8 dialog/drawer scenarios; 56 base/head
global-consumer comparisons over 8 shared views and 7 contexts (zero horizontal
delta; 41px main-top delta equals the restored tag strip; base has no org
routes). No live Go/Rust/HBSS or live API.

## Mock/live scope

**Mock only:** built Admin UI against `OrgMockAPI` via Playwright route
interception; no live Go/Rust services, HBBS/HBBR or live API. Full run: 454
full-page captures (`captures` 454, `screenshots` 454, `org_captures` 319,
`global_captures` 112, `scenario_captures` 23). The full 454-capture set,
`report.json` and `geometry.json` were produced during local verification and
are not committed; only the 20 key frames below are retained and can be
reproduced with `tests/admin_ui_org_visual.py` using built head/base Admin UI
dists.

## Retained files

All files are full-page PNGs; paths are relative to this directory.

| File | View | Resolution | Theme / locale | Shows |
| --- | --- | --- | --- | --- |
| `head-1280x800-en-light-home.png` | Org home (`/org`) | 1280x800 | light / en | Org context header, quick links, six overview stats, seats/license summary and granted/not-included feature lists |
| `head-1280x800-en-light-users.png` | Org users (`/org/users`) | 1280x800 | light / en | User list: filters, five members with role/group/status tags, row actions, protection hint and pagination |
| `head-1280x800-en-light-user-add.png` | Add org user (`/org/users/add`) | 1280x800 | light / en | Add-user form: identity fields, local-password option, role and group access fields |
| `head-1280x800-en-light-user-edit.png` | Edit org user (`/org/users/edit/102`) | 1280x800 | light / en | Edit-user form: populated identity, role/group fields and read-only status with change hint |
| `head-1280x800-en-light-license.png` | Org license (`/org/license`) | 1280x800 | light / en | Read-only license view: status/expiry, feature and denied-feature lists, quota table and read-only notice |
| `head-1280x800-en-light-audit-login.png` | Org audit (login history) | 1280x800 | light / en | Read-only notice, Login history tab active, filters and two login rows |
| `head-1280x800-en-light-audit-connections.png` | Org audit (connections) | 1280x800 | light / en | Read-only notice, Connections tab active, filters and two connection rows |
| `head-1280x800-en-light-audit-files.png` | Org audit (files) | 1280x800 | light / en | Read-only notice, Files tab active, filters and two file-transfer rows |
| `head-1280x800-en-light-audit-server.png` | Org audit (server audit) | 1280x800 | light / en | Server audit tab with localized action/result/operator labels, raw context fallback values and five rows |
| `head-1280x800-en-light-devices.png` | Org devices (`/org/devices`) | 1280x800 | light / en | Device list: snapshot line, filters, presence/owner/group/registration/status columns and row actions |
| `head-1280x800-en-light-device-groups.png` | Org device groups (`/org/device-groups`) | 1280x800 | light / en | Device-group list with filters, three group rows and row actions |
| `head-1280x800-en-light-dialog-device-detail-drawer.png` | Device detail drawer (`/org/devices`) | 1280x800 | light / en | Device detail drawer over the device list: ID, presence, hostname/alias/user, UUID, last IP, registration and status |
| `head-1280x800-en-light-dialog-device-group-create.png` | Device-group create dialog (`/org/device-groups`) | 1280x800 | light / en | Create dialog over device groups: required Name field and Create/Cancel actions |
| `head-1280x800-en-light-dialog-user-delete-default.png` | User delete dialog (`/org/users`) | 1280x800 | light / en | Delete-user dialog for carol with default Disable mode selected, permanent-delete choice and help text |
| `head-scenario-gate-select-1280x800-en-light.png` | Global-admin org gate (`/org/users`) | 1280x800 | light / en | Global-admin org switcher with "Select an organization" gate and Retry/Logout actions; no org data loaded |
| `head-scenario-expired-users-1280x800-en-light.png` | Expired-license users (`/org/users`) | 1280x800 | light / en | Red expired-license banner with Open license details link above the user list |
| `head-1280x800-ru-dark-users.png` | Org users (`/org/users`) | 1280x800 | dark / ru | Localized Russian dark-theme user list with filters, role/group/status tags and pagination |
| `head-1280x800-zh-CN-dark-home.png` | Org home (`/org`) | 1280x800 | dark / zh-CN | Localized Chinese dark-theme org home with overview stats, seats/license and quick links |
| `head-390x844-ru-light-home.png` | Org home (`/org`) | 390x844 | light / ru | Narrow Russian home: wrapped header/controls and stacked overview/license sections without page overflow |
| `head-390x844-ru-light-dialog-device-detail-drawer.png` | Device detail drawer (`/org/devices`) | 390x844 | light / ru | Narrow Russian device detail drawer over the device list with localized fields and Close action |

## Results

All 454 captures and 56 base/head global-consumer comparisons passed geometry
and assertion checks. No page-level or app-main horizontal overflow was
measured; views fill the shared workspace with no per-view max-width; forms and
tables stay inside the workspace (wide tables scroll in their data region);
dialogs and drawers stay inside the viewport and scroll when tall. ru/zh-CN UI
chrome is localized; only policy-allowed raw backend values remain untranslated.

The only intentional base/head difference is the restored 41px tag strip, which
matches the main-top delta across all 56 comparisons; horizontal geometry is
unchanged (zero delta) and menu routes match. Flag-off base and head render no
organization menu, switcher, badge or routes. All 9 scenario records passed:
flag-off landing/404 for base and head, deep-link query retention, login and
register default landings, tag navigation preserving org context, global-admin
context gates (select, invalid, disabled-org, forbidden), disabled-org gate and
expired-license banner.

## Limitations

Mock API only; no live backend integration (Go/Rust/HBSS/HBBR or live API).
Bundled Chromium on Linux only; no WebKit, Firefox, real touch or zoom testing;
narrow coverage stops at the 390x844, 640x400 and 768x900 contexts. Full-page
PNGs and geometry assertions, not pixel-diff baselines.

Base `75c7d2c8` predates the organization portal, so no base org pages are
retained and base comparisons cover only flag-off global consumers/landing/404.
Only 20 of 454 captures are committed here; the full set, `report.json` and
`geometry.json` were produced during local verification and are not committed.
They can be regenerated with `tests/admin_ui_org_visual.py` using built head
and base Admin UI dists. The retained screenshots were captured on `e900f6e1`;
later branch commits (`9c897746`, `0cdd6918`, `7bdfd8c7`, `b8b314d2`) do not
alter the rendered states in these 20 captures, and CI re-runs the full browser
and visual matrix on the final head.
