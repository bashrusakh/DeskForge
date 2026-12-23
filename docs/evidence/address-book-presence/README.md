# Address-book presence UI evidence (PR #707)

Visual acceptance evidence for the address-book Status column (UI-14), captured
2026-12-24. Each PNG is a real headless-Chromium render of the built Admin UI talking
to a running Go API over HTTP. File names encode base/head, view, resolution, theme
and locale.

## Tested revisions

| Role | Revision | Ref |
| --- | --- | --- |
| Head | `f83edd22` | `fix/704-address-book-presence` (= pushed PR head), clean worktree |
| Base | `1482aaaf` | `origin/main`, built from a detached worktree; the main worktree was never switched |

No repository file was edited during capture; builds wrote only outside the repo.

## Environment

- Linux 6.12 x86_64; headless Chromium 148.0.7778.96 driven by Playwright 1.60.0
  (Node 22.23.0), device scale factor 1; viewports 1280x800, 1920x1080, 3440x1440.
- Admin UI built per revision with bun 1.5.0 + Vite 8.4.4 and served by the Go API at
  `http://127.0.0.1:21114/admin/` (production serving path).
- API built from head with the `go 1.27.5` toolchain required by `api/go.mod`; SQLite
  database, throwaway JWT key and `SECRET_ENCRYPTION_KEY`.
- Real `/api/admin/login` sessions for `admin` (admin role) and `viewer` (self-service);
  throwaway local passwords.

## Mock/live scope

**Live:** the Go API process, SQLite database, HTTP serving, authentication, the
address-book list and `peer/simpleData` endpoints, the API-side presence computation,
and the built Vue UI in Chromium.

**Seeded:** HBBS and HBBR were not running on this machine. Peer registration rows and
the presence snapshot singleton (`presence_snapshots.synced_at`) were seeded directly
into SQLite instead of arriving from a live HBBS registration snapshot. The 30-second
presence freshness window is real API logic; the snapshot timestamp was refreshed
immediately before each capture. The UI renders presence end-to-end from the real API
response, but HBBS registration itself is not exercised.

The base UI build was served by the same head API process. The API change is additive
(new `presence`/`online` fields) and the base UI ignores them, so the base render is
representative of the base Admin UI (mixed-API caveat).

Seeded peers (all matched, `user_id=1`): `ui14-online-dev` (1 row, hbbs_online=true),
`ui14-offline-dev` (1 row, false), `ui14-unknown-dev` (no rows), `ui14-ambiguous-dev`
(2 rows, true + false, so the API refuses to guess). The same four ids exist in the
personal address books of `admin` and `viewer`.

## Files

Admin → Address Book → Contacts (`#/admin/address-book/books`), 8 rows;
Personal resources → My Contacts (`#/my/address-books`, logged in as `viewer`), 4 rows.

| File | View | Resolution | Theme | Locale | Presence rendered |
| --- | --- | --- | --- | --- | --- |
| `head-admin-address-book-1280x800-light-en.png` | Admin Contacts | 1280x800 | light | en | Online x2, Offline x2, Unknown x4 |
| `head-admin-address-book-1920x1080-light-en.png` | Admin Contacts | 1920x1080 | light | en | Online x2, Offline x2, Unknown x4 |
| `head-admin-address-book-3440x1440-light-en.png` | Admin Contacts | 3440x1440 | light | en | Online x2, Offline x2, Unknown x4 |
| `head-admin-address-book-1280x800-dark-en.png` | Admin Contacts | 1280x800 | dark | en | Online x2, Offline x2, Unknown x4 |
| `head-admin-address-book-1280x800-light-ru.png` | Admin Contacts | 1280x800 | light | ru | В сети x2, Не в сети x2, Неизвестно x4 |
| `head-admin-address-book-1280x800-light-zh-CN.png` | Admin Contacts | 1280x800 | light | zh-CN | 在线 x2, 离线 x2, 未知 x4 |
| `head-my-address-book-1280x800-light-en.png` | My Contacts | 1280x800 | light | en | Online x1, Offline x1, Unknown x2 |
| `head-my-address-book-1920x1080-light-en.png` | My Contacts | 1920x1080 | light | en | Online x1, Offline x1, Unknown x2 |
| `head-my-address-book-3440x1440-light-en.png` | My Contacts | 3440x1440 | light | en | Online x1, Offline x1, Unknown x2 |
| `head-my-address-book-1280x800-dark-en.png` | My Contacts | 1280x800 | dark | en | Online x1, Offline x1, Unknown x2 |
| `head-my-address-book-1280x800-light-ru.png` | My Contacts | 1280x800 | light | ru | В сети x1, Не в сети x1, Неизвестно x2 |
| `head-my-address-book-1280x800-light-zh-CN.png` | My Contacts | 1280x800 | light | zh-CN | 在线 x1, 离线 x1, 未知 x2 |
| `base-admin-address-book-1280x800-light-en.png` | Admin Contacts | 1280x800 | light | en | none — no Status column in base |
| `base-my-address-book-1280x800-light-en.png` | My Contacts | 1280x800 | light | en | none — no Status column in base |

## Verified results

- Presence counts match the seeded data in every head capture (Admin 2/2/4,
  My 1/1/2 for Online/Offline/Unknown).
- Localized labels render correctly: en Online/Offline/Unknown, ru
  В сети/Не в сети/Неизвестно, zh-CN 在线/离线/未知.
- No page-level horizontal overflow at 1280x800 or 3440x1440 for either head view
  (`documentElement.scrollWidth == clientWidth`, measured). At 1280 the extra column
  pushes more columns into the data table's existing in-table scroll region, as the
  visible in-table scrollbar shows.
- Status cells are static text: all 8 checked cells have `tabIndex` -1, none is
  tabbable and none sits inside `aria-hidden`.
- An 8-step Tab walk on the head admin view (1280x800, light, en) reached the sidebar
  toggle, theme radio, timezone, API-docs button, account menu and Create button with
  no focus trap. The Status column adds no interactive control.

## Skipped combinations

- dark/ru/zh-CN at 1920 and 3440: themes and locales are required at least at one
  width; the Status cell is fixed-width text, so the 1280 render carries the
  theme/locale risk, while widths are covered in light/en.
- Base at 1920/3440, dark, ru, zh-CN: the base only needs to show the before state at
  one width.
- Narrower widths and browser zoom: not captured (not requested for this assignment).
- Real HBBS-driven presence: not possible without HBBS/HBBR (see Mock/live scope).

zh-CN was captured although optional, since locale switching is only
`localStorage.lang`.

## Limitations

- No real HBBS registration lifecycle (online → offline transitions) is shown; the
  snapshot behind presence is seeded.
- Snapshot freshness is 30 s; each capture used a refreshed snapshot, and the capture
  log's rendered labels are the evidence that it was fresh. The machine-readable
  capture logs are not committed here.
- One local environment only (Chromium 148, Linux, DPR 1); other browsers, DPRs and
  font stacks were not tested.
- No screen-reader announcement or zoom test (no assistive technology available).
- Screenshots are viewport captures, not full-page captures.
