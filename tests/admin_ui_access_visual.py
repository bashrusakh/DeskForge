"""Rendered Access Control and Device Tokens acceptance matrix, mock API only.

Run tests/admin_ui_browser.sh after building the UI bundles as usual.
Optional DESKFORGE_VISUAL_OUTPUT=<directory> saves full-page PNGs and a
geometry report under <directory>/access; DESKFORGE_VISUAL_BASE_DIST=<built
base admin-ui/dist> also captures the base pages with identical fixtures. A
base bundle older than these routes is checked against the fallback it
actually renders (404 page, dashboard redirect or the bare router view) and
recorded as legacy, never assumed to pass. No live server access.
"""
import json
import os
import re
from pathlib import Path

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright
from admin_ui_browser import BASE, contrast, require, require_contrast
from admin_ui_fixtures import (ACCESS_GROUPS, ACCESS_REPORT, ACCESS_RULES, ACCESS_USERS,
                              DEVICE_TOKENS, mock_access_api)
from admin_ui_server_visual import CATALOG, LOCALES, NARROW, VIEWPORTS


REPORT_COUNT_KEYS = (
    ("total", "AccessCountTotal"),
    ("assigned_verified", "AssignedVerified"),
    ("assigned_unverified", "AssignedUnverified"),
    ("group_assigned", "GroupAssigned"),
    ("unassigned", "AccessCountUnassigned"),
    ("hbbs_disabled", "HbbsDisabled"),
)
TOKEN_HEADER_KEYS = {
    "legacy": (
        "Name", "DeviceTokenScopes", "DeviceTokenCreatedBy", "DeviceTokenExpiresAt",
        "Status", "DeviceTokenLastUsed", "Actions",
    ),
    "current": (
        "Name", "Status", "DeviceTokenScopes", "DeviceTokenCreatedBy",
        "DeviceTokenLastUsed", "DeviceTokenExpiresAt", "Actions",
    ),
}
TIME = re.compile(r"\b\d{2}:\d{2}:\d{2}\b")


def format_message(template, **values):
    message = template
    for key, value in values.items():
        message = message.replace("{" + key + "}", str(value))
    return message


def capture(page, label, revision, output, report, column_selector):
    """Record workspace-relative geometry and optionally save the screenshot."""
    page.evaluate("window.scrollTo(0, 0)")
    page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
    geometry = page.evaluate("""selector => {
        const root = document.documentElement, main = document.querySelector('.app-main')
        const column = document.querySelector(selector)
        const width = el => { const w = el?.getBoundingClientRect().width || 0; return w > 0 ? w : null }
        if (!main) {
            return { pageOverflow: root.scrollWidth - root.clientWidth, mainOverflow: null,
                     columnWidth: width(column), columnLeft: column?.getBoundingClientRect().left ?? null,
                     contentWidth: null, contentLeft: null, headerWidth: null, headerLeft: null }
        }
        const mainStyle = getComputedStyle(main)
        const contentLeft = main.getBoundingClientRect().left + main.clientLeft + parseFloat(mainStyle.paddingLeft)
        const contentWidth = main.clientWidth - parseFloat(mainStyle.paddingLeft) - parseFloat(mainStyle.paddingRight)
        const header = column?.querySelector('.page-header')
        return {
            pageOverflow: root.scrollWidth - root.clientWidth,
            mainOverflow: main.scrollWidth - main.clientWidth,
            columnWidth: width(column),
            columnLeft: column?.getBoundingClientRect().left ?? null,
            contentWidth, contentLeft,
            headerWidth: width(header),
            headerLeft: header?.getBoundingClientRect().left ?? null,
        }
    }""", column_selector)
    report.append(dict(label=label, revision=revision, **geometry))
    if output:
        page.screenshot(path=str(output / (revision + "-" + label + ".png")),
                        full_page=True, animations="disabled")
    if revision == "head":
        require(geometry["pageOverflow"] <= 1 and geometry["mainOverflow"] <= 1,
                f"{label}: horizontal overflow {geometry}")
        require(geometry["columnWidth"] is not None and
                abs(geometry["columnWidth"] - geometry["contentWidth"]) <= 2 and
                abs(geometry["columnLeft"] - geometry["contentLeft"]) <= 2,
                f"{label}: page does not fill the shared workspace {geometry}")
        require(geometry["headerWidth"] is not None and
                abs(geometry["headerWidth"] - geometry["contentWidth"]) <= 2 and
                abs(geometry["headerLeft"] - geometry["contentLeft"]) <= 2,
                f"{label}: header does not align with the workspace {geometry}")


