"""Rendered Server Config / Commands acceptance matrix, with mock API only.

Run tests/admin_ui_browser.sh after building both UI bundles as usual.
Optional DESKFORGE_VISUAL_OUTPUT=<directory> saves full-page PNGs and a
geometry report; DESKFORGE_VISUAL_BASE_DIST=<built base admin-ui/dist>
also captures the old layout with identical fixtures (a base bundle older
than the settings editor is checked against the read-only page it renders).
No live server access.
"""
import functools
import json
import os
import re
import subprocess
from pathlib import Path

from playwright.sync_api import expect, sync_playwright
from admin_ui_browser import BASE, require
from admin_ui_fixtures import command_request, command_responses, mock_sidebar_api


LOCALES = {
    "en": ("en-US", "en.json"),
    "ru": ("ru-RU", "ru.json"),
    "zh-CN": ("zh-CN", "zh_CN.json"),
}
CATALOG = Path(__file__).resolve().parents[1] / "admin-ui/src/utils/i18n"
SETTINGS_MODULE = Path(__file__).resolve().parents[1] / "admin-ui/src/views/server/productSettings.mjs"
GROUPS = (
    "ProductGeneral", "ProductConnection", "ProductSecurity",
    "ProductIntegrations", "ProductLDAP", "ProductBuilder",
)
VIEWPORTS = [(1280, 800), (1920, 1080), (3440, 1440)]
# Narrow layouts and a 640 CSS-pixel effective width (1280 at 200% zoom).
NARROW = [(390, 844, "ru", "light"), (768, 900, "zh-CN", "dark"),
          (640, 400, "en", "light")]


@functools.lru_cache
def setting_names():
    """Setting names from the Admin UI definitions, the editor's source of truth.

    The module is plain data, so importing it with Node is authoritative; a
    hand-maintained copy in this test could silently drift from the editor.
    """
    script = ("import(process.argv[1]).then(module => process.stdout.write("
              "JSON.stringify(module.settingFields.map(field => field.name))))")
    result = subprocess.run(
        ["node", "--input-type=module", "-e", script, SETTINGS_MODULE.as_uri()],
        capture_output=True, text=True, check=True)
    return tuple(json.loads(result.stdout))


def visual_settings():
    values = {
        "admin.title": "DeskForge",
        "app.web-client": 1,
        "app.show-swagger": 1,
        "rustdesk.id-server": "id.example.net:21116",
        "rustdesk.api-server": "https://desk.example.net",
        "rustdesk.ws-proxy": False,
        "rustdesk.ws-host": "wss://desk.example.net:21118",
        "gin.trust-proxy": "192.0.2.0/24,198.51.100.27",
        "app.register": False,
        "app.require-admin-mfa": True,
        "app.captcha-threshold": 3,
        "app.ban-threshold": 10,
        "app.token-expire": "168h0m0s",
        "proxy.enable": True,
        "proxy.host": "http://proxy.example.net:3128",
        "ldap.enable": False,
        "ldap.url": "ldaps://directory.example.net:636",
        "ldap.base-dn": "dc=example,dc=net",
        "ldap.bind-dn": "cn=deskforge,ou=services,dc=example,dc=net",
        "ldap.bind-password": True,
        "ldap.user.base-dn": "ou=people,dc=example,dc=net",
        "ldap.user.allow-group": "cn=remote-access,ou=groups,dc=example,dc=net",
        "ldap.user.admin-group": "cn=remote-admins,ou=groups,dc=example,dc=net",
        "ldap.user.sync": True,
        "ldap.user.filter": "(objectClass=person)",
        "ldap.user.username": "uid",
        "ldap.user.email": "mail",
        "ldap.user.first-name": "givenName",
        "ldap.user.last-name": "sn",
        "ldap.user.enable-attr": "userAccountControl",
        "ldap.user.enable-attr-value": "1",
        "rustdesk.public-id-server": "id.example.net:21116",
        "rustdesk.public-relay-server": "relay.example.net:21117",
        "rustdesk.public-api-server": "https://desk.example.net",
    }
    rows = []
    for name, value in values.items():
        locked = name == "rustdesk.public-api-server"
        saved = name == "admin.title"
        source = "deployment" if locked else "override" if saved else "env"
        row = dict(name=name, value=value, desired=value, source=source,
                   desired_source=source, fallback=value, fallback_source="env",
                   locked=locked, saved=saved, pending=False)
        if name == "ldap.bind-password":
            row["secret"] = True
        if name == "app.captcha-threshold":
            row.update(desired=5, desired_source="override", saved=True, pending=True)
        rows.append(row)
    return dict(settings=rows, generation="visual-fixture", restart_available=True, domain="")


