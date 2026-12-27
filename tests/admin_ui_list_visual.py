"""Bulk-selection layout acceptance on the real compiled Admin UI (mock API).

Uses the same optional base dist and screenshot output as the server UI matrix.
Compare coordinates relative to the list section, not the viewport: selecting
a row may legitimately scroll it into view, especially at narrow widths.
"""
import json
import os
from pathlib import Path

from playwright.sync_api import expect, sync_playwright
from admin_ui_browser import BASE, require, require_stable_geometry
from admin_ui_fixtures import mock_sidebar_api, peer_fixture
from admin_ui_server_visual import LOCALES, CATALOG, VIEWPORTS, NARROW


CONTACTS = [
    dict(row_id=i + 1, id=str(123456780 + i), user_id=1, collection_id=0,
         username=f"operator-{i}", hostname=f"workstation-{i}",
         alias=f"Contact {i + 1:02d}", platform="Linux", tags=[])
    for i in range(10)
]
COLLECTIONS = [
    dict(id=i + 1, user_id=1, name=f"Team {i + 1}", created_at=1000)
    for i in range(2)
]
USERS = [
    dict(id=1, username="a-current-user", nickname="Current account", role="admin", status=1),
    dict(id=2, username="b-other-user", nickname="Other account", role="self-service", status=1),
    dict(id=3, username="c-other-user", nickname="Other account", role="self-service", status=1),
]


def list_api(route):
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    fixtures = {
        "my/address_book/list": {"list": CONTACTS, "total": len(CONTACTS)},
        "address_book_collection/list": {"list": COLLECTIONS, "total": len(COLLECTIONS)},
        "my/address_book_collection/list": {"list": COLLECTIONS, "total": len(COLLECTIONS)},
        "address_book_collection_rule/list": {
            "list": [{
                "id": 11, "collection_id": 1, "user_id": 1, "type": 1, "rule": 1,
                "to_id": 2, "created_at": "2026-01-10 09:00:00",
            }],
            "total": 1,
        },
        "my/address_book_collection_rule/list": {
            "list": [{
                "id": 11, "collection_id": 1, "user_id": 1, "type": 1, "rule": 1,
                "to_id": 2, "created_at": "2026-01-10 09:00:00",
            }],
            "total": 1,
        },
        "user/groupUsers": {"groups": [{"id": 10, "name": "Operations"}], "users": USERS},
        "my/groupUsers": {"groups": [{"id": 10, "name": "Operations"}], "users": USERS},
        "my/tag/list": {"list": [], "total": 0},
        "peer/simpleData": peer_fixture(),
        "user/list": {"list": USERS, "total": len(USERS)},
        "group/list": {"list": [], "total": 0},
    }
    if path in fixtures:
        route.fulfill(json={"code": 0, "data": fixtures[path]})
    else:
        mock_sidebar_api(route, web_client=1)