def open_surface(page, prefix, route, ready_selector):
    """Open route and classify what actually rendered, including old bases."""
    page.goto(prefix + "#" + route, wait_until="domcontentloaded")
    try:
        return page.wait_for_function("""selector => {
            if (document.querySelector(selector)) return 'ready'
            if (document.querySelector('.not-found-page')) return 'missing'
            if (document.querySelector('.dashboard')) return 'redirected'
            if (document.querySelector('.login-card')) return 'login'
            if (document.querySelector('.app-main')?.children.length) return 'other'
            return false
        }""", arg=ready_selector).json_value()
    except PlaywrightTimeoutError:
        return "other"


def legacy_surface(page, outcome, revision, label, output, report, column_selector):
    """An older base without the route: verify and record the fallback it renders."""
    require(revision == "base", f"{label}: page did not render")
    if outcome == "missing":
        expect(page.locator(".not-found-page")).to_be_visible()
    elif outcome == "redirected":
        expect(page.locator(".dashboard")).to_be_visible()
    elif outcome == "login":
        expect(page.locator(".login-card .login-form")).to_be_visible()
    else:
        # Very old bundles can leave the router view empty; the shell must still render.
        shell = page.locator(".app-main:visible, .login-card:visible")
        require(shell.count() > 0, f"{label}: base rendered neither the app shell nor the login form")
        expect(shell.first).to_be_visible()
    capture(page, label + "-unavailable", revision, output, report, column_selector)
    report[-1].update(legacy=True, rendered=outcome)


def check_access(page, translate, revision, label, output, report):
    access = page.locator(".access-page")
    expect(access).to_be_visible()
    expect(access.locator(".page-header h1")).to_have_text(translate("AccessControl"))
    sections = access.locator(".page-section")
    expect(sections).to_have_count(4)
    expect(access.locator(".page-section__title")).to_have_text([
        translate("AccessPolicy"), translate("AccessUserGroupRules"),
        translate("AccessDeviceGroupGrants"), translate("AccessReport"),
    ])
    policy, rules, grants, report_section = (sections.nth(index) for index in range(4))

    expect(policy.locator(".mode-select")).to_contain_text(translate("UnassignedModeLoggedIn"))
    switches = policy.get_by_role("switch")
    expect(switches).to_have_count(2)
    expect(switches.nth(0)).to_have_attribute("aria-checked", "true")
    expect(switches.nth(1)).to_have_attribute("aria-checked", "true")
    expect(switches.nth(1)).to_be_disabled()
    expect(policy).to_contain_text(translate("SwitchBypassReadOnly"))

    rule_rows = rules.locator(".el-table__body-wrapper tbody tr")
    expect(rule_rows).to_have_count(len(ACCESS_RULES["list"]))
    expect(rule_rows.first).to_contain_text(ACCESS_GROUPS[0]["name"])
    expect(rule_rows.first).to_contain_text(ACCESS_GROUPS[1]["name"])
    expect(rule_rows.first).to_contain_text("2026")
    expect(rule_rows.first).to_contain_text("10:00:00")

    grant_rows = grants.locator(".el-table__body-wrapper tbody tr")
    expect(grant_rows).to_have_count(2)
    expect(grant_rows.first).to_contain_text("Workstations")
    expect(grant_rows.first).to_contain_text(ACCESS_USERS[1]["username"])
    expect(grant_rows.nth(1)).to_contain_text("Lab")
    expect(grant_rows.nth(1)).to_contain_text(ACCESS_GROUPS[2]["name"])
    expect(grant_rows.locator(".el-tag").filter(has_text=translate("User"))).to_have_count(1)
    expect(grant_rows.locator(".el-tag").filter(has_text=translate("Group"))).to_have_count(1)

    summary = report_section.locator(".report-summary")
    expect(summary).to_contain_text(translate("MustLogin"))
    expect(summary.locator(".el-tag").first).to_have_text(translate("MustLoginOn"))
    expect(summary).to_contain_text(translate("UnassignedModeLoggedIn"))
    expect(summary).to_contain_text(translate("AccessModeStored"))
    unverified = report_section.locator(".report-unverified")
    expect(unverified.locator(".el-table__body-wrapper tbody tr")).to_have_count(1)
    expect(unverified).to_contain_text(ACCESS_REPORT["unverified"]["list"][0]["id"])
    expect(unverified).to_contain_text(ACCESS_REPORT["unverified"]["list"][0]["before"])
    expect(unverified).to_contain_text(ACCESS_REPORT["unverified"]["list"][0]["after"])

    if revision == "head":
        expected_resize_columns = (
            (rules.locator(".data-table"), "access.user-group-rules",
             {"slot:from", "slot:to", "prop:created_at"}),
            (grants.locator(".data-table"), "access.device-group-grants",
             {"slot:deviceGroup", "slot:granteeType", "slot:grantee", "prop:created_at"}),
            (unverified.locator(".data-table"), "access.unverified-report",
             {"prop:id", "prop:user_id", "slot:before", "slot:after", "slot:guid"}),
        )
        for table, table_id, expected_columns in expected_resize_columns:
            resizers = table.locator(f'.data-table__resize[data-resize-table="{table_id}"]')
            actual_columns = {button.get_attribute("data-column-resize") for button in resizers.all()}
            require(actual_columns == expected_columns,
                    f"{label}: {table_id} resizable data columns {actual_columns} != {expected_columns}")
        wrapped = unverified.locator(".el-table__body td.data-table__cell--wrap")
        expect(wrapped).to_have_count(2)
        for cell in wrapped.all():
            style = cell.locator(".cell").evaluate(
                "el => ({ whiteSpace: getComputedStyle(el).whiteSpace })")
            require(style["whiteSpace"] == "normal",
                    f"{label}: unverified consequence does not wrap: {style}")
        after = unverified.locator(".consequence--after").first
        expect(after).to_be_visible()
        require_contrast(contrast(after), f"{label}: unverified consequence contrast")
        expect(switches.nth(0)).to_be_enabled()
        require(policy.locator(".el-form-item__label").all_inner_texts() == [
            translate("UnassignedMode"), translate("RequireDeployment"), translate("SwitchBypass"),
        ], f"{label}: policy field labels changed")
        expect(policy.get_by_role("button", name=translate("Save"), exact=True)).to_be_visible()
        expect(rules.locator(".page-section__footer .el-pagination")).to_have_count(1)
        expect(grants.locator(".page-section__footer .el-pagination")).to_have_count(1)
        expect(report_section.locator(".el-pagination")).to_have_count(1)
        counts = {}
        for item in report_section.locator(".report-count").all():
            counts[item.locator(".report-count__label").inner_text()] = \
                item.locator(".report-count__value").inner_text()
        expected = {translate(key): str(ACCESS_REPORT["counts"][field])
                    for field, key in REPORT_COUNT_KEYS}
        require(counts == expected, f"{label}: report counts {counts} != {expected}")


