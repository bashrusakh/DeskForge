# Address-book presence UI evidence (PR #707)

Visual acceptance evidence for the address-book Status column (UI-14), captured
2026-12-24 from the built Admin UI in headless Chromium against a running Go API.

## Tested revisions and environment

Head `f83edd22` (`fix/704-address-book-presence`, clean worktree); base `1482aaaf`
(`origin/main`, detached worktree). Playwright 1.60.0, headless Chromium, DPR 1;
viewports 1280x800 and 3440x1440; Admin UI served by the Go API at `/admin/` over
SQLite with real `/api/admin/login` sessions for `admin` and `viewer`.

## Mock/live scope

**Live:** the Go API, SQLite database, HTTP serving, authentication, address-book and
`peer/simpleData` endpoints, API-side presence computation, and the built Vue UI.
**Seeded:** HBBS/HBBR were not running; peer rows and the presence snapshot
(`presence_snapshots.synced_at`) were seeded in SQLite, refreshed within the real
30-second freshness window before each capture; HBBS registration is not exercised.

## Retained files

Admin Contacts (`#/admin/address-book/books`, 8 rows); My Contacts
(`#/my/address-books` as `viewer`, 4 rows).

| File | View | Resolution | Renders |
| --- | --- | --- | --- |
| `base-admin-address-book-1280x800-light-en.png` | Admin | 1280x800 | no Status column (base) |
| `head-admin-address-book-1280x800-light-en.png` | Admin | 1280x800 | Online x2, Offline x2, Unknown x4 |
| `head-my-address-book-1280x800-light-en.png` | My | 1280x800 | Online x1, Offline x1, Unknown x2 |
| `head-admin-address-book-3440x1440-light-en.png` | Admin | 3440x1440 | Online x2, Offline x2, Unknown x4 |

## Results

Status renders as static text labels (Online/Offline/Unknown) from the API presence
fields: Admin 2 online / 2 offline / 4 unknown, My 1 / 1 / 2. No page-level
horizontal overflow at 1280 or 3440 (measured `documentElement.scrollWidth ==
clientWidth`).

The fuller matrix (all widths, dark, ru, zh-CN) was captured and checked during
verification, but only the key captures above are retained.

## Limitations

Seeded presence snapshot; no HBBS registration lifecycle (online to offline
transitions). Single browser and DPR (headless Chromium, DPR 1); no zoom or
screen-reader test. Viewport captures, not full-page captures.