def check_shared_rule_dialogs(browser, output, report):
    locale, filename = LOCALES["en"]
    catalog = json.loads((CATALOG / filename).read_text(encoding="utf-8"))
    translate = lambda key: catalog[key]["One"]
    expected_columns = {"slot:shareTo", "slot:type", "slot:rule", "prop:created_at"}
    scopes = (
        ("admin", "admin/address-book/collections", "address-book.collections.admin",
         "address-book.rules.admin", 0, 4),
        ("personal", "my/address-book-collections", "address-book.collections.personal",
         "address-book.rules.personal", 1, 2),
    )
    with browser.new_context(locale=locale, viewport={"width": 1280, "height": 800},
                             color_scheme="light", timezone_id="UTC") as context:
        context.set_default_timeout(15000)
        context.route("**/api/admin/**", list_api)
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            "localStorage.setItem('lang', 'en');"
            "localStorage.setItem('theme-mode', 'light');")
        for scope, route, collection_table_id, rules_table_id, first_row, expected_collection_columns in scopes:
            page = context.new_page()
            try:
                page.goto(BASE + "/admin/#/" + route, wait_until="domcontentloaded")
                collection_table = page.locator(".data-table").first
                expect(collection_table.locator(".el-table")).to_have_attribute("aria-busy", "false")
                outer_resizers = collection_table.locator(
                    f'.data-table__resize[data-resize-table="{collection_table_id}"]')
                expect(outer_resizers).to_have_count(expected_collection_columns)

                for collection_index in range(2):
                    row = collection_table.locator(".el-table__body-wrapper tbody tr").nth(
                        first_row + collection_index)
                    row.locator(".row-actions__trigger").click()
                    menu = page.locator(".row-actions-menu:visible")
                    expect(menu).to_contain_text(translate("ShareRules"))
                    menu.locator(".el-dropdown-menu__item").filter(
                        has_text=translate("ShareRules")).click()

                    dialog = page.locator(".el-dialog:visible").last
                    rules_table = dialog.locator(".data-table")
                    expect(rules_table.locator(".el-table")).to_have_attribute("aria-busy", "false")
                    expect(rules_table.locator(".el-table__body-wrapper tbody tr")).to_have_count(1)
                    expect(rules_table).to_contain_text("b-other-user")
                    resizers = rules_table.locator(
                        f'.data-table__resize[data-resize-table="{rules_table_id}"]')
                    actual_columns = {button.get_attribute("data-column-resize") for button in resizers.all()}
                    require(actual_columns == expected_columns,
                            f"{scope} Rules for collection {collection_index + 1}: "
                            f"resizable columns {actual_columns} != {expected_columns}")
                    if output and collection_index == 0:
                        page.screenshot(
                            path=str(output / f"head-1280x800-en-light-{rules_table_id}.png"),
                            full_page=True, animations="disabled")
                    dialog.locator(".el-dialog__headerbtn").click()
                    expect(page.locator(".el-dialog:visible")).to_have_count(0)
                report.append(dict(label=f"{scope}-shared-rules", revision="head",
                                   collection_table_id=collection_table_id,
                                   rules_table_id=rules_table_id, record_scopes=2,
                                   resizable_columns=sorted(expected_columns)))
            finally:
                page.close()


def geometry(section):
    return section.evaluate("""section => {
      const origin = section.getBoundingClientRect();
      const bounds = selector => {
        const node = section.querySelector(selector);
        if (!node) return null;
        const r = node.getBoundingClientRect();
        return {x: r.x-origin.x, y: r.y-origin.y, width: r.width, height: r.height};
      };
      return {
        table: bounds('.data-table'),
        header: bounds('.el-table__header-wrapper'),
        firstRow: bounds('.el-table__body-wrapper tbody tr'),
        footer: bounds('.page-section__footer'),
      };
    }""")