def check_tokens(page, translate, revision, label, output, report):
    tokens = page.locator(".device-token-page")
    expect(tokens).to_be_visible()
    expect(tokens.locator(".page-header h1")).to_have_text(translate("DeviceTokens"))
    expect(tokens.locator(".page-section__subtitle")).to_have_text(
        format_message(translate("RecordCount"), count=len(DEVICE_TOKENS["list"])))
    if revision == "head":
        order_note = tokens.locator(".device-token-order-note")
        expect(order_note).to_be_visible()
        expect(order_note).to_have_text(translate("DeviceTokenNewestFirst"))
        expect(tokens.locator(".page-section__header .device-token-order-note")).to_have_count(0)
        require(order_note.evaluate("el => el.matches('p.device-token-order-note') && !el.hasAttribute('tabindex') && !el.closest('button, a, input, select, textarea')"),
                f"{label}: device token order note is interactive")
        require_contrast(contrast(order_note), f"{label}: device token order note contrast")
    table = tokens.locator(".data-table")
    header_cells = table.locator("th .cell")
    if revision == "head":
        header_keys = TOKEN_HEADER_KEYS["current"]
        headers = [translate(key) for key in header_keys]
        expect(header_cells).to_have_text(headers)
    else:
        allowed_orders = [
            [translate(key) for key in keys] for keys in TOKEN_HEADER_KEYS.values()
        ]
        try:
            page.wait_for_function("""allowed => {
                const labels = Array.from(
                    document.querySelectorAll('.device-token-page .data-table th .cell'),
                    cell => cell.innerText.trim());
                return allowed.some(order => labels.length === order.length &&
                    labels.every((label, index) => label === order[index]));
            }""", arg=allowed_orders)
        except PlaywrightTimeoutError as error:
            actual = [text.strip() for text in header_cells.all_inner_texts()]
            raise AssertionError(
                f"{label}: token header order {actual} matches neither legacy nor current order"
            ) from error
        headers = [text.strip() for text in header_cells.all_inner_texts()]
        matched = next(
            (name for name, keys in TOKEN_HEADER_KEYS.items()
             if headers == [translate(key) for key in keys]),
            None)
        require(matched is not None,
                f"{label}: token header order {headers} matches neither legacy nor current order")
        header_keys = TOKEN_HEADER_KEYS[matched]
    rows = table.locator(".el-table__body-wrapper tbody tr")
    expect(rows).to_have_count(len(DEVICE_TOKENS["list"]))
    by_name = {row.locator("td").first.inner_text().strip(): row for row in rows.all()}
    require(set(by_name) == {token["name"] for token in DEVICE_TOKENS["list"]},
            f"{label}: token rows lost names: {sorted(by_name)}")

    column = {key: index for index, key in enumerate(header_keys)}
    active = by_name["CI deploy token"]
    expect(active.locator("td").nth(column["DeviceTokenCreatedBy"])).to_have_text(
        ACCESS_USERS[0]["username"])
    expect(active.locator("td").nth(column["DeviceTokenExpiresAt"])).to_have_text(
        translate("DeviceTokenNever"))
    expect(active.locator("td").nth(column["DeviceTokenLastUsed"])).to_contain_text("2026")
    expect(active.locator("td").nth(column["DeviceTokenLastUsed"])).to_contain_text(TIME)
    expired = by_name["Expired bootstrap"]
    expect(expired.locator("td").nth(column["DeviceTokenExpiresAt"])).to_contain_text("2020")
    expect(expired.locator("td").nth(column["DeviceTokenExpiresAt"])).to_contain_text(TIME)
    expect(expired.locator("td").nth(column["DeviceTokenLastUsed"])).to_have_text(
        translate("DeviceTokenNever"))
    revoked = by_name["Old operator token"]
    expect(revoked.locator("td").nth(column["DeviceTokenExpiresAt"])).to_have_text(
        translate("DeviceTokenNever"))

    text = tokens.inner_text()
    require("dfd_" not in text, f"{label}: device token secret rendered in the table")
    require(not re.search(r"\b[0-9a-f]{64}\b", text), f"{label}: token hash rendered in the table")
    require("Secret" not in headers and "Token hash" not in headers,
            f"{label}: a secret column was added to the token table")

    if revision == "head":
        expect(active.locator(".el-tag")).to_have_text([
            translate("DeviceTokenActive"),
            translate("DeviceTokenScopeDevicesRead"), translate("DeviceTokenScopeDevicesWrite"),
        ])
        expect(expired.locator(".el-tag").first).to_have_text(translate("DeviceTokenExpired"))
        expect(revoked.locator(".el-tag").first).to_have_text(translate("DeviceTokenRevoked"))
        # Only row actions count here; cell text disclosures are separate controls.
        expect(active.locator(".row-actions button")).to_have_count(1)
        expect(expired.locator(".row-actions button")).to_have_count(1)
        expect(revoked.locator(".row-actions button")).to_have_count(0)