def visual_api(route):
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    if path == "config/product_settings":
        data = visual_settings()
    elif path == "rustdesk/cmdList":
        data = {"list": [
            {"id": 0, "cmd": "h", "alias": "help", "option": "", "target": "21115", "explain": "Help"},
            {"id": 0, "cmd": "u", "alias": "usage", "option": "", "target": "21117", "explain": "Usage"},
        ], "total": 2}
    elif path == "rustdesk/sendCmd":
        payload = command_request(route)
        require(not payload.get("option"), "visual capture must not mutate native state")
        # Start from the shared native wire fixtures so every command they
        # define is answered (older base bundles send more commands), then
        # override only the responses this matrix inspects.
        results = command_responses(payload["target"])
        results.update({
            "rsc": '{"servers":["relay.example.net:21117"],"locked":true}',
            "aur": "ALWAYS_USE_RELAY: false",
            "ml": "MUST_LOGIN: true",
            "blocklist": "192.0.2.14\n198.51.100.27",
            "blacklist": "203.0.113.8",
            "u": "192.0.2.14: 30s 1420.00MB 128kb/s 41kb/s 52kb/s\n198.51.100.27: 60s 840.00MB 96kb/s 28kb/s 31kb/s\n",
        })
        data = results.get(payload["cmd"], "")
    else:
        mock_sidebar_api(route, swagger=1, web_client=1)
        return
    route.fulfill(json={"code": 0, "data": data})


def capture(page, label, revision, output, report):
    page.evaluate("window.scrollTo(0, 0)")
    page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
    geometry = page.evaluate("""() => {
        const root = document.documentElement, main = document.querySelector('.app-main')
        const column = Array.from(main.querySelectorAll('.server-config, .server-control-page, .devices-page')).find(el => el.getClientRects().length)
        const mainStyle = getComputedStyle(main)
        const contentLeft = main.getBoundingClientRect().left + main.clientLeft + parseFloat(mainStyle.paddingLeft)
        const contentWidth = main.clientWidth - parseFloat(mainStyle.paddingLeft) - parseFloat(mainStyle.paddingRight)
        const header = column?.querySelector('.page-header')
        const tabs = column?.querySelector('.product-settings-tabs, .server-command-tabs')
        const row = Array.from(document.querySelectorAll('.setting-row')).find(item => item.querySelector('.el-input') && item.getBoundingClientRect().width > 0)
        const rowLabel = row?.querySelector('.setting-label'), rowInput = row?.querySelector('.el-input')
        const bar = document.querySelector('.product-change-bar')
        const barApply = bar?.querySelector('.product-actions .el-button--primary')
        const policy = document.querySelector('.command-policies .command-panel')
        const policyTitle = policy?.querySelector('.card-title'), policyInput = policy?.querySelector('.el-input')
        const blocked = document.querySelector('.command-list-grid .command-panel')
        const blockedTitle = blocked?.querySelector('.card-title'), blockedRefresh = blocked?.querySelector('button')
        const visible = el => !!el && getComputedStyle(el).display !== 'none' && el.getClientRects().length > 0
        const usageViews = document.querySelector('.usage-views')
        const legacyTable = document.querySelector('.command-panel .data-table')
        const usage = usageViews ? usageViews.closest('.command-panel') : legacyTable?.closest('.command-panel')
        const table = usage?.querySelector('.data-table')
        const records = usage?.querySelector('.usage-records') || usage?.querySelector('.usage-record-view')
        const presentation = !usage ? null : visible(records) ? 'records' : visible(table) ? 'table' : null
        const presentationElement = presentation === 'records' ? records : presentation === 'table' ? table : null
        const width = el => { const w = el?.getBoundingClientRect().width || 0; return w > 0 ? w : null }
        const gap = (from, to) => width(from) && width(to) ? to.getBoundingClientRect().x - from.getBoundingClientRect().x : null
        const actionGap = width(blockedTitle) && width(blockedRefresh) ? blockedRefresh.getBoundingClientRect().x - blockedTitle.getBoundingClientRect().right : null
        return {
            pageOverflow: root.scrollWidth - root.clientWidth,
            mainOverflow: main.scrollWidth - main.clientWidth,
            columnWidth: width(column),
            columnLeft: column?.getBoundingClientRect().left,
            contentWidth,
            contentLeft,
            headerWidth: width(header),
            headerLeft: header?.getBoundingClientRect().left,
            tabsWidth: width(tabs),
            rowWidth: width(row),
            labelToInput: gap(rowLabel, rowInput),
            changeBarSpan: gap(bar?.querySelector('h2'), barApply),
            policyWidth: width(policy),
            policyGap: gap(policyTitle, policyInput),
            blockedWidth: width(blocked),
            blockedActionGap: actionGap,
            usageWidth: width(usage),
            usagePresentation: presentation,
            usagePresentationWidth: width(presentationElement),
            usageTableWidth: visible(table) ? width(table) : null,
            usageRecordsWidth: visible(records) ? width(records) : null,
        }
    }""")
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
                abs(geometry["headerLeft"] - geometry["contentLeft"]) <= 2 and
                (geometry["tabsWidth"] is None or abs(geometry["tabsWidth"] - geometry["contentWidth"]) <= 2),
                f"{label}: header or tabs do not align with the workspace {geometry}")
        if geometry["rowWidth"] is not None:
            require(geometry["rowWidth"] <= 1080 and geometry["labelToInput"] <= 700 and
                    geometry["changeBarSpan"] <= 1080,
                    f"{label}: unbounded settings row {geometry}")
        if geometry["policyWidth"] is not None:
            require(geometry["policyWidth"] <= 1080 and geometry["policyGap"] <= 600 and
                    geometry["blockedWidth"] <= 562,
                    f"{label}: unbounded command policy {geometry}")
        if geometry["blockedWidth"] is not None:
            require(geometry["blockedActionGap"] <= geometry["blockedWidth"] * 0.85,
                    f"{label}: detached IP actions {geometry}")
        if geometry["usageWidth"] is not None:
            require(geometry["usageWidth"] >= geometry["columnWidth"] - 44 and
                    geometry["usagePresentation"] is not None and
                    geometry["usagePresentationWidth"] is not None and
                    abs(geometry["usagePresentationWidth"] - geometry["usageWidth"]) <= 2,
                    f"{label}: usage not full width of shared workspace {geometry}")


