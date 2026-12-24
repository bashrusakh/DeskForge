# Address-book deleted-device marking UI evidence (#703)

Visual acceptance evidence for the address-book Deleted marker (UI-14), captured 2026-12-24 from the built Admin UI in headless Chromium against a running Go API.

## Tested revisions and environment

Head: candidate worktree on `afd97054` (`fix/703-deleted-ab-marking`, dirty with the uncommitted #703 API, UI and generated-schema changes; this evidence commit is added on top with identical code). Base: `afd97054` (`origin/main`) clean archive.
Playwright 1.60.0, headless Chromium 148.0.7778.96, Node 22.23.0, DPR 1; Bun 1.5.0/Vite 8.4.4; Go 1.27.5 (`GOTOOLCHAIN=go1.27.5`); SQLite 3.46.1; Linux x86_64.

## Mock/live scope

**Live:** built Vue UI, Go API, SQLite, HTTP serving, real `admin`/`viewer` login sessions and address-book list endpoints. The base UI was served by the head API (the additive `deleted` field is ignored by the base UI).
**Seeded:** HBBS/HBBR were not running; peer rows, `match_state` and the presence snapshot singleton (`presence_snapshots.synced_at`) were seeded directly in SQLite and refreshed within the real 30-second freshness window before each capture.

## Seeded data

Users `admin` and `viewer`; viewer-owned named collection `UI14-703 Shared`; matched online/offline peers, `registration_gone` peers without matched rows, and no-peer entries.
Admin Contacts: 9 entries (3 deleted). My Contacts: 5 entries (2 deleted).

## Retained files

| File | View | Resolution | Theme / locale | Shows |
| --- | --- | --- | --- | --- |
| `base-admin-address-book-1280x800-light-en.png` | Admin Contacts (`admin`) | 1280x800 | light / en | Base UI: gone entries show Unknown presence and stale Version, no `Deleted` tag, all Connect enabled |
| `head-admin-address-book-1280x800-light-en.png` | Admin Contacts (`admin`) | 1280x800 | light / en | 3 `Deleted` warning tags, 3 disabled Connect buttons, blank Version on deleted rows; live rows keep Online/Offline, no-peer rows stay Unknown |
| `head-my-address-book-1280x800-light-en.png` | My Contacts (`viewer`) | 1280x800 | light / en | 2 `Deleted` warning tags, 2 disabled Connect buttons, blank deleted Versions; live/no-peer Status labels preserved |
| `head-admin-address-book-3440x1440-light-en.png` | Admin Contacts (`admin`) | 3440x1440 | light / en | Same head Status/action/Version state at wide resolution with all rows and columns visible |

## Results

`Deleted` labels localize as `Удалено` (ru) and `已删除` (zh-CN); live rows keep presence labels, and no-peer rows show Unknown without being marked Deleted.
Deleted rows disable Connect-related actions (native `disabled` / `aria-disabled`) and Share/Web-client menu items, while Edit opens and checkbox selection stays enabled. No page-level horizontal overflow at 1280, 1920 or 3440.

The full capture matrix (both views at 1280x800, 1920x1080 and 3440x1440 in light/en; dark/en, ru and zh-CN at 1280x800; base at 1280x800; interaction/actions captures at 1280 and 1920) was captured and checked (964/964 head assertions, 137/137 base), but only the key captures above are retained.

## Limitations

Seeded presence snapshot; no HBBS/HBBR registration lifecycle. Single browser, Linux host and DPR 1; 1920/3440 captured only in light/en, dark/ru/zh-CN only at 1280x800.
No zoom or screen-reader test; viewport captures, not full-page captures. At 1280 the table clips some rows until its internal scroll region is used (verified in DOM; 1920/3440 show all rows).