def check_context(browser, width, height, lang, theme, revision, output, report):
    locale, filename = LOCALES[lang]
    catalog = json.loads((CATALOG / filename).read_text(encoding="utf-8"))
    translate = lambda key: catalog[key]["One"]
    suffix = f"{width}x{height}-{lang}-{theme}"
    prefix = BASE + ("/base/admin/" if revision == "base" else "/admin/")
    with browser.new_context(locale=locale, viewport={"width": width, "height": height},
                             color_scheme=theme) as context:
        context.set_default_timeout(15000)
        context.route("**/api/admin/**", lambda route: mock_access_api(route))
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            f"localStorage.setItem('lang', {json.dumps(lang)});"
            f"localStorage.setItem('theme-mode', {json.dumps(theme)});")
        for route, selector, label, check in (
            ("/admin/access", ".access-page", suffix + "-access", check_access),
            ("/admin/device-tokens", ".device-token-page", suffix + "-device-tokens", check_tokens),
        ):
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            try:
                outcome = open_surface(page, prefix, route, selector)
                if outcome == "ready":
                    check(page, translate, revision, label, output, report)
                    capture(page, label, revision, output, report, selector)
                else:
                    legacy_surface(page, outcome, revision, label, output, report, selector)
                require(not pageerrors, f"{revision} {label}: {pageerrors}")
            finally:
                page.close()