def check_contextual_help(page, editor, translate, label, revision, output, report, touch):
    row = editor.locator(".setting-row").filter(
        has=page.locator('[id="product-app.web-client"]'))
    expect(row).to_be_visible()
    hint = row.locator(".info-hint__trigger")
    if not hint.count():
        # Legacy disclosure rendered by base revisions older than the contextual hints.
        details = row.locator("details.setting-details")
        require(details.count(), f"{label} {revision}: app.web-client has no contextual help control")
        details.locator("summary").click()
        expect(details).to_contain_text(translate("ProductWebClientHelp"))
        capture(page, label + "-config-help", revision, output, report)
        details.locator("summary").click()
        return

    popup = page.locator(".info-hint-popper:visible")
    expect(hint).to_be_visible()
    expect(hint).to_have_accessible_name(
        translate("ConfigWebClient") + ": " + translate("ProductFieldDetails"))
    target = hint.bounding_box()
    require(target["width"] >= 24 and target["height"] >= 24, "contextual help target too small")

    def verify_open():
        expect(popup).to_be_visible()
        expect(popup).to_contain_text(translate("ProductWebClientHelp"))
        expect(popup).to_contain_text(translate("ProductSourceEnv"))

    def verify_described():
        # Element Plus assigns the popper id while the tooltip opens, so an id
        # captured earlier can be stale or absent. Retry on the live attribute,
        # then prove it points at the visible info-hint popper.
        expect(hint).to_have_attribute("aria-describedby", popup.get_attribute("id"))

    if touch:
        hint.tap()
        verify_open()
        capture(page, label + "-config-help", revision, output, report)
        page.locator(".page-header h1").tap()
        expect(popup).to_have_count(0)
        return

    hint.hover()
    verify_open()
    popup.hover()
    # Remain visible beyond the configured 150 ms leave delay.
    page.wait_for_timeout(300)
    expect(popup).to_be_visible()
    capture(page, label + "-config-help", revision, output, report)
    # The tooltip must close on Escape without consuming the event globally.
    page.evaluate("""() => {
        window.hintEscapeSeen = false;
        document.addEventListener('keydown', e => {
            if (e.key === 'Escape') window.hintEscapeSeen = true;
        }, { once: true });
    }""")
    page.keyboard.press("Escape")
    expect(popup).to_have_count(0)
    require(page.evaluate("window.hintEscapeSeen"), "tooltip swallowed Escape")
    page.mouse.move(0, 0)
    hint.focus()
    verify_open()
    verify_described()
    page.keyboard.press("Escape")
    expect(popup).to_have_count(0)
    expect(hint).to_be_focused()