def exercise(page, route, title, expected_rows, protected_first, fixture_text, revision, translate, label, output, report):
    prefix = BASE + ("/base/admin/" if revision == "base" else "/admin/")
    page.goto(prefix + "#/" + route, wait_until="domcontentloaded")
    # Each exercise starts in a fresh document. A generic three-row locator
    # must never match the outgoing page during the router's out-in transition.
    heading = page.locator(".page-header h1")
    table = page.locator(".data-table").first
    expect(table).to_be_visible()
    if revision == "base" and not page.locator(".actions-toolbar__live").count():
        # Older base bundles predate the shared selection toolbar. They still
        # render the list and row selection, so verify that and capture it.
        if heading.count():
            expect(heading).to_have_text(translate(title))
        rows = table.locator(".el-table__body-wrapper tbody tr")
        expect(rows).to_have_count(expected_rows)
        expect(table).to_contain_text(fixture_text)
        page.wait_for_load_state("networkidle")
        box = rows.first.locator(".el-checkbox")
        if not box.count() or box.locator("input").is_disabled():
            box = rows.nth(1).locator(".el-checkbox")
        expect(box.locator("input")).to_be_enabled()
        box.click()
        expect(box.locator("input")).to_be_checked()
        box.click()
        expect(box.locator("input")).not_to_be_checked()
        if output:
            page.screenshot(path=str(output / f"{revision}-{label}-legacy.png"),
                            full_page=True, animations="disabled")
        report.append(dict(label=label, revision=revision, legacy=True))
        return
    expect(heading).to_have_text(translate(title))
    expect(heading).to_be_visible()
    section = page.locator(".page-section").filter(has=page.locator(".actions-toolbar__live"))
    table = section.locator(".data-table")
    rows = table.locator(".el-table__body-wrapper tbody tr")
    expect(rows).to_have_count(expected_rows)
    expect(table).to_contain_text(fixture_text)
    page.wait_for_load_state("networkidle")
    expect(heading).to_have_text(translate(title))
    # Row count alone does not establish readiness: My Collections inserts its
    # built-in row before the async list finishes. Wait for the real table.
    expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
    require(not table.locator(".data-table__scroller").evaluate("element => element.inert"),
            f"{label}: table is still blocked before selection")
    toolbar = section.locator(".actions-toolbar")
    count = toolbar.locator(".actions-toolbar__count strong")
    buttons = toolbar.locator("button")
    live = section.locator(".actions-toolbar__live")
    first = rows.first.locator(".el-checkbox")
    second = rows.nth(1).locator(".el-checkbox")
    select_all = table.locator(".el-table__header-wrapper .el-checkbox").first
    initial = geometry(section)
    for name, value in initial.items():
        require(value is not None, f"{label}: missing {name}")
    states = {}

    def record(state, selected, disabled):
        expected = translate("NoRowsSelected") if selected == 0 else f"{selected} {translate('Selected')}"
        try:
            expect(live).to_have_text(expected)
        except AssertionError as error:
            checked = rows.locator("input[type=checkbox]:checked").count()
            raise AssertionError(f"{label} {state}: {checked} checked rows, "
                                 f"selection announcement {live.inner_text()!r}, expected {expected!r}") from error
        expect(rows.locator("input[type=checkbox]:checked")).to_have_count(selected)
        current = geometry(section)
        states[state] = current
        if revision == "head":
            expect(toolbar).to_be_visible()
            expect(count).to_have_text(str(selected))
            require(buttons.count() > 0, f"{label}: missing bulk controls")
            for button in buttons.all():
                if disabled:
                    expect(button).to_be_disabled()
                else:
                    expect(button).to_be_enabled()
            for name in initial:
                require_stable_geometry(initial[name], current[name], f"{label} {state} {name}")
            overflow = toolbar.evaluate("""el => {
                const bounds = el.getBoundingClientRect();
                return {
                    width: el.clientWidth,
                    scrollWidth: el.scrollWidth,
                    buttons: Array.from(el.querySelectorAll('button')).map(button => {
                        const rect = button.getBoundingClientRect();
                        return {
                            label: button.textContent.trim(),
                            width: button.clientWidth,
                            scrollWidth: button.scrollWidth,
                            height: button.clientHeight,
                            scrollHeight: button.scrollHeight,
                            outside: rect.left < bounds.left - 1 || rect.right > bounds.right + 1,
                        };
                    }),
                };
            }""")
            require(overflow["scrollWidth"] <= overflow["width"] + 1 and
                    all(not b["outside"] and b["scrollWidth"] <= b["width"] + 1 and
                        b["scrollHeight"] <= b["height"] + 1 for b in overflow["buttons"]),
                    f"{label} {state}: toolbar or button content overflows: {overflow}")
        if output and state in ("none", "one", "all", "cleared"):
            page.screenshot(path=str(output / f"{revision}-{label}-{state}.png"),
                            full_page=True, animations="disabled")

    record("none", 0, True)
    # Exercise keyboard selection on an actionable row, then the protected
    # row independently. A real user can select either using the checkbox.
    keyboard_row = second if protected_first else first
    other_row = first if protected_first else second
    keyboard_input = keyboard_row.locator("input")
    expect(keyboard_input).to_be_enabled()
    keyboard_input.focus()
    expect(keyboard_input).to_be_focused()
    keyboard_input.press("Space")
    expect(keyboard_input).to_be_checked()
    record("one", 1, False)
    other_row.click()
    expect(other_row.locator("input")).to_be_checked()
    record("two", 2, protected_first)
    if protected_first:
        other_row.click()
        expect(other_row.locator("input")).not_to_be_checked()
        record("other-only", 1, False)
    select_all.click()
    record("all", expected_rows, protected_first)
    select_all.click()
    record("cleared", 0, True)
    if revision == "head":
        expect(select_all.locator("input")).not_to_be_checked()
    report.append(dict(label=label, revision=revision, states=states))