def check_exceptional(browser, revision, output, report):
    """Empty and unavailable states must read as unknown/error, never as zeros."""
    prefix = BASE + ("/base/admin/" if revision == "base" else "/admin/")
    catalog = json.loads((CATALOG / "en.json").read_text(encoding="utf-8"))
    say = lambda key: catalog[key]["One"]
    mode = {"override": None, "fail": None}

    def route_api(route):
        mock_access_api(route, override=mode["override"], fail=mode["fail"])

    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 800}) as context:
        context.set_default_timeout(15000)
        context.route("**/api/admin/**", route_api)
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            "localStorage.setItem('lang', 'en')")

        def exercise(route, selector, label, action):
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            try:
                outcome = open_surface(page, prefix, route, selector)
                if outcome == "ready":
                    action(page)
                    capture(page, label, revision, output, report, selector)
                else:
                    legacy_surface(page, outcome, revision, label, output, report, selector)
                require(not pageerrors, f"{label}: {pageerrors}")
            finally:
                page.close()

        def report_unavailable(page):
            section = page.locator(".access-page .page-section").nth(3)
            expect(section.locator(".inline-error")).to_contain_text(say("AccessReportUnavailable"))
            expect(section.locator(".report-count")).to_have_count(0)
            expect(section.locator(".report-summary")).to_have_count(0)
            expect(section).not_to_contain_text(say("AccessCountTotal"))

        mode["fail"] = {"access/report": (503, "HBBS MUST_LOGIN is unavailable")}
        exercise("/admin/access", ".access-page", "access-report-unavailable", report_unavailable)

        mode["fail"] = None
        mode["override"] = {
            "access/user_group_rule/list": {"list": [], "total": 0, "page": 1, "page_size": 10},
            "access/device_group_grant/list": {"list": [], "total": 0, "page": 1, "page_size": 10},
            "access/report": dict(
                ACCESS_REPORT,
                counts={field: 0 for field, _ in REPORT_COUNT_KEYS},
                unverified={"list": [], "total": 0, "page": 1, "page_size": 20}),
        }

        def empty_lists(page):
            sections = page.locator(".access-page .page-section")
            expect(sections.nth(1).locator(".data-table__empty")).to_contain_text(say("TableNoRecords"))
            expect(sections.nth(2).locator(".data-table__empty")).to_contain_text(say("TableNoRecords"))
            unverified = page.locator(".access-page .report-unverified")
            expect(unverified.locator(".data-table__empty")).to_contain_text(say("AccessNoUnverified"))
            expect(unverified.locator(".el-table__body-wrapper tbody tr")).to_have_count(0)

        exercise("/admin/access", ".access-page", "access-empty-lists", empty_lists)

        mode["override"] = None
        mode["fail"] = {"device_token/list": (500, "failed to load device tokens")}

        def token_unavailable(page):
            page_root = page.locator(".device-token-page")
            expect(page_root.locator(".page-section__subtitle")).to_have_text(say("RecordCountUnknown"))
            if revision == "head":
                expect(page_root.locator(".device-token-order-note")).to_be_visible()
                expect(page_root.locator(".device-token-order-note")).to_have_text(say("DeviceTokenNewestFirst"))
            expect(page_root.locator(".data-table__empty")).to_contain_text(say("FailedToLoad"))
            expect(page_root.locator(".el-table__body-wrapper tbody tr")).to_have_count(0)
            require(page_root.locator(".page-section__subtitle").inner_text() !=
                    format_message(say("RecordCount"), count=0),
                    "failed token list was presented as an empty list with a zero count")

        exercise("/admin/device-tokens", ".device-token-page", "device-tokens-unavailable", token_unavailable)

        mode["fail"] = None
        mode["override"] = {"device_token/list": {"list": [], "total": 0, "page": 1, "page_size": 10}}

        def token_empty(page):
            page_root = page.locator(".device-token-page")
            expect(page_root.locator(".page-section__subtitle")).to_have_text(
                format_message(say("RecordCount"), count=0))
            if revision == "head":
                expect(page_root.locator(".device-token-order-note")).to_be_visible()
                expect(page_root.locator(".device-token-order-note")).to_have_text(say("DeviceTokenNewestFirst"))
            expect(page_root.locator(".data-table__empty")).to_contain_text(say("TableNoRecords"))

        exercise("/admin/device-tokens", ".device-token-page", "device-tokens-empty", token_empty)


def main():
    raw = os.environ.get("DESKFORGE_VISUAL_OUTPUT")
    output = Path(raw) / "access" if raw else None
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
                print(f"PASS access UI {revision} {width}x{height} {lang} {theme}", flush=True)
            check_exceptional(browser, revision, output, report)
            print(f"PASS access exceptional states {revision}", flush=True)
    if output:
        (output / "geometry.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
    print(f"PASS access UI matrix: {len(report)} rendered views, mock API only", flush=True)


if __name__ == "__main__":
    main()