def capture_pending_commands(page, controls, revision, output, held_commands, pending):
    """Two representative held-request states, identical fixtures on base/head."""
    for command, count, label, panel, button in (
        ("h", 2, "check-availability", controls.locator(".mb-15[role=status]"),
         controls.get_by_role("button", name="Check availability", exact=True)),
        ("aur", 1, "runtime-refresh",
         controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Always use relay")),
         controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Always use relay"))
         .get_by_role("button", name="Refresh", exact=True)),
    ):
        held_commands.add(command)
        try:
            button.click()
            expect(button).to_be_disabled()
            for _ in range(200):
                if len(pending) == count:
                    break
                page.wait_for_timeout(10)
            require(len(pending) == count, f"{revision} {label}: requests were not held")
            page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
            panel.screenshot(path=str(output / f"{revision}-review-{label}-pending.png"), animations="disabled")
        finally:
            held_commands.discard(command)
            while pending:
                visual_api(pending.pop(0))
        expect(button).to_be_enabled()
        page.wait_for_load_state("networkidle")


def check_context(browser, width, height, lang, theme, revision, output, report):
    locale, filename = LOCALES[lang]
    catalog = json.loads((CATALOG / filename).read_text(encoding="utf-8"))
    translate = lambda key: catalog[key]["One"]
    label = f"{width}x{height}-{lang}-{theme}"
    prefix = BASE + ("/base/admin/" if revision == "base" else "/admin/")
    touch = width == 390
    with browser.new_context(locale=locale, viewport={"width": width, "height": height},
                             color_scheme=theme, has_touch=touch) as context:
        context.set_default_timeout(15000)
        held_commands = set()
        pending = []

        def route_api(route):
            if "/rustdesk/sendCmd" in route.request.url:
                payload = command_request(route)
                if payload["cmd"] in held_commands and not payload.get("option"):
                    pending.append(route)
                    return
            visual_api(route)

        context.route("**/api/admin/**", route_api)
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            f"localStorage.setItem('lang', {json.dumps(lang)});"
            f"localStorage.setItem('theme-mode', {json.dumps(theme)});")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(prefix + "#/admin/server/config", wait_until="domcontentloaded")
        editor = page.locator(".product-settings")
        legacy_config = page.locator(".server-config .el-descriptions").first
        # Base bundles can predate the product settings editor; wait until
        # either generation has actually rendered before choosing the contract.
        surface = page.wait_for_function("""() => {
            if (document.querySelector('.product-settings .setting-row')) return 'editor'
            if (document.querySelector('.server-config .el-descriptions')) return 'legacy'
            return false
        }""").json_value()
        page.wait_for_load_state("networkidle")
        if surface == "editor":
            expect(editor.locator(".setting-row")).to_have_count(len(setting_names()))
            if revision == "head":
                require(page.evaluate("document.documentElement.lang") == lang,
                        f"{label}: html lang {page.evaluate('document.documentElement.lang')!r} != {lang!r}")
                expect(editor.get_by_role("tablist")).to_have_accessible_name(translate("ServerConfig"))
            if revision == "head" or editor.get_by_role("tab").count() == len(GROUPS):
                expect(editor.get_by_role("tab")).to_have_count(6)
                for key in GROUPS:
                    tab = editor.get_by_role("tab", name=re.compile("^" + re.escape(translate(key))))
                    tab.click()
                    expect(tab).to_have_attribute("aria-selected", "true")
                    if key == "ProductLDAP":
                        mapping = editor.locator(".settings-mapping")
                        expect(mapping.locator("summary").first).to_be_visible()
                        mapping.locator("summary").first.focus()
                        page.keyboard.press("Enter")
                        expect(mapping).to_have_attribute("open", "")
                    if revision == "head" and key == "ProductConnection":
                        timezone = editor.locator(".page-section").filter(
                            has=page.locator(".page-section__title", has_text=translate("ProductServerTimezone")))
                        expect(timezone).to_be_visible()
                        expect(timezone.locator(".server-timezone")).to_contain_text("UTC")
                        expect(timezone.locator(".server-timezone__meta")).to_have_text("UTC · UTC+00:00")
                        expect(timezone.locator("input, select, button, textarea")).to_have_count(0)
                    capture(page, label + "-config-" + key, revision, output, report)
                    if key == "ProductGeneral" and (width == 1280 or touch):
                        check_contextual_help(page, editor, translate, label, revision, output, report, touch)
            else:
                capture(page, label + "-config", revision, output, report)
        else:
            # The read-only Server Config page of an older base bundle: it has
            # no editor contract, but it must still render the mocked values.
            require(revision == "base", f"{label}: product settings editor did not render")
            expect(legacy_config).to_be_visible()
            expect(legacy_config).to_contain_text("old.example")
            expect(legacy_config).to_contain_text("public-key")
            capture(page, label + "-config", revision, output, report)
        page.goto(prefix + "#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        expect(controls).to_be_visible()
        if surface == "editor":
            expect(controls.locator(".usage-views, .command-panel .data-table").first).to_contain_text("192.0.2.14")
        else:
            expect(controls.locator(".data-table:visible").first).to_be_visible()
        page.wait_for_load_state("networkidle")
        if revision == "head":
            expect(controls.get_by_role("tablist")).to_have_accessible_name(translate("ServerCommands"))
            if width >= 1280:
                header_cell = controls.locator(".usage-table-view th.el-table__cell > .cell").first
                expect(header_cell).to_be_visible()
                header_style = header_cell.evaluate("""el => {
                    const cs = getComputedStyle(el)
                    return { overflowWrap: cs.overflowWrap, wordBreak: cs.wordBreak, maxHeight: cs.maxHeight }
                }""")
                require(header_style == {"overflowWrap": "normal", "wordBreak": "normal", "maxHeight": "32px"},
                        f"{label}: usage table header contract changed {header_style}")
            else:
                records = controls.locator(".usage-records")
                expect(records).to_be_visible()
                localized = [translate(key) for key in (
                    "CommandUsageIp", "CommandUsageTime", "CommandUsageTotal",
                    "CommandUsageHighest", "CommandUsageAvg", "CommandUsageSpeed",
                )]
                labels = records.locator("dt").all_inner_texts()
                require(labels[:6] == localized,
                        f"{label}: usage records lost localized labels {labels[:6]} != {localized}")
        capture(page, label + "-commands-simple", revision, output, report)
        if output and surface == "editor" and (width, height, lang, theme) == (1280, 800, "en", "light"):
            capture_pending_commands(page, controls, revision, output, held_commands, pending)
        controls.get_by_role("tab", name=translate("Advanced"), exact=True).click()
        expect(controls.get_by_text(translate("CommandCatalog"), exact=True)).to_be_visible()
        capture(page, label + "-commands-advanced", revision, output, report)
        # A regular data-management page in the same shell is the wide-screen reference.
        if width >= 1280:
            page.goto(prefix + "#/admin/devices", wait_until="domcontentloaded")
            expect(page.locator(".devices-page")).to_be_visible()
            if revision == "head":
                expect(page.locator(".devices-page .page-header")).to_be_visible()
            page.wait_for_load_state("networkidle")
            capture(page, label + "-devices-reference", revision, output, report)
        require(not pageerrors, f"{label} {revision}: {pageerrors}")


def main():
    definitions = set(setting_names())
    fixture = {row["name"] for row in visual_settings()["settings"]}
    require(fixture == definitions,
            f"visual settings fixture drifted from the Admin UI definitions: {sorted(fixture ^ definitions)}")
    output = Path(os.environ["DESKFORGE_VISUAL_OUTPUT"]) if os.environ.get("DESKFORGE_VISUAL_OUTPUT") else None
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
                print(f"PASS server UI {revision} {width}x{height} {lang} {theme}", flush=True)
    if output:
        (output / "geometry.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
    print(f"PASS server UI matrix: {len(report)} rendered views, mock API only", flush=True)


if __name__ == "__main__":
    main()