def check_context(browser, width, height, lang, theme, revision, output, report):
    locale, filename = LOCALES[lang]
    catalog = json.loads((CATALOG / filename).read_text(encoding="utf-8"))
    translate = lambda key: catalog[key]["One"]
    suffix = f"{width}x{height}-{lang}-{theme}"
    with browser.new_context(locale=locale, viewport={"width": width, "height": height},
                             color_scheme=theme) as context:
        context.set_default_timeout(15000)
        context.route("**/api/admin/**", list_api)
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            f"localStorage.setItem('lang', {json.dumps(lang)});"
            f"localStorage.setItem('theme-mode', {json.dumps(theme)});")
        cases = [
            ("my/address-books", "MyContacts", len(CONTACTS), False, CONTACTS[0]["id"], "contacts"),
        ]
        # One representative per other toolbar shape, at all three standard
        # widths and narrow widths, plus each locale and theme in the matrix.
        if (lang, theme) in (("en", "light"), ("ru", "dark"), ("zh-CN", "light")) or width < 1280:
            cases.extend([
                ("admin/devices", "AllDevices", 3, False, peer_fixture()["list"][0]["id"], "devices"),
                ("my/address-book-collections", "MyCollections", 3, True, COLLECTIONS[0]["name"], "collections"),
                ("admin/users", "Users", len(USERS), True, USERS[0]["username"], "users"),
            ])
        for route, title, count, protected, fixture_text, name in cases:
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            try:
                exercise(page, route, title, count, protected, fixture_text, revision,
                         translate, suffix + "-" + name, output, report)
                require(not pageerrors, f"{revision} {suffix} {name}: {pageerrors}")
                print(f"PASS list selection {revision} {suffix} {name}", flush=True)
            finally:
                page.close()


def main():
    output = Path(os.environ["DESKFORGE_VISUAL_OUTPUT"]) / "bulk-selection" if os.environ.get("DESKFORGE_VISUAL_OUTPUT") else None
    if output:
        output.mkdir(parents=True, exist_ok=True)
    report = []
    matrix = [(w, h, lang, theme) for w, h in VIEWPORTS
              for lang in LOCALES for theme in ("light", "dark")] + NARROW
    revisions = ["base", "head"] if os.environ.get("DESKFORGE_VISUAL_BASE_DIST") else ["head"]
    channel = os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL") or None
    with sync_playwright() as playwright, playwright.chromium.launch(channel=channel) as browser:
        for revision in revisions:
            for width, height, lang, theme in matrix:
                check_context(browser, width, height, lang, theme, revision, output, report)
                print(f"PASS list UI {revision} {width}x{height} {lang} {theme}", flush=True)
        if "head" in revisions:
            check_shared_rule_dialogs(browser, output, report)
            print("PASS shared address-book Rules dialog table IDs (admin/personal, two records each)", flush=True)
    if output:
        (output / "geometry.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
    print(f"PASS list UI selection matrix: {len(report)} rendered lists, mock API only", flush=True)


if __name__ == "__main__":
    main()
