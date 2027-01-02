"""Headless Chromium smoke test for the built admin UI served at /admin/.

Catches the blank-white-screen regression from issue #282 (Pinia 4 removed
the single-object defineStore({ id }) form, so store creation crashed before
mount): the app must mount, redirect to the hash login route and render the
login form without any pageerror. The sidebar suite uses a mocked authenticated API session on loopback.
No live Go API is required; the app handles
the pre-login config requests failing before the form is shown.

The static dist directory is served under /admin/ by admin_ui_browser.sh.
"""
import json
import os
import re
from pathlib import Path

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright
from admin_ui_fixtures import (AUDITOR_ROUTE_NAMES, ID_HELP, OPERATOR_ROUTE_NAMES, RELAY_HELP, USAGE_ROW,
                               command_help, command_request, command_responses, mock_sidebar_api,
                               peer_fixture, product_fixture)


BASE = os.environ["DESKFORGE_TEST_URL"].rstrip("/")
CATALOG_DIR = Path(__file__).resolve().parents[1] / "admin-ui/src/utils/i18n"
CATALOG_FILES = {"en": "en.json", "ru": "ru.json", "zh-CN": "zh_CN.json"}


def catalog(lang):
    return json.loads((CATALOG_DIR / CATALOG_FILES[lang]).read_text(encoding="utf-8"))


def translate(catalog_data, key):
    return catalog_data[key]["One"]


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def require_focus_within(locator, message):
    require(locator.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"), message)


def save_browser_screenshot(page, name, full_page=False):
    raw = os.environ.get("DESKFORGE_VISUAL_OUTPUT")
    if not raw:
        return
    directory = Path(raw) / "browser"
    directory.mkdir(parents=True, exist_ok=True)
    page.screenshot(path=str(directory / (name + ".png")), full_page=full_page, animations="disabled")


def authenticated_context(browser, viewport=(1280, 900), lang="en", theme=None):
    context = browser.new_context(locale="en-US", viewport={"width": viewport[0], "height": viewport[1]})
    context.set_default_timeout(20000)
    context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
    script = ("localStorage.setItem('access_token', 'sidebar-test-token');"
              f"localStorage.setItem('lang', '{lang}')")
    if theme:
        script += f";localStorage.setItem('theme-mode', '{theme}')"
    context.add_init_script(script)
    return context


def wait_pending(page, pending, message):
    for _ in range(100):
        if pending:
            break
        page.wait_for_timeout(10)
    require(len(pending) == 1, message)


def wait_pending_count(page, pending, count, message):
    for _ in range(200):
        if len(pending) == count:
            break
        page.wait_for_timeout(10)
    require(len(pending) == count, message)


def require_localized_message_box(page, message_box, *, title, message, buttons, close_label, lang):
    expect(message_box).to_be_visible()
    wrapper = page.locator(".el-overlay-message-box:visible")
    expect(wrapper).to_have_attribute("role", "dialog")
    expect(wrapper).to_have_accessible_name(title)
    require(wrapper.get_attribute("aria-label") == title,
            f"{lang}: message box accessible name {wrapper.get_attribute('aria-label')!r} != {title!r}")
    expect(message_box.locator(".el-message-box__title")).to_have_text(title)
    expect(message_box).to_contain_text(message)
    rendered_buttons = message_box.locator(".el-message-box__btns .el-button").all_inner_texts()
    require(rendered_buttons == buttons,
            f"{lang}: message box buttons {rendered_buttons} != {buttons}")
    close = message_box.locator(".el-message-box__headerbtn")
    require(close.get_attribute("aria-label") == close_label,
            f"{lang}: message box close label {close.get_attribute('aria-label')!r} != {close_label!r}")
    if lang in ("ru", "zh-CN"):
        require("Cancel" not in rendered_buttons and "OK" not in rendered_buttons and "Confirm" not in rendered_buttons,
                f"{lang}: English message box buttons leaked: {rendered_buttons}")
        require(close.get_attribute("aria-label") != "Close this dialog",
                f"{lang}: English message box close label leaked")
        require("Cancel" not in message_box.inner_text() and "Close this dialog" not in message_box.inner_text(),
                f"{lang}: English message box text leaked")
    return close


def wait_dialog_settled(dialog):
    settled = dialog.evaluate("""async el => {
        const overlay = el.closest('.el-overlay')
        for (let attempt = 0; attempt < 240; attempt++) {
            const busy = el.getAnimations({ subtree: true }).some(animation => animation.playState === 'running') ||
                (overlay && (overlay.className.includes('dialog-fade-enter') || overlay.className.includes('dialog-fade-leave')))
            if (!busy) {
                await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))
                const stillBusy = el.getAnimations({ subtree: true }).some(animation => animation.playState === 'running') ||
                    (overlay && (overlay.className.includes('dialog-fade-enter') || overlay.className.includes('dialog-fade-leave')))
                if (!stillBusy) return true
            }
            await new Promise(resolve => requestAnimationFrame(resolve))
        }
        return false
    }""")
    require(settled, "dialog animation did not settle")


def active_dialog_metrics(page):
    return page.evaluate("""() => {
        const active = document.activeElement
        const dialog = active.closest('.el-dialog')
        const scroller = dialog ? dialog.closest('.el-overlay-dialog') : null
        const rect = active.getBoundingClientRect()
        return {
            isClose: active.classList.contains('el-dialog__headerbtn'),
            top: rect.top, bottom: rect.bottom, left: rect.left, right: rect.right,
            scrollTop: scroller ? scroller.scrollTop : null,
            scrollHeight: scroller ? scroller.scrollHeight : null,
            clientHeight: scroller ? scroller.clientHeight : null,
            viewportWidth: window.innerWidth, viewportHeight: window.innerHeight,
        }
    }""")


def require_visible_in_viewport(metrics, width, height, label):
    require(metrics["top"] >= 0 and metrics["bottom"] <= height and
            metrics["left"] >= 0 and metrics["right"] <= width,
            f"{label}: focused dialog control is outside the viewport {metrics}")


def verify_dialog_wrap(page, dialog, label, width, height):
    wait_dialog_settled(dialog)
    close = dialog.locator(".el-dialog__headerbtn")
    footer_buttons = dialog.locator(".app-dialog__footer .el-button")
    expect(footer_buttons).to_have_count(2)
    last = footer_buttons.last

    close.focus()
    expect(close).to_be_focused()
    close_metrics = active_dialog_metrics(page)
    require_visible_in_viewport(close_metrics, width, height, label + " close")
    require(close_metrics["scrollTop"] == 0, f"{label}: close focus left overlay scrolled {close_metrics}")

    page.keyboard.press("Shift+Tab")
    expect(last).to_be_focused()
    last_metrics = active_dialog_metrics(page)
    require_visible_in_viewport(last_metrics, width, height, label + " last footer action")
    if last_metrics["scrollHeight"] and last_metrics["clientHeight"] is not None and last_metrics["scrollHeight"] > last_metrics["clientHeight"]:
        require(last_metrics["scrollTop"] > 0,
                f"{label}: focus wrap did not scroll the overlay to reveal the footer action {last_metrics}")
    else:
        require(last_metrics["scrollTop"] == 0, f"{label}: unexpected overlay scroll {last_metrics}")

    page.keyboard.press("Tab")
    expect(close).to_be_focused()
    close_again = active_dialog_metrics(page)
    require_visible_in_viewport(close_again, width, height, label + " close after forward wrap")
    require(close_again["scrollTop"] == 0,
            f"{label}: forward wrap did not restore the overlay scroll to the close button {close_again}")


def verify_sidebar_scroll(page):
    # Exercise the actual authenticated layout, independent of dashboard data.
    # Temporary spacers guarantee overflow in both areas and are removed after.
    original_viewport = page.viewport_size
    try:
        for width, height in [(1920, 1080), (3440, 1440), (1280, 720)]:
            page.set_viewport_size({"width": width, "height": height})
            expect(page.locator(".app-left")).to_be_visible()
            if height == 1440:
                require(page.locator(".app-left .scroll-sidebar").evaluate(
                    "el => el.scrollHeight <= el.clientHeight + 1"),
                    "short menu unexpectedly scrolls in tall viewport")
            metrics = page.evaluate("""async () => {
                const sidebar = document.querySelector('.app-left')
                const menu = sidebar.querySelector('.menus')
                const wrap = sidebar.querySelector('.scroll-sidebar')
                const main = document.querySelector('.app-main')
                const pageSpacer = document.createElement('div')
                const menuSpacer = document.createElement('li')
                pageSpacer.style.height = '200vh'
                menuSpacer.style.height = '200vh'
                main.append(pageSpacer)
                menu.append(menuSpacer)
                const settle = () => new Promise(resolve =>
                    requestAnimationFrame(() => requestAnimationFrame(resolve)))
                try {
                    window.scrollTo(0, 0)
                    wrap.scrollTop = 0
                    await settle()
                    window.scrollTo(0, 500)
                    await settle()
                    const pageScroll = window.scrollY
                    const rect = sidebar.getBoundingClientRect()
                    const menuBefore = wrap.scrollTop
                    wrap.scrollTop = 300
                    await settle()
                    return {
                        pageScroll, top: rect.top, bottom: rect.bottom,
                        viewport: window.innerHeight, menuBefore,
                        menuAfter: wrap.scrollTop, pageAfter: window.scrollY,
                        outerScroll: sidebar.scrollTop,
                        outerOverflow: sidebar.scrollHeight - sidebar.clientHeight
                    }
                } finally {
                    pageSpacer.remove()
                    menuSpacer.remove()
                    wrap.scrollTop = 0
                    window.scrollTo(0, 0)
                }
            }""")
            require(metrics["pageScroll"] >= 400, f"page did not scroll: {metrics}")
            require(abs(metrics["top"]) <= 1 and
                    abs(metrics["bottom"] - metrics["viewport"]) <= 1,
                    f"sidebar left the viewport at {width}x{height}: {metrics}")
            require(metrics["menuBefore"] == 0 and metrics["menuAfter"] > 0 and
                    metrics["pageAfter"] == metrics["pageScroll"],
                    f"menu and page scrolling are coupled: {metrics}")
            require(metrics["outerScroll"] == 0 and metrics["outerOverflow"] <= 1,
                    f"unexpected outer sidebar scroll: {metrics}")
    finally:
        if original_viewport:
            page.set_viewport_size(original_viewport)



def verify_navigation_modes(page):
    original_viewport = page.viewport_size
    toggle = page.locator(".sidebar-toggle")
    try:
        # A short CSS viewport also exercises the space constraints of zoom.
        page.set_viewport_size({"width": 1280, "height": 400})
        page.evaluate("location.hash = '#/admin/server/config'")
        page.wait_for_function("""() => {
            const wrap = document.querySelector('.app-left .scroll-sidebar')
            const active = wrap?.querySelector('.el-menu-item.is-active[data-menu-route="ServerConfig"]')
            if (!active || active.dataset.menuRoute !== "ServerConfig" ||
                !active.getClientRects().length) return false
            const a = active.getBoundingClientRect(), b = wrap.getBoundingClientRect()
            return a.top >= b.top - 1 && a.bottom <= b.bottom + 1
        }""")
        page.set_viewport_size({"width": 1280, "height": 320})
        try:
            page.wait_for_function("""() => {
                const wrap = document.querySelector('.app-left .scroll-sidebar')
                const active = wrap?.querySelector('[data-menu-route="ServerConfig"].is-active')
                if (!active) return false
                const a = active.getBoundingClientRect(), b = wrap.getBoundingClientRect()
                return a.height > 0 && a.top >= b.top - 1 && a.bottom <= b.bottom + 1
            }""")
        except PlaywrightTimeoutError as error:
            geometry = page.evaluate("""() => {
                const wrap = document.querySelector('.app-left .scroll-sidebar')
                const active = wrap?.querySelector('[data-menu-route="ServerConfig"].is-active')
                const rect = el => el?.getBoundingClientRect().toJSON()
                return { viewport: innerHeight, sidebar: rect(document.querySelector('.app-left')),
                         wrap: rect(wrap), item: rect(active), scroll: wrap?.scrollTop,
                         scrollHeight: wrap?.scrollHeight, clientHeight: wrap?.clientHeight }
            }""")
            raise AssertionError(f"active route not visible after resize: {geometry}") from error
        # Menu-wheel at the boundary must not scroll the page.
        page.evaluate("""() => {
            const spacer = document.createElement('div')
            spacer.id = 'sidebar-test-page-spacer'
            spacer.style.height = '200vh'
            document.querySelector('.app-main').append(spacer)
            window.scrollTo(0, 0)
            const wrap = document.querySelector('.app-left .scroll-sidebar')
            wrap.scrollTop = wrap.scrollHeight
        }""")
        wrap = page.locator(".app-left .scroll-sidebar")
        require(wrap.evaluate("(el) => el.scrollHeight > el.clientHeight"),
                "short viewport did not overflow menu")
        require(wrap.evaluate("(el) => getComputedStyle(el).overscrollBehaviorY") == "contain",
                "menu scroll chaining not contained")
        box = wrap.bounding_box()
        page.mouse.move(box["x"] + box["width"] / 2, box["y"] + box["height"] / 2)
        page.evaluate("""() => {
            window.__sidebarWheel = new Promise(resolve =>
                document.addEventListener("wheel", () =>
                    requestAnimationFrame(() => requestAnimationFrame(resolve)),
                    { once: true, capture: true }));
        }""")
        page.mouse.wheel(0, 600)
        page.evaluate("window.__sidebarWheel")
        # Synchronize with the wheel event and subsequent animation frames.
        page.evaluate("""() => new Promise(resolve =>
            requestAnimationFrame(() => requestAnimationFrame(resolve)))""")
        require(page.evaluate("window.scrollY") == 0, "menu wheel scrolled document")
        page.evaluate("document.querySelector('#sidebar-test-page-spacer')?.remove()")

        page.set_viewport_size({"width": 1280, "height": 720})
        toggle.click()
        expect(page.locator(".app-left .menus")).to_have_class(
            re.compile(r"el-menu--collapse"))
        group = page.locator(".app-left .el-sub-menu__title").first
        group.hover()
        popup = page.locator(".el-menu--popup:visible").first
        expect(popup).to_be_visible()
        bounds = popup.bounding_box()
        require(bounds is not None and bounds["x"] >= 0 and
                bounds["x"] + bounds["width"] <= 1281,
                "collapsed submenu outside viewport")
        require(popup.evaluate("""el => {
            const r = el.getBoundingClientRect()
            return el.contains(document.elementFromPoint(r.left + r.width / 2,
                                                        r.top + r.height / 2))
        }"""), "collapsed submenu is clipped or covered")
        # Switching to mobile must not carry the desktop collapsed state.
        # Use a short mobile viewport so real menu content must overflow.
        page.set_viewport_size({"width": 390, "height": 320})
        expect(page.locator(".app-left")).not_to_be_visible()
        toggle.click()
        drawer = page.locator(".mobile-nav-drawer")
        expect(drawer).to_be_visible()
        expect(drawer.locator(".menus")).not_to_have_class(
            re.compile(r"el-menu--collapse"))
        # The active item can appear before the submenu expansion finishes.
        # Wait for the final semantic contract, not just initial visibility.
        try:
            page.wait_for_function("""() => {
                const drawer = document.querySelector('.mobile-nav-drawer')
                const body = drawer?.querySelector('.el-drawer__body')
                const wrap = drawer?.querySelector('.scroll-sidebar')
                const menu = wrap?.querySelector('.menus')
                const active = wrap?.querySelector('.el-menu-item.is-active[data-menu-route="ServerConfig"]')
                if (!body || !menu || !active) return false
                if (menu.getAnimations({subtree: true}).some(animation =>
                    animation.playState === 'running' &&
                    Number.isFinite(animation.effect?.getComputedTiming().endTime))) return false
                const a = active.getBoundingClientRect(), b = wrap.getBoundingClientRect()
                return a.height > 0 && a.top >= b.top - 1 && a.bottom <= b.bottom + 1 &&
                    body.scrollHeight - body.clientHeight <= 1 &&
                    wrap.clientHeight > 0 && wrap.scrollHeight > wrap.clientHeight
            }""")
        except PlaywrightTimeoutError as error:
            metrics = drawer.evaluate("""el => {
                const body = el.querySelector('.el-drawer__body')
                const wrap = el.querySelector('.scroll-sidebar')
                const active = wrap?.querySelector('.el-menu-item.is-active[data-menu-route="ServerConfig"]')
                return { outer: body?.scrollHeight - body?.clientHeight,
                         menu: wrap?.scrollHeight - wrap?.clientHeight,
                         height: wrap?.clientHeight,
                         active: active?.getBoundingClientRect().toJSON(),
                         bounds: wrap?.getBoundingClientRect().toJSON() }
            }""")
            raise AssertionError(f"mobile drawer scroll contract not satisfied: {metrics}") from error
        # Close using Escape and return to normal desktop state.
        page.keyboard.press("Escape")
        expect(drawer).not_to_be_visible()
        page.set_viewport_size({"width": 1280, "height": 720})
        expect(page.locator(".app-left")).to_be_visible()
        toggle.click()
        expect(page.locator(".app-left .menus")).not_to_have_class(
            re.compile(r"el-menu--collapse"))
        page.evaluate("location.hash = '#/dashboard'")
    finally:
        page.evaluate("document.querySelector('#sidebar-test-page-spacer')?.remove()")
        if original_viewport:
            page.set_viewport_size(original_viewport)


def verify_authenticated_sidebar(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}) as context:
        context.set_default_timeout(20000)
        context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
        context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/dashboard", wait_until="domcontentloaded")
        expect(page.locator(".app-left [data-menu-route='DashboardHome']")).to_be_visible()
        verify_sidebar_scroll(page)
        verify_navigation_modes(page)
        require(not pageerrors, f"pageerror during sidebar scenarios: {pageerrors}")
    print("PASS authenticated sidebar layout, independent scrolling and navigation modes", flush=True)


def verify_console_roles(browser):
    """Role-projected menus, an unregistered route and audit delete gating."""
    for role, route_names, visible, hidden, forbidden in [
        ("operator", OPERATOR_ROUTE_NAMES,
         ["DashboardHome", "Peer", "LoginLog"],
         ["UserList", "AuditConn", "ServerConfig"],
         "/admin/#/admin/users"),
        ("auditor", AUDITOR_ROUTE_NAMES,
         ["DashboardHome", "LoginLog", "AuditConn", "AuditFile", "ShareRecord"],
         ["Peer", "UserList", "ServerConfig"],
         "/admin/#/admin/devices"),
    ]:
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 800}) as context:
            context.set_default_timeout(20000)
            context.route("**/api/admin/**", lambda route: mock_sidebar_api(
                route, route_names=route_names, role=role))
            context.add_init_script(
                "localStorage.setItem('access_token', 'roles-test-token'); localStorage.setItem('lang', 'en')")
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.goto(BASE + "/admin/#/dashboard", wait_until="domcontentloaded")
            expect(page.locator(".dashboard")).to_be_visible()
            page.wait_for_load_state("networkidle")
            for name in visible:
                # Nested entries live in collapsed submenus; presence proves the projection.
                expect(page.locator(f".app-left [data-menu-route='{name}']")).to_have_count(1)
            for name in hidden:
                expect(page.locator(f".app-left [data-menu-route='{name}']")).to_have_count(0)
            # A route outside the server projection is not registered: catch-all -> 404.
            page.goto(BASE + forbidden, wait_until="domcontentloaded")
            expect(page.locator(".not-found-page")).to_be_visible()
            require(not pageerrors, f"{role}: pageerror {pageerrors}")

    # Auditors may read the audit lists, but deleting rows stays administrator-only.
    for role, route_names in (("auditor", AUDITOR_ROUTE_NAMES), ("admin", None)):
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 800}) as context:
            context.set_default_timeout(20000)
            context.route("**/api/admin/**", lambda route: mock_sidebar_api(
                route, route_names=route_names, role=role))
            context.add_init_script(
                "localStorage.setItem('access_token', 'roles-test-token'); localStorage.setItem('lang', 'en')")
            page = context.new_page()
            page.goto(BASE + "/admin/#/admin/monitoring/connections", wait_until="domcontentloaded")
            table = page.locator(".data-table").first
            expect(table).to_be_visible()
            page.wait_for_load_state("networkidle")
            page.wait_for_timeout(300)  # let mount and activate list loads settle
            row = table.locator(".el-table__body-wrapper tbody tr").first
            expect(row).to_be_visible()
            row.locator(".el-checkbox").click()
            expect(page.locator(".actions-toolbar__count strong")).to_have_text("1")
            delete = page.locator(".actions-toolbar button", has_text="Delete Selected")
            expect(delete).to_be_visible()
            if role == "auditor":
                expect(delete).to_be_disabled()
            else:
                expect(delete).to_be_enabled()
    print("PASS console roles: menu projection, unregistered route 404, audit delete gating", flush=True)


def verify_api_documentation_menu(browser):
    user_routes = ["MyTagList", "MyAddressBookList", "MyInfo", "MyAddressBookCollection",
                   "MyPeer", "MyShareRecordList", "MyLoginLog"]
    for swagger, route_names in [(1, None), (0, None), (1, user_routes)]:
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}) as context:
            context.route("**/api/admin/**", lambda route: mock_sidebar_api(
                route, swagger=swagger, route_names=route_names, web_client=1))
            context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token'); localStorage.setItem('lang', 'en')")
            page = context.new_page()
            with page.expect_response(lambda response: response.url.endswith("/api/admin/config/app")) as config_response:
                page.goto(BASE + ("/admin/#/dashboard" if route_names is None else "/admin/#/my/login-logs"),
                          wait_until="domcontentloaded")
            response = config_response.value
            assert response.ok and response.json()["data"]["show_swagger"] == swagger
            expect(page.locator(".app-header .account-trigger")).to_be_visible()
            if route_names is None:
                # The dashboard control confirms that the asynchronous config was applied.
                page.locator(".quick-id-input input").fill("123456789")
                expect(page.get_by_role("button", name="Web client", exact=True)).to_be_enabled()
            else:
                # Isolated mocked session: all startup requests settle before the negative assertion.
                expect(page.locator(".workspace-page .page-header")).to_be_visible()
                page.wait_for_load_state("networkidle")
            trigger = page.get_by_role("button", name="API docs")
            if swagger != 1 or route_names is not None:
                expect(trigger).to_have_count(0)
                continue
            expect(trigger).to_be_visible()
            for title, path in [("Client API", "/swagger/index.html"), ("Admin API", "/admin/swagger/index.html")]:
                trigger.click()
                with context.expect_page() as popup:
                    page.get_by_role("menuitem", name=title, exact=True).click()
                opened = popup.value
                expect(opened).to_have_url(BASE + path)
                assert opened.evaluate("window.opener === null")
                opened.close()
    print("PASS API docs menu: enabled admin only, both local URLs, isolated tabs", flush=True)


def require_stable_geometry(before, after, label):
    require(before is not None and after is not None, f"{label} disappeared during refresh")
    require(all(abs(before[key] - after[key]) <= 1 for key in ("x", "y", "width", "height")),
            f"{label} shifted during refresh: {before} -> {after}")


def verify_delayed_refresh(page, endpoint, button, content, response, during=None):
    pattern = re.compile(r"/api/admin/" + re.escape(endpoint) + r"(?:\?.*)?$")
    pending = []
    handler = lambda route: pending.append(route)
    page.route(pattern, handler)
    try:
        expect(button).to_be_enabled()
        expect(content).to_be_visible()
        button.scroll_into_view_if_needed()
        before = content.bounding_box()
        button_before = button.bounding_box()
        with page.expect_request(pattern):
            button.click()
        expect(button).to_be_disabled()
        # Flush Vue's DOM update and browser layout while the request is held.
        page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
        require(len(pending) == 1, f"{endpoint}: expected one pending refresh")
        require_stable_geometry(before, content.bounding_box(), endpoint)
        require_stable_geometry(button_before, button.bounding_box(), endpoint + " button")
        if during:
            during()
        pending[0].fulfill(json={"code": 0, "data": response})
        pending.clear()
        expect(button).to_be_enabled()
    finally:
        for route in pending:
            route.abort()
        page.unroute(pattern, handler)


def verify_refresh_stability(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}) as context:
        context.set_default_timeout(20000)
        context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
        context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/dashboard", wait_until="domcontentloaded")

        kpi = page.locator(".kpi-grid")
        expect(kpi.locator(".kpi-value").first).to_have_text("0 / 0")
        expect(kpi.locator(".kpi-value").nth(1)).to_have_text("0 / 0")
        stats = dict.fromkeys(("online_peers", "offline_peers", "unknown_peers", "total_peers",
                               "total_users", "total_groups", "recent_logins", "total_logins"), 0)
        stats.update(online_peers=2, offline_peers=1, total_peers=3)
        verify_delayed_refresh(page, "dashboard/stats", page.locator(".kpi-panel__meta > button"),
                               kpi, stats,
                               lambda: expect(kpi.locator(".kpi-value").first).to_have_text("0 / 0"))
        expect(kpi.locator(".kpi-value").first).to_have_text("2 / 3")
        expect(kpi.locator(".kpi-value").nth(1)).to_have_text("1 / 0")

        login = page.locator(".login-card")
        empty = login.locator(".el-empty")
        expect(empty).to_be_visible()
        verify_delayed_refresh(page, "login_log/list", login.locator(".dashboard-snapshot-controls > button"),
                               empty, {"list": [], "total": 0})

        page.evaluate("location.hash = '#/admin/devices'")
        devices = page.locator(".devices-page")
        rows = devices.locator(".el-table__body-wrapper tbody tr")
        expect(rows).to_have_count(3)
        snapshot = devices.locator(".peer-snapshot")
        expect(snapshot).to_contain_text("01/01/1970")
        expect(snapshot).not_to_contain_text("(UTC)")
        rows.first.locator(".el-checkbox").click()
        actions = devices.locator(".actions-toolbar .el-button")
        expect(actions.first).to_be_enabled()
        footer = devices.locator(".page-section__footer")
        devices.locator(".filter-bar__actions button").first.scroll_into_view_if_needed()
        footer_before = footer.bounding_box()
        snapshot_before = devices.locator(".peer-snapshot").inner_text()
        def during_devices():
            expect(rows).to_have_count(3)
            require(devices.locator(".data-table__scroller").evaluate("element => element.inert"),
                    "pending rows remain interactive")
            for action in actions.all():
                expect(action).to_be_disabled()
            require_stable_geometry(footer_before, footer.bounding_box(), "device pagination")
            require(devices.locator(".peer-snapshot").inner_text() == snapshot_before,
                    "accepted device snapshot label disappeared during refresh")
        next_peers = peer_fixture()
        next_peers["list"][0]["id"] = "987654321"
        verify_delayed_refresh(page, "peer/list", devices.locator(".filter-bar__actions button").first,
                               devices.locator(".data-table"), next_peers, during_devices)
        expect(rows.first).to_contain_text("987654321")
        # A refresh clears selection, not the persistent bulk-action toolbar.
        expect(actions).to_have_text(["Batch Add To Address Book", "Batch assign", "Delete selected"])
        for action in actions.all():
            expect(action).to_be_disabled()
        expect(devices.locator(".actions-toolbar__count strong")).to_have_text("0")
        require_stable_geometry(footer_before, footer.bounding_box(), "device pagination after refresh")
        require(not devices.locator(".data-table__scroller").evaluate("element => element.inert"),
                "successful refresh left the table blocked")

        page.evaluate("location.hash = '#/admin/server/config'")
        config = page.locator(".server-config")
        content = config.locator(".product-settings")
        content.get_by_role("tab", name="Client connection", exact=False).click()
        endpoint = content.get_by_role("textbox", name="ID server address", exact=True)
        expect(endpoint).to_have_value("old.example")
        def during_config():
            expect(endpoint).to_have_value("old.example")
            require_focus_within(config, "server config refresh dropped focus outside the workspace while pending")
        verify_delayed_refresh(page, "config/product_settings", config.locator(".page-header button"),
                               content, product_fixture("new.example"), during_config)
        expect(endpoint).to_have_value("new.example")
        expect(config.locator(".page-header button")).to_be_focused()
        require(not pageerrors, f"pageerror during refresh scenarios: {pageerrors}")
    print("PASS delayed dashboard, device table and server-config refresh geometry", flush=True)


def verify_product_settings(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}) as context:
        context.set_default_timeout(20000)
        data = product_fixture()
        writes = []
        denied = [False]
        server_error = [False]

        def settings_api(route):
            path = route.request.url.split("?", 1)[0].split("/config/product_settings", 1)[-1]
            if path == "":
                route.fulfill(json={"code": 0, "data": data})
                return
            body = route.request.post_data_json if path != "/apply" else {}
            if denied[0]:
                route.fulfill(status=403, json={"code": 403, "message": "RecentLoginRequired", "data": None})
                return
            if server_error[0]:
                route.fulfill(status=500, json={"code": 500, "message": "Save failed", "data": None})
                return
            writes.append((path, body))
            if path in ("/save", "/reset"):
                row = next(item for item in data["settings"] if item["name"] == body["name"])
                if path == "/save":
                    row.update(desired=body["value"], desired_source="override", saved=True)
                else:
                    row.update(desired=row["fallback"], desired_source=row["fallback_source"], saved=False)
                row["pending"] = row["desired"] != row["value"] or row["desired_source"] != row["source"]
            elif path == "/apply":
                for row in data["settings"]:
                    row.update(value=row["desired"], source=row["desired_source"], pending=False)
                data["generation"] = f"generation-{int(data['generation'].split('-')[-1]) + 1}"
            else:
                raise AssertionError(f"unexpected mutation {path}")
            route.fulfill(json={"code": 0, "data": None})

        context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
        context.route(re.compile(r"/api/admin/config/product_settings(?:/[^?]*)?(?:\?.*)?$"), settings_api)
        context.route("**/api/admin/config/app", lambda route: mock_sidebar_api(
            route, swagger=next(row["value"] for row in data["settings"] if row["name"] == "app.show-swagger"), web_client=1))
        context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
        editor = page.locator(".product-settings")
        refresh_button = page.locator(".server-config .page-header button")
        title = editor.get_by_role("textbox", name="Server title", exact=True)
        expect(title).to_have_value("DeskForge")
        expect(editor.get_by_role("tablist")).to_have_accessible_name("Server Config")
        general_panel = editor.get_by_role("tabpanel")
        expect(general_panel.locator(".page-section__title")).to_have_count(0)
        expect(general_panel.locator(".page-section__subtitle")).to_contain_text("Panel appearance and available features.")
        expect(general_panel.get_by_text("General", exact=True)).to_have_count(0)
        row = editor.locator(".setting-row").filter(has=page.get_by_role("textbox", name="Server title", exact=True))
        hint = row.locator(".info-hint__trigger")
        hint_popup = page.locator(".info-hint-popper:visible")
        expect(hint).to_have_accessible_name("Server title: Details")
        target = hint.bounding_box()
        require(target["width"] >= 24 and target["height"] >= 24,
                f"contextual help target too small: {target}")
        require(hint.locator(".el-icon").evaluate("el => getComputedStyle(el).fontSize") == "16px",
                "contextual help icon does not use the approved size")
        require(hint.get_attribute("title") is None, "contextual help has a redundant native tooltip")
        expect(hint_popup).to_have_count(0)
        hint.hover()
        expect(hint_popup).to_be_visible()
        expect(hint_popup).to_contain_text("Name displayed in the administration panel.")
        expect(hint_popup).to_contain_text("Saved source: Set during deployment")
        expect(hint).to_have_attribute("aria-describedby", hint_popup.get_attribute("id"))
        page.keyboard.press("Escape")
        expect(hint_popup).to_have_count(0)
        page.mouse.move(0, 0)
        hint.focus()
        expect(hint_popup).to_be_visible()
        page.keyboard.press("Escape")
        expect(hint_popup).to_have_count(0)
        expect(hint).to_be_focused()
        apply = editor.get_by_role("button", name="Apply and restart API")
        expect(apply).to_be_disabled()
        editor.get_by_role("tab", name="Client builder", exact=False).click()
        expect(editor.get_by_role("textbox", name="Public API server")).to_be_disabled()
        editor.get_by_role("tab", name="Client connection", exact=False).click()
        connection_panel = editor.get_by_role("tabpanel")
        connection_titles = connection_panel.locator(".page-section__title").all_inner_texts()
        require("Connection status" in connection_titles and "Client connection" not in connection_titles,
                f"connection tab titles lost diagnostics or duplicated the group title: {connection_titles}")
        expect(connection_panel.locator(".page-section__subtitle").first).to_contain_text("Advertised addresses and browser connection mode.")
        id_row = editor.locator(".setting-row").filter(has=page.get_by_role("textbox", name="ID server address", exact=True))
        id_help = id_row.get_by_text("Host, or host:port for a non-default port (default 21116).", exact=True)
        expect(id_help).to_be_visible()
        id_hint = id_row.locator(".info-hint__trigger")
        expect(id_hint).to_have_accessible_name("ID server address: Details")
        id_hint.focus()
        expect(hint_popup).to_be_visible()
        expect(hint_popup).to_contain_text("Saved source: Set during deployment")
        expect(hint_popup).not_to_contain_text("Host, or host:port for a non-default port (default 21116).")
        expect(id_help).to_be_visible()
        page.keyboard.press("Tab")
        expect(hint_popup).to_have_count(0)
        expect(editor.get_by_role("textbox", name="Direct WebSocket address")).to_have_count(0)
        editor.get_by_role("tab", name="External services", exact=False).click()
        expect(editor.get_by_role("textbox", name="Proxy address")).to_have_count(0)
        editor.get_by_role("tab", name="General", exact=False).click()
        title.fill("Changed title")
        editor.get_by_role("tab", name="Client connection", exact=False).click()
        editor.get_by_role("tab", name=re.compile(r"^General")).click()
        expect(title).to_have_value("Changed title")
        editor.get_by_role("button", name="Discard unsaved edits").focus()
        page.keyboard.press("Enter")
        expect(title).to_have_value("DeskForge")
        expect(editor.get_by_role("tab", name=re.compile(r"^General"))).to_be_focused()
        title.fill("Changed title")
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")) as save_response:
            row.get_by_role("button", name="Save", exact=True).click()
        require(save_response.value.ok, "title save response failed")
        expect(row).to_contain_text("Pending restart")
        expect(row).to_contain_text("Current value: DeskForge")
        expect(title).to_be_focused()
        expect(editor.get_by_role("tab", name=re.compile(r"^General"))).to_contain_text("(1)")
        require(writes[-1] == ("/save", {"name": "admin.title", "value": "Changed title"}), "unexpected saved setting")
        expect(editor.locator(".el-alert--info")).to_be_visible()
        save_browser_screenshot(page, "product-settings-info-1280x900-en-light", full_page=True)
        hint.hover()
        expect(hint_popup).to_be_visible()
        expect(hint_popup).to_contain_text("Saved source: Saved in server settings")
        expect(hint_popup).to_contain_text("Active source: Set during deployment")
        page.keyboard.press("Escape")
        expect(hint_popup).to_have_count(0)
        page.mouse.move(0, 0)
        expect(apply).to_be_enabled()
        row.get_by_role("button", name="Reset", exact=True).click()
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/reset")):
            page.locator(".el-message-box__btns .el-button--primary").click()
        expect(title).to_have_value("DeskForge")
        expect(apply).to_be_disabled()
        expect(title).to_be_focused()
        title.fill("New title")
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")):
            row.get_by_role("button", name="Save", exact=True).click()
        swagger_switch = editor.get_by_role("switch", name="API docs", exact=True)
        swagger_row = editor.locator(".setting-row").filter(has=page.get_by_role("switch", name="API docs", exact=True))
        menu = page.get_by_role("button", name="API docs", exact=True)
        expect(swagger_switch).to_be_checked()
        expect(menu).to_be_visible()
        # Element Plus renders an invisible semantic input and a visible track.
        expect(swagger_switch).to_be_enabled()
        swagger_row.locator(".el-switch__core").click()
        expect(swagger_switch).not_to_be_checked()
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")):
            swagger_row.get_by_role("button", name="Save", exact=True).click()
        expect(swagger_row).to_contain_text("Pending restart")
        require(writes[-1] == ("/save", {"name": "app.show-swagger", "value": 0}), "unexpected Swagger setting")
        expect(menu).to_be_visible()
        expect(apply).to_be_enabled()
        apply.click()
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/apply")):
            page.locator(".el-message-box__btns .el-button--primary").click()
        expect(editor.locator(".el-alert--success")).to_contain_text("API restarted and saved settings are active.")
        save_browser_screenshot(page, "product-settings-success-1280x900-en-light", full_page=True)
        expect(apply).to_be_disabled()
        expect(editor.get_by_role("tab", name=re.compile(r"^General"))).to_be_focused()
        expect(menu).to_have_count(0)
        swagger_row.get_by_role("button", name="Reset", exact=True).click()
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/reset")):
            page.locator(".el-message-box__btns .el-button--primary").click()
        expect(swagger_switch).to_be_checked()
        expect(menu).to_have_count(0)
        apply.click()
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/apply")):
            page.locator(".el-message-box__btns .el-button--primary").click()
        expect(menu).to_be_visible()
        expect(apply).to_be_disabled()

        server_error[0] = True
        title.fill("Error title")
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")) as failed_save:
            row.get_by_role("button", name="Save", exact=True).click()
        require(failed_save.value.status == 500, "expected a failed save response")
        server_error[0] = False
        error_alert = editor.locator(".el-alert--error")
        expect(error_alert).to_be_visible()
        expect(error_alert).to_contain_text("Could not save")
        save_browser_screenshot(page, "product-settings-error-1280x900-en-light", full_page=True)

        denied[0] = True
        title.fill("Denied title")
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")) as denied_save:
            row.get_by_role("button", name="Save", exact=True).click()
        require(denied_save.value.status == 403, "expected a reauth response")
        expect(editor.get_by_role("button", name="Sign in again")).to_be_visible()
        expect(title).to_have_value("Denied title")
        reauth_alert = editor.locator(".el-alert--warning")
        expect(reauth_alert).to_be_visible()
        save_browser_screenshot(page, "product-settings-reauth-1280x900-en-light", full_page=True)

        denied[0] = False
        page.reload(wait_until="domcontentloaded")
        expect(title).to_have_value("New title")
        editor.get_by_role("tab", name=re.compile(r"^LDAP directory")).click()
        mapping = editor.locator(".settings-mapping")
        mapping_summary = mapping.locator("> summary")
        username = mapping.get_by_role("textbox", name="Username attribute", exact=True)
        expect(mapping_summary).to_have_text("LDAP user attributes")
        require(not mapping.evaluate("el => el.open"), "LDAP mapping should start collapsed without attention")
        mapping_summary.click()
        require(mapping.evaluate("el => el.open"), "LDAP mapping did not open")

        with page.expect_response(lambda response: response.request.method == "GET" and
                                  response.url.split("?")[0].endswith("/api/admin/config/product_settings")) as manual_refresh:
            refresh_button.click()
        require(manual_refresh.value.ok, "manual-open mapping refresh failed")
        expect(refresh_button).to_be_enabled()
        require(mapping.evaluate("el => el.open"), "LDAP mapping closed after refresh without attention")
        expect(mapping_summary).to_have_text("LDAP user attributes")

        expect(username).to_have_value("uid")
        username.fill("uid-dirty")
        expect(mapping_summary).to_have_text("LDAP user attributes (1)")
        expect(username).to_be_focused()
        username.fill("uid")
        expect(mapping_summary).to_have_text("LDAP user attributes")
        expect(username).to_be_focused()
        require(mapping.evaluate("el => el.open"), "LDAP mapping closed when dirty attention cleared without save")

        username.fill("uid-discard")
        expect(mapping_summary).to_have_text("LDAP user attributes (1)")
        discard = editor.get_by_role("button", name="Discard unsaved edits")
        expect(discard).to_be_visible()
        discard.click()
        expect(username).to_have_value("uid")
        expect(mapping_summary).to_have_text("LDAP user attributes")
        expect(discard).to_have_count(0)
        require(mapping.evaluate("el => el.open"), "LDAP mapping closed when discarding drafts")
        require_focus_within(editor, "discarding drafts dropped focus outside product settings")

        mapping_summary.focus()
        page.keyboard.press("Enter")
        require(not mapping.evaluate("el => el.open"), "keyboard toggle did not close clean LDAP mapping")
        filter_row = next(item for item in data["settings"] if item["name"] == "ldap.user.filter")
        original_filter_pending = filter_row["pending"]
        filter_row["pending"] = True
        with page.expect_response(lambda response: response.request.method == "GET" and
                                  response.url.split("?")[0].endswith("/api/admin/config/product_settings")) as attention_refresh:
            refresh_button.click()
        require(attention_refresh.value.ok, "attention transition refresh failed")
        require(mapping.evaluate("el => el.open"), "LDAP mapping did not open on 0->attention transition")
        expect(mapping_summary).to_have_text("LDAP user attributes (1)")
        filter_row["pending"] = original_filter_pending
        with page.expect_response(lambda response: response.request.method == "GET" and
                                  response.url.split("?")[0].endswith("/api/admin/config/product_settings")) as cleared_refresh:
            refresh_button.click()
        require(cleared_refresh.value.ok, "attention-clearing refresh failed")
        require(mapping.evaluate("el => el.open"), "LDAP mapping auto-closed when attention cleared")
        expect(mapping_summary).to_have_text("LDAP user attributes")

        username.fill("uid2")
        expect(mapping_summary).to_have_text("LDAP user attributes (1)")
        mapping_row = mapping.locator(".setting-row").filter(has=page.get_by_role("textbox", name="Username attribute", exact=True))
        expect(mapping_row).to_contain_text("Unsaved change")
        save_mapping = mapping_row.get_by_role("button", name="Save", exact=True)
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")) as mapping_save:
            save_mapping.focus()
            page.keyboard.press("Enter")
        require(mapping_save.value.ok, "LDAP mapping save failed")
        expect(mapping_row).to_contain_text("Pending restart")
        require(writes[-1] == ("/save", {"name": "ldap.user.username", "value": "uid2"}), "unexpected LDAP mapping save")
        require(mapping.evaluate("el => el.open"), "LDAP mapping closed after saving a field")
        expect(mapping_row).not_to_contain_text("Unsaved change")
        expect(mapping_summary).to_have_text("LDAP user attributes (1)")
        expect(username).to_have_value("uid2")
        require(page.evaluate(
            "document.activeElement.id === 'product-ldap.user.username' && "
            "!!document.activeElement.closest('.settings-mapping') && document.activeElement !== document.body"),
            "LDAP mapping save did not retain focus on the mapping control")
        mapping_summary.focus()
        page.keyboard.press("Enter")
        require(not mapping.evaluate("el => el.open"), "keyboard toggle did not close LDAP mapping")

        filter_row.update(desired="(objectClass=inetOrgPerson)", desired_source="override", saved=True, pending=True)
        page.reload(wait_until="domcontentloaded")
        expect(title).to_have_value("New title")
        editor.get_by_role("tab", name=re.compile(r"^LDAP directory")).click()
        mapping = editor.locator(".settings-mapping")
        mapping_summary = mapping.locator("> summary")
        require(mapping.evaluate("el => el.open"), "LDAP mapping with pending fields did not start open")
        expect(mapping_summary).to_have_text("LDAP user attributes (2)")
        mapping_summary.focus()
        page.keyboard.press("Enter")
        require(not mapping.evaluate("el => el.open"), "pending LDAP mapping did not close via keyboard")
        with page.expect_response(lambda response: response.request.method == "GET" and
                                  response.url.split("?")[0].endswith("/api/admin/config/product_settings")) as closed_refresh:
            refresh_button.click()
        require(closed_refresh.value.ok, "closed pending mapping refresh failed")
        expect(refresh_button).to_be_enabled()
        require(not mapping.evaluate("el => el.open"), "refresh reopened a user-closed pending LDAP mapping")
        expect(mapping_summary).to_have_text("LDAP user attributes (2)")
        mapping_summary.focus()
        page.keyboard.press("Enter")
        require(mapping.evaluate("el => el.open"), "pending LDAP mapping did not reopen via keyboard")

        secret_row = editor.locator(".setting-row").filter(has=page.locator("label.setting-label", has_text="Bind password"))
        secret_input = secret_row.locator("input[type='password']")
        expect(secret_row).to_contain_text("No password configured")
        expect(secret_input).to_have_value("")
        secret_input.fill("replacement-secret")
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")) as secret_save:
            secret_row.get_by_role("button", name="Save", exact=True).click()
        require(secret_save.value.ok, "secret save failed")
        expect(secret_row).to_contain_text("Password configured")
        expect(secret_row).to_contain_text("Pending restart")
        expect(secret_input).to_have_value("")
        require(writes[-1] == ("/save", {"name": "ldap.bind-password", "value": "replacement-secret"}),
                "unexpected secret save payload")
        clear_secret = secret_row.get_by_role("button", name="Clear password", exact=True)
        expect(clear_secret).to_be_visible()
        clear_secret.click()
        confirm_clear = page.locator(".el-message-box__btns .el-button--primary")
        expect(confirm_clear).to_be_visible()
        with page.expect_response(lambda response: response.request.method == "POST" and
                                  response.url.split("?")[0].endswith("/config/product_settings/save")) as clear_save:
            confirm_clear.click()
        require(clear_save.value.ok, "secret clear failed")
        expect(clear_secret).to_have_count(0)
        expect(secret_row).to_contain_text("No password configured")
        expect(secret_input).to_have_value("")
        require(writes[-1] == ("/save", {"name": "ldap.bind-password", "value": ""}),
                "unexpected secret clear payload")
        require(not pageerrors, f"pageerror during product settings: {pageerrors}")
    print("PASS product settings save/reset/apply, disclosures, LDAP mapping focus, locked fields and recent login", flush=True)



def verify_server_commands(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 800}) as context:
        context.set_default_timeout(20000)
        entries = {"blocklist": ["192.0.2.10", "192.0.2.11"], "blacklist": ["203.0.113.8"]}
        relay_servers = ["relay.example:21117"]
        runtime = {"aur": "N", "ml": "N"}
        writes = []
        fail_reads = [False]
        pending = []
        pending_payload = []
        hold = []

        def release(data):
            require(len(pending) == 1, "refresh was not held")
            route = pending.pop()
            payload = pending_payload.pop()
            if payload["cmd"] == "rs" and payload.get("option"):
                relay_servers[:] = [s.strip() for s in payload["option"].split(",") if s.strip()]
            elif payload["cmd"] in runtime and payload.get("option"):
                runtime[payload["cmd"]] = payload["option"]
            route.fulfill(json={"code": 0, "data": data})

        def fail_pending(message):
            require(len(pending) == 1, "request was not held")
            route = pending.pop()
            pending_payload.pop()
            route.fulfill(json={"code": 101, "message": message})

        def commands_api(route):
            payload = command_request(route)
            cmd = payload["cmd"]
            option = payload.get("option", "")
            if cmd in hold:
                hold.remove(cmd)
                pending.append(route)
                pending_payload.append(payload)
                return
            if cmd == "h":
                result = command_help(payload["target"])
            elif cmd == "rsc":
                result = json.dumps({"servers": relay_servers, "locked": False})
            elif cmd == "rs":
                if option:
                    relay_servers[:] = [s.strip() for s in option.split(",") if s.strip()]
                result = ""
            elif cmd in ("aur", "ml"):
                if option:
                    runtime[cmd] = option
                    result = ""
                else:
                    result = ("ALWAYS_USE_RELAY" if cmd == "aur" else "MUST_LOGIN") + (": true" if runtime[cmd] == "Y" else ": false")
            elif cmd == "u":
                result = USAGE_ROW
            elif cmd in entries:
                if fail_reads[0]:
                    route.fulfill(json={"code": 101, "message": "Read failed"})
                    return
                result = "\n".join(entries[cmd])
            elif cmd in ("blocklist-add", "blocklist-remove", "blacklist-add", "blacklist-remove"):
                writes.append(payload)
                key = "blocklist" if cmd.startswith("blocklist") else "blacklist"
                if cmd.endswith("-add"):
                    entries[key].extend(option.split("|"))
                elif option == "all":
                    entries[key].clear()
                else:
                    entries[key] = [ip for ip in entries[key] if ip not in option.split("|")]
                result = ""
            else:
                raise AssertionError(f"unexpected command: {payload}")
            route.fulfill(json={"code": 0, "data": result})

        context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
        context.route("**/api/admin/rustdesk/sendCmd", commands_api)
        context.route(re.compile(r"/api/admin/rustdesk/cmdList(?:\?.*)?$"),
                      lambda route: route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}}))
        context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token'); localStorage.setItem('lang', 'en')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))

        def wait_pending():
            for _ in range(100):
                if pending:
                    break
                page.wait_for_timeout(10)
            require(len(pending) == 1, "refresh was not held")

        page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        blocked = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Blocked IPs"))
        limited = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Speed-limited IPs"))
        expect(blocked.locator(".command-ip-list li")).to_have_count(2)
        expect(limited.locator(".command-ip-list li")).to_have_count(1)
        expect(limited.locator(".command-ip-list li")).to_contain_text("203.0.113.8")
        expect(controls.locator(".command-panel .data-table")).to_contain_text("192.0.2.10")
        expect(controls.get_by_role("heading", name="Server Commands", level=1)).to_be_visible()
        expect(blocked.get_by_role("heading", name="Blocked IPs", level=2)).to_be_visible()
        expect(controls.get_by_role("textbox", name="Relay servers")).to_have_value("relay.example:21117")
        runtime_alert = controls.locator(".command-runtime-alert")
        expect(runtime_alert).to_have_class(re.compile(r"\bel-alert--warning\b"))
        expect(runtime_alert.locator(".el-alert__title")).to_contain_text("Changes are sent to the running server")

        expect(controls.get_by_role("tablist")).to_have_accessible_name("Server Commands")
        expect(controls.locator(".command-policies .command-panel h2")).to_have_text(
            ["Relay servers", "Always use relay", "Require login"])
        grid = controls.locator(".command-list-grid")
        expect(grid).to_have_attribute("role", "group")
        expect(grid).to_have_attribute("aria-label", "IP access and speed limits")
        expect(grid.locator(".command-panel h2")).to_have_text(["Blocked IPs", "Speed-limited IPs"])
        panels = controls.locator(".command-panel")
        expect(panels).to_have_count(6)
        panel_specs = [
            ("Relay servers", "RELAY", "Relay server addresses advertised by the ID server."),
            ("Always use relay", "ALWAYS_USE_RELAY", "Use relay connections instead of direct connections."),
            ("Require login", "MUST_LOGIN", "Require clients to log in before connecting."),
            ("Blocked IPs", "BLOCK_LIST", "Reject relay connections from these IPs."),
            ("Speed-limited IPs", "BLACK_LIST", "Apply the restricted relay speed to these IPs."),
            ("Usage", "USAGE", None),
        ]
        for title, alias, help_text in panel_specs:
            panel = panels.filter(has=page.get_by_role("heading", name=title, exact=True))
            expect(panel.locator("h2.card-title")).to_have_count(1)
            expect(panel.locator("h3")).to_have_count(0)
            hint = panel.get_by_role("button", name=title + ": Details", exact=True)
            popup = page.locator(".info-hint-popper:visible")
            expect(hint).to_have_count(1)
            expect(hint).to_be_visible()
            expect(popup).to_have_count(0)
            if help_text:
                expect(panel.get_by_text(help_text, exact=True)).to_be_visible()
            hint.hover()
            expect(popup).to_be_visible()
            expect(popup).to_contain_text(alias)
            page.keyboard.press("Escape")
            expect(popup).to_have_count(0)
            page.mouse.move(0, 0)
            hint.focus()
            expect(popup).to_be_visible()
            expect(popup).to_contain_text(alias)
            expect(hint).to_have_attribute("aria-describedby", popup.get_attribute("id"))
            page.keyboard.press("Escape")
            expect(popup).to_have_count(0)
            expect(hint).to_be_focused()
        usage = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Usage"))
        require(usage.evaluate(
            "el => !el.closest('.command-list-grid') && !el.closest('.command-policies') && "
            "el.closest('.page-section')?.parentElement?.classList.contains('command-groups')"),
            "Usage panel moved inside a constrained command grid")
        policies_width = controls.locator(".command-policies").bounding_box()["width"]
        require(abs(usage.bounding_box()["width"] - policies_width) <= 2,
                f"Usage panel is not full width: {usage.bounding_box()['width']} vs {policies_width}")

        for panel, command, response in (
            (blocked, "blocklist", "\n".join(entries["blocklist"])),
            (limited, "blacklist", "\n".join(entries["blacklist"])),
            (usage, "u", USAGE_ROW),
        ):
            refresh = panel.get_by_role("button", name="Refresh")
            refresh.scroll_into_view_if_needed()
            button_before = refresh.bounding_box()
            hold.append(command)
            refresh.focus()
            page.keyboard.press("Enter")
            expect(refresh).to_be_disabled()
            wait_pending()
            require_stable_geometry(button_before, refresh.bounding_box(), f"{command} refresh button")
            if command in entries:
                for control in (panel.get_by_role("button", name="Add", exact=True),
                                panel.get_by_role("button", name="Delete", exact=True),
                                panel.get_by_role("button", name="Clear list"),
                                panel.get_by_role("button", name="Delete: " + entries[command][0], exact=True)):
                    expect(control).to_be_disabled()
            release(response)
            expect(refresh).to_be_enabled()
            if command in entries:
                expect(panel.get_by_role("button", name="Add", exact=True)).to_be_enabled()
                expect(panel.get_by_role("button", name="Clear list")).to_be_enabled()
            expect(refresh).to_be_focused()

        relay_panel = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Relay servers"))
        relay_input = relay_panel.get_by_role("textbox", name="Relay servers")
        relay_refresh = relay_panel.get_by_role("button", name="Refresh", exact=True)
        relay_save = relay_panel.get_by_role("button", name="Save", exact=True)
        relay_refresh.scroll_into_view_if_needed()
        button_before = relay_refresh.bounding_box()
        hold.append("rsc")
        relay_refresh.focus()
        page.keyboard.press("Enter")
        expect(relay_refresh).to_be_disabled()
        wait_pending()
        require_stable_geometry(button_before, relay_refresh.bounding_box(), "rsc refresh button")
        require(relay_panel.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "relay refresh dropped focus outside the panel while loading")
        release(json.dumps({"servers": relay_servers, "locked": False}))
        expect(relay_refresh).to_be_enabled()
        expect(relay_refresh).to_be_focused()
        relay_input.fill("relay2.example:21117")
        hold.append("rs")
        relay_save.focus()
        page.keyboard.press("Enter")
        expect(relay_save).to_be_disabled()
        wait_pending()
        require(relay_panel.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "relay save dropped focus outside the panel while saving")
        release("")
        expect(relay_save).to_be_enabled()
        expect(relay_save).to_be_focused()
        require(relay_servers == ["relay2.example:21117"], "relay save did not confirm configured list")
        relay_input.fill("relay3.example:21117")
        hold.append("rs")
        relay_save.focus()
        page.keyboard.press("Enter")
        expect(relay_save).to_be_disabled()
        wait_pending()
        fail_pending("Save failed")
        expect(relay_save).to_be_enabled()
        expect(relay_save).to_be_focused()
        relay_toasts = page.locator(".el-message--error")
        expect(relay_toasts.filter(has_text="Operation failed")).to_be_visible()
        page.wait_for_timeout(50)
        require(relay_toasts.count() == 1,
                f"relay save failure showed {relay_toasts.count()} error toasts instead of one")
        require(relay_toasts.locator(".el-message__content").all_inner_texts() == ["Operation failed"],
                "relay save failure did not show only the localized error toast")
        require(relay_servers == ["relay2.example:21117"], "failed relay save changed configured list")

        always = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Always use relay"))
        always_refresh = always.get_by_role("button", name="Refresh", exact=True)
        always_switch = always.get_by_role("switch", name="Always use relay")
        always_save = always.get_by_role("button", name="Save", exact=True)
        always_refresh.scroll_into_view_if_needed()
        button_before = always_refresh.bounding_box()
        switch_before = always_switch.bounding_box()
        hold.append("aur")
        always_refresh.focus()
        page.keyboard.press("Enter")
        expect(always_refresh).to_be_disabled()
        wait_pending()
        require_stable_geometry(button_before, always_refresh.bounding_box(), "aur refresh button")
        expect(always_switch).to_be_disabled()
        expect(always_switch).to_have_attribute("aria-checked", "false")
        require_stable_geometry(switch_before, always_switch.bounding_box(), "runtime switch during refresh")
        require(always.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "runtime refresh dropped focus outside the panel while loading")
        release("ALWAYS_USE_RELAY: false")
        expect(always_refresh).to_be_enabled()
        expect(always_refresh).to_be_focused()
        always_switch.focus()
        page.keyboard.press("Space")
        expect(always_save).to_be_enabled()
        hold.append("aur")
        always_save.focus()
        page.keyboard.press("Enter")
        expect(always_save).to_be_disabled()
        wait_pending()
        require(always.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "runtime save dropped focus outside the panel while saving")
        release("")
        expect(always_switch).to_have_attribute("aria-checked", "true")
        expect(always_save).to_be_disabled()
        expect(always_switch).to_be_focused()

        for panel, command, title, first, second, failed_ip in (
            (blocked, "blocklist", "Blocked IPs", "192.0.2.12", "192.0.2.13", "192.0.2.20"),
            (limited, "blacklist", "Speed-limited IPs", "203.0.113.9", "203.0.113.10", "203.0.113.11"),
        ):
            refresh = panel.get_by_role("button", name="Refresh")
            add = panel.get_by_role("button", name="Add", exact=True)
            clear = panel.get_by_role("button", name="Clear list")
            rows = panel.locator(".command-ip-list li")
            initial_count = len(entries[command])

            add.click()
            dialog = page.get_by_role("dialog", name="Add: " + title)
            expect(dialog).to_be_visible()
            writes_before = len(writes)
            for value in ("", "  all  "):
                dialog.get_by_role("textbox").fill(value)
                dialog.get_by_role("button", name="Confirm").click()
                expect(page.locator(".el-message--warning").filter(has_text="Enter IP addresses").last).to_be_visible()
                require(len(writes) == writes_before, f"{command}: invalid input sent a command")
            dialog.get_by_role("button", name="Cancel").click()
            expect(dialog).not_to_be_visible()
            expect(add).to_be_focused()

            add.click()
            expect(dialog).to_be_visible()
            option = first + "|" + second
            dialog.get_by_role("textbox").fill(option)
            dialog.get_by_role("button", name="Confirm").click()
            expect(rows).to_have_count(initial_count + 2)
            require(writes[-1]["cmd"] == command + "-add" and writes[-1]["option"] == option,
                    f"{command}: add payload changed")

            row_delete = panel.get_by_role("button", name="Delete: " + first, exact=True)
            row_delete.focus()
            page.keyboard.press("Enter")
            delete_dialog = page.get_by_role("dialog", name="Delete: " + title)
            expect(delete_dialog).to_be_visible()
            expect(delete_dialog.get_by_role("textbox", name="IP")).to_have_value(first)
            delete_dialog.get_by_role("button", name="Confirm").click()
            expect(rows).to_have_count(initial_count + 1)
            require(writes[-1]["cmd"] == command + "-remove" and writes[-1]["option"] == first,
                    f"{command}: row deletion payload changed")
            expect(refresh).to_be_focused()

            expect(page.locator(".el-message--error")).to_have_count(0, timeout=5000)
            add.click()
            expect(dialog).to_be_visible()
            dialog.get_by_role("textbox").fill(failed_ip)
            hold.append(command + "-add")
            dialog.get_by_role("button", name="Confirm").click()
            expect(dialog).to_be_visible()
            wait_pending()
            require_focus_within(dialog, f"{command}: dialog lost focus while busy")
            for key in ("Tab", "Shift+Tab"):
                page.keyboard.press(key)
                require_focus_within(dialog, f"{command}: {key} escaped a busy dialog")
            fail_pending("Write failed")
            expect(dialog).to_be_visible()
            expect(dialog.get_by_role("textbox", name="IP")).to_have_value(failed_ip)
            expect(dialog.get_by_role("textbox", name="IP")).to_be_focused()
            errors = page.locator(".el-message--error")
            expect(errors.filter(has_text="Operation failed")).to_be_visible()
            page.wait_for_timeout(50)
            require(errors.locator(".el-message__content").all_inner_texts() == ["Operation failed"],
                    f"{command}: write failure did not show one localized error")
            require(page.locator(".el-message").filter(has_text="Write failed").count() == 0,
                    f"{command}: write failure leaked the raw message")
            for key in ("Tab", "Shift+Tab"):
                page.keyboard.press(key)
                require_focus_within(dialog, f"{command}: {key} escaped the dialog after failure")
            dialog.get_by_role("button", name="Cancel").click()
            expect(dialog).not_to_be_visible()
            expect(add).to_be_focused()
            expect(rows).to_have_count(initial_count + 1)

            row_delete = panel.get_by_role("button", name="Delete: " + entries[command][0], exact=True)
            row_delete.focus()
            page.keyboard.press("Enter")
            expect(delete_dialog).to_be_visible()
            hold.append(command + "-remove")
            delete_dialog.get_by_role("button", name="Confirm").click()
            wait_pending()
            require_focus_within(delete_dialog, f"{command}: row delete dialog lost focus while busy")
            page.keyboard.press("Tab")
            require_focus_within(delete_dialog, f"{command}: Tab escaped a busy row delete dialog")
            fail_pending("Remove failed")
            expect(delete_dialog).to_be_visible()
            expect(delete_dialog.get_by_role("textbox", name="IP")).to_be_focused()
            expect(page.locator(".el-message--error").filter(has_text="Operation failed").last).to_be_visible()
            page.wait_for_timeout(50)
            require(page.locator(".el-message--error").filter(has_text="Remove failed").count() == 0,
                    f"{command}: delete failure leaked the raw message")
            delete_dialog.get_by_role("button", name="Cancel").click()
            expect(delete_dialog).not_to_be_visible()
            expect(row_delete).to_be_focused()

            fail_reads[0] = True
            refresh.focus()
            page.keyboard.press("Enter")
            expect(panel.get_by_role("alert")).to_contain_text("Refresh failed; showing the last loaded list.")
            require(page.locator(".el-message").filter(has_text="Read failed").count() == 0,
                    f"{command}: refresh failure duplicated its inline alert")
            expect(rows).to_have_count(initial_count + 1)
            expect(add).to_be_disabled()
            expect(clear).to_be_disabled()
            expect(refresh).to_be_focused()
            fail_reads[0] = False
            refresh.focus()
            page.keyboard.press("Enter")
            expect(add).to_be_enabled()
            expect(clear).to_be_enabled()
            expect(rows).to_have_count(initial_count + 1)

            writes_before = len(writes)
            clear.focus()
            page.keyboard.press("Enter")
            clear_dialog = page.get_by_role("dialog", name="Clear list")
            expect(clear_dialog).to_be_visible()
            expect(clear_dialog).to_contain_text(f"Remove every entry from {title}?")
            clear_dialog.get_by_role("button", name="Cancel").click()
            expect(clear_dialog).not_to_be_visible()
            require(len(writes) == writes_before, f"{command}: clear cancel sent a destructive command")
            expect(rows).to_have_count(initial_count + 1)
            clear.focus()
            page.keyboard.press("Enter")
            expect(clear_dialog).to_contain_text(f"Remove every entry from {title}?")
            clear_dialog.get_by_role("button", name="Clear list").click()
            expect(panel.get_by_text("No entries", exact=True)).to_be_visible()
            require(writes[-1]["cmd"] == command + "-remove" and writes[-1]["option"] == "all",
                    f"{command}: clear payload changed")
            expect(clear).to_be_disabled()
            expect(refresh).to_be_focused()

        controls.get_by_role("tab", name="Advanced").click()
        expect(controls.get_by_text("Command catalog", exact=True)).to_be_visible()
        controls.get_by_role("tab", name="Simple").click()
        expect(blocked.get_by_text("No entries", exact=True)).to_be_visible()
        require(not pageerrors, f"pageerror during server commands: {pageerrors}")
    print("PASS server commands grouping, list readback, failure and confirmation", flush=True)


def verify_usage_states(browser):
    state = {"fail": True, "data": USAGE_ROW, "available": True, "reads": 0}

    def commands_api(route):
        payload = command_request(route)
        cmd = payload["cmd"]
        if cmd == "h":
            data = command_help(payload["target"]) if state["available"] else ""
        elif cmd == "rsc":
            data = json.dumps({"servers": ["relay.example:21117"], "locked": False})
        elif cmd == "aur":
            data = "ALWAYS_USE_RELAY: false"
        elif cmd == "ml":
            data = "MUST_LOGIN: false"
        elif cmd == "u":
            state["reads"] += 1
            if state["fail"]:
                route.fulfill(json={"code": 101, "message": "Usage failed"})
                return
            data = state["data"]
        elif cmd in ("blocklist", "blacklist"):
            data = ""
        else:
            raise AssertionError(f"unexpected command: {payload}")
        route.fulfill(json={"code": 0, "data": data})

    with authenticated_context(browser) as context:
        context.route("**/api/admin/rustdesk/sendCmd", commands_api)
        context.route(re.compile(r"/api/admin/rustdesk/cmdList(?:\?.*)?$"),
                      lambda route: route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}}))
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        usage = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Usage"))
        expect(usage.get_by_role("alert")).to_contain_text("Failed to load")
        expect(usage.get_by_text("Failed to load", exact=True)).to_have_count(1)
        require(page.locator(".el-message--error").filter(has_text="Usage failed").count() == 0,
                "usage load failure duplicated its inline alert with an interceptor toast")
        expect(usage.locator(".data-table")).to_have_count(0)
        save_browser_screenshot(page, "usage-load-error-1280x900-en-light", full_page=True)
        state["fail"] = False
        usage.get_by_role("button", name="Refresh").click()
        expect(usage.locator(".data-table")).to_contain_text("192.0.2.10")
        for header in ("IP", "Time", "Total", "Highest", "Average", "Speed"):
            expect(usage.locator(".data-table th").filter(has_text=header).first).to_be_visible()
        state["data"] = ""
        usage.get_by_role("button", name="Refresh").click()
        expect(usage.get_by_text("No records", exact=True)).to_have_count(1)
        save_browser_screenshot(page, "usage-empty-1280x900-en-light", full_page=True)
        state["fail"] = True
        usage.get_by_role("button", name="Refresh").click()
        expect(usage.get_by_role("alert")).to_contain_text("Refresh failed; showing the last loaded list.")
        require(page.locator(".el-message--error").filter(has_text="Usage failed").count() == 0,
                "stale usage refresh duplicated its inline alert with an interceptor toast")
        expect(usage.locator(".data-table")).to_be_visible()
        expect(usage.get_by_text("Failed to load", exact=True)).to_have_count(0)
        save_browser_screenshot(page, "usage-stale-1280x900-en-light", full_page=True)
        state["available"] = False
        controls.get_by_role("button", name="Check availability").click()
        expect(usage.get_by_role("status")).to_contain_text("Unknown")
        expect(usage.get_by_text("Unknown", exact=True)).to_have_count(1)
        expect(usage.locator(".data-table")).to_have_count(0)
        save_browser_screenshot(page, "usage-unknown-1280x900-en-light", full_page=True)

        state["available"] = True
        state["fail"] = False
        state["data"] = USAGE_ROW
        controls.get_by_role("button", name="Check availability").click()
        expect(usage.locator(".usage-table-view")).to_be_visible()
        cells = usage.locator(".usage-table-view .el-table__body tbody tr").first.locator("td")
        expect(cells).to_have_text(["192.0.2.10:", "30s", "12.50MB", "128kb/s", "41kb/s", "52kb/s"])
        expect(usage.locator(".usage-record-view")).to_have_count(0)
        reads = state["reads"]
        try:
            usage.evaluate("el => el.style.width = '779px'")
            expect(usage.locator(".usage-record-view")).to_be_visible()
            expect(usage.locator(".usage-table-view")).to_have_count(0)
            expect(usage.locator(".usage-record dd").first).to_have_text("192.0.2.10:")
            usage.evaluate("el => el.style.width = '780px'")
            expect(usage.locator(".usage-table-view .data-table")).to_contain_text("192.0.2.10")
            expect(usage.locator(".usage-record-view")).to_have_count(0)
        finally:
            usage.evaluate("el => el.style.removeProperty('width')")
        require(state["reads"] == reads, "usage container resize refetched data")
        original_viewport = page.viewport_size
        try:
            page.set_viewport_size({"width": 390, "height": 844})
            expect(usage.locator(".usage-table-view")).to_have_count(0)
            expect(usage.locator(".usage-record-view")).to_be_visible()
            records = usage.locator(".usage-records")
            expect(records).to_be_visible()
            expect(records.locator("dt")).to_have_count(6)
            require(records.locator("dt").all_inner_texts() == ["IP", "Time", "Total", "Highest", "Average", "Speed"],
                    f"usage records lost labels: {records.locator('dt').all_inner_texts()}")
            require(records.locator("dd").all_inner_texts() == ["192.0.2.10:", "30s", "12.50MB", "128kb/s", "41kb/s", "52kb/s"],
                    f"usage records lost values: {records.locator('dd').all_inner_texts()}")
            require(page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth") <= 1,
                    "usage narrow layout overflowed the document")
            require(page.locator(".app-main").evaluate("el => el.scrollWidth - el.clientWidth") <= 1,
                    "usage narrow layout overflowed the main workspace")
            require(usage.evaluate("el => el.scrollWidth - el.clientWidth") <= 1,
                    "usage narrow layout overflowed the usage panel")
            save_browser_screenshot(page, "usage-records-390x844-en-light", full_page=True)
            require(state["reads"] == reads, "usage viewport resize refetched data")
            state["data"] = "\n".join(f"192.0.2.{i}: 30s 12.50MB 128kb/s 41kb/s 52kb/s" for i in range(1, 101))
            usage.get_by_role("button", name="Refresh").click()
            expect(records.locator(".usage-record")).to_have_count(100)
            expect(usage.locator(".usage-table-view")).to_have_count(0)
            reads = state["reads"]
            page.set_viewport_size(original_viewport)
            expect(usage.locator(".usage-table-view .el-table__body tbody tr")).to_have_count(100)
            expect(usage.locator(".usage-record-view")).to_have_count(0)
            require(state["reads"] == reads, "usage resize with populated data refetched data")
            page.set_viewport_size({"width": 390, "height": 844})
            expect(records.locator(".usage-record")).to_have_count(100)
            expect(usage.locator(".usage-table-view")).to_have_count(0)
            state["data"] = ""
            usage.get_by_role("button", name="Refresh").click()
            expect(usage.get_by_text("No records", exact=True)).to_have_count(1)
            expect(usage.get_by_text("No records", exact=True)).to_be_visible()
            expect(usage.locator(".usage-records")).to_have_count(0)
            save_browser_screenshot(page, "usage-empty-390x844-en-light", full_page=True)
        finally:
            if original_viewport:
                page.set_viewport_size(original_viewport)
        require(not pageerrors, f"pageerror during usage states: {pageerrors}")
    print("PASS usage states: error, localized headers, empty, stale, unknown and narrow records without duplicate copy", flush=True)


def verify_command_capabilities(browser):
    state = {"id": "always-use-relay(aur) [Y|N]\npeer-counts\n", "relay": None, "aur": "ok"}

    def commands_api(route):
        payload = command_request(route)
        cmd = payload["cmd"]
        option = payload.get("option", "")
        if cmd == "h":
            key = "id" if payload["target"] == "21115" else "relay"
            if state[key] is None:
                route.fulfill(json={"code": 101, "message": "Probe failed"})
                return
            route.fulfill(json={"code": 0, "data": state[key]})
            return
        if cmd in ("rsc", "rs"):
            data = json.dumps({"servers": ["relay.example:21117"], "locked": False}) if cmd == "rsc" else ""
        elif cmd == "aur":
            if state["aur"] == "empty":
                data = ""
            elif state["aur"] == "save_fail" and option:
                route.fulfill(json={"code": 101, "message": "Raw runtime failure"})
                return
            else:
                data = "" if option else "ALWAYS_USE_RELAY: false"
        elif cmd == "ml":
            data = "" if option else "MUST_LOGIN: false"
        elif cmd == "u":
            data = USAGE_ROW
        elif cmd == "blocklist":
            data = "192.0.2.10"
        elif cmd == "blacklist":
            data = "203.0.113.8"
        else:
            raise AssertionError(f"unexpected command: {payload}")
        route.fulfill(json={"code": 0, "data": data})

    with authenticated_context(browser) as context:
        context.route("**/api/admin/rustdesk/sendCmd", commands_api)
        context.route(re.compile(r"/api/admin/rustdesk/cmdList(?:\?.*)?$"),
                      lambda route: route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}}))
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        capabilities = controls.locator("div.mb-15[role='status']")
        check = controls.get_by_role("button", name="Check availability")
        panels = controls.locator(".command-panel")
        relay_panel = panels.filter(has=page.get_by_role("heading", name="Relay servers"))
        always = panels.filter(has=page.get_by_role("heading", name="Always use relay"))
        must = panels.filter(has=page.get_by_role("heading", name="Require login"))
        usage = panels.filter(has=page.get_by_role("heading", name="Usage"))
        blocked = panels.filter(has=page.get_by_role("heading", name="Blocked IPs"))
        limited = panels.filter(has=page.get_by_role("heading", name="Speed-limited IPs"))

        # ID target available without a must-login line: must-login disabled, relay list works,
        # relay-target lists stay unknown until the relay target answers.
        expect(capabilities).to_contain_text("ID server: Available")
        expect(capabilities).to_contain_text("Relay Server: Availability check failed")
        expect(controls.get_by_text("This ID server does not advertise must-login support.", exact=True)).to_be_visible()
        expect(must.get_by_role("status")).to_contain_text("Unknown")
        expect(must.get_by_role("switch")).to_have_count(0)
        expect(must.get_by_role("button", name="Save", exact=True)).to_be_disabled()
        expect(relay_panel.get_by_role("textbox", name="Relay servers")).to_have_value("relay.example:21117")
        expect(relay_panel.get_by_role("button", name="Save", exact=True)).to_be_enabled()
        expect(always).to_contain_text("Disabled")
        expect(always.get_by_role("switch")).to_have_count(1)
        for panel in (usage, blocked, limited):
            expect(panel.get_by_role("status")).to_contain_text("Unknown")
            expect(panel.get_by_role("button", name="Refresh", exact=True)).to_be_disabled()
        expect(blocked.get_by_role("button", name="Add", exact=True)).to_be_disabled()
        expect(limited.get_by_role("button", name="Add", exact=True)).to_be_disabled()
        require(page.locator(".el-message--error").count() == 0, "capability probe failure showed an error toast")
        require(page.locator(".el-message").filter(has_text="Probe failed").count() == 0,
                "capability probe failure leaked the raw response")
        save_browser_screenshot(page, "capabilities-id-only-1280x900-en-light", full_page=True)

        # Relay target available only: relay-target operations work while ID-target controls stay unknown.
        state["id"] = None
        state["relay"] = RELAY_HELP
        check.click()
        expect(capabilities).to_contain_text("ID server: Availability check failed")
        expect(capabilities).to_contain_text("Relay Server: Available")
        expect(controls.get_by_text("This ID server does not advertise must-login support.", exact=True)).to_have_count(0)
        expect(relay_panel.get_by_role("status")).to_contain_text("Unknown")
        expect(relay_panel.get_by_role("textbox", name="Relay servers")).to_be_disabled()
        expect(relay_panel.get_by_role("button", name="Save", exact=True)).to_be_disabled()
        expect(always.get_by_role("status")).to_contain_text("Unknown")
        expect(always.get_by_role("switch")).to_have_count(0)
        expect(must.get_by_role("status")).to_contain_text("Unknown")
        expect(usage.locator(".data-table")).to_contain_text("192.0.2.10")
        expect(blocked.locator(".command-ip-list li")).to_contain_text("192.0.2.10")
        expect(limited.locator(".command-ip-list li")).to_contain_text("203.0.113.8")
        expect(blocked.get_by_role("button", name="Add", exact=True)).to_be_enabled()
        expect(limited.get_by_role("button", name="Add", exact=True)).to_be_enabled()
        require(page.locator(".el-message--error").count() == 0, "relay-only capability probe showed an error toast")
        save_browser_screenshot(page, "capabilities-relay-only-1280x900-en-light", full_page=True)

        # Both targets unavailable: all panels report unknown, probe failure stays inline.
        state["id"] = None
        state["relay"] = None
        check.click()
        expect(capabilities).to_contain_text("ID server: Availability check failed")
        expect(capabilities).to_contain_text("Relay Server: Availability check failed")
        for panel in (relay_panel, always, must, usage, blocked, limited):
            expect(panel.get_by_role("status")).to_contain_text("Unknown")
        for panel in (always, must):
            expect(panel.get_by_role("switch")).to_have_count(0)
        for panel in (usage, blocked, limited):
            expect(panel.get_by_role("button", name="Refresh", exact=True)).to_be_disabled()
        require(page.locator(".el-message--error").count() == 0, "unavailable probes showed an error toast")
        require(page.locator(".el-message").filter(has_text="Probe failed").count() == 0,
                "unavailable probes leaked the raw response")
        save_browser_screenshot(page, "capabilities-unavailable-1280x900-en-light", full_page=True)

        # Invalid/empty runtime response keeps the toggle unknown and unavailable.
        state["id"] = ID_HELP
        state["relay"] = RELAY_HELP
        state["aur"] = "empty"
        check.click()
        expect(capabilities).to_contain_text("ID server: Available")
        expect(capabilities).to_contain_text("Relay Server: Available")
        expect(always.get_by_role("status")).to_contain_text("Unknown")
        expect(always.get_by_role("switch")).to_have_count(0)
        expect(always.get_by_role("button", name="Save", exact=True)).to_be_disabled()
        expect(must.get_by_role("switch")).to_have_count(1)
        require(page.locator(".el-message--error").count() == 0, "empty runtime response showed an error toast")

        # Runtime save failure stays inline without a duplicate raw toast.
        state["aur"] = "save_fail"
        always.get_by_role("button", name="Refresh", exact=True).click()
        expect(always.get_by_role("switch")).to_have_count(1)
        expect(always).to_contain_text("Disabled")
        always_switch = always.get_by_role("switch", name="Always use relay")
        always_switch.focus()
        page.keyboard.press("Space")
        always_save = always.get_by_role("button", name="Save", exact=True)
        expect(always_save).to_be_enabled()
        always_save.focus()
        page.keyboard.press("Enter")
        expect(always.get_by_role("alert")).to_contain_text("Operation failed")
        expect(always.get_by_role("status")).to_contain_text("Unknown")
        expect(always.get_by_role("switch")).to_have_count(0)
        expect(always_save).to_be_disabled()
        require(page.locator(".el-message--error").count() == 0, "runtime save failure showed a duplicate error toast")
        require(page.locator(".el-message").filter(has_text="Raw runtime failure").count() == 0,
                "runtime save failure leaked the raw server message")
        require(not pageerrors, f"pageerror during capability/runtime checks: {pageerrors}")
    print("PASS command capabilities and runtime unknown/failure states", flush=True)


def verify_public_key_fallback(browser):
    pending, fail = [], [False]

    def settings_api(route):
        if fail[0]:
            route.fulfill(status=500, json={"code": 500, "message": "Load failed", "data": None})
        else:
            pending.append(route)

    with authenticated_context(browser) as context:
        context.route(re.compile(r"/api/admin/config/product_settings(?:\?.*)?$"), settings_api)
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
        wait_pending(page, pending, "initial settings request was not held")
        editor = page.locator(".product-settings")
        expect(editor.get_by_role("status")).to_contain_text("Loading")
        expect(editor.get_by_text("Public key", exact=True)).to_have_count(0)
        pending.pop().fulfill(json={"code": 0, "data": product_fixture()})
        expect(editor.get_by_role("tab").first).to_be_visible()
        expect(editor.get_by_text("Public key", exact=True)).not_to_be_visible()
        editor.get_by_role("tab", name="Client connection", exact=False).click()
        expect(editor.get_by_text("Public key", exact=True)).to_be_visible()
        fail[0] = True
        page.reload(wait_until="domcontentloaded")
        expect(editor.locator(".el-alert--error")).to_contain_text("Failed to load")
        expect(editor.get_by_text("Public key", exact=True)).to_be_visible()
        expect(editor).to_contain_text("public-key")
        require(not pageerrors, f"pageerror during public-key loading states: {pageerrors}")
    print("PASS settings public key fallback hidden during load and retained on failed load", flush=True)


def verify_command_error_feedback(browser):
    expected = {"en": "Operation failed", "ru": "Операция не выполнена", "zh-CN": "操作失败"}
    for lang, message in expected.items():
        with browser.new_context(locale=lang, viewport={"width": 1280, "height": 900}) as context:
            context.set_default_timeout(20000)

            def commands_api(route):
                payload = command_request(route)
                cmd = payload["cmd"]
                if cmd == "rs":
                    route.fulfill(json={"code": 101, "message": "Save failed"})
                    return
                values = command_responses(payload["target"])
                route.fulfill(json={"code": 0, "data": values[cmd]})

            context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
            context.route("**/api/admin/rustdesk/sendCmd", commands_api)
            context.route(re.compile(r"/api/admin/rustdesk/cmdList(?:\?.*)?$"),
                          lambda route: route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}}))
            context.add_init_script(
                "localStorage.setItem('access_token', 'sidebar-test-token');"
                f"localStorage.setItem('lang', {json.dumps(lang)})")
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
            expect(page.locator("html")).to_have_attribute("lang", lang)
            catalog_data = catalog(lang)
            controls = page.locator(".server-control-page")
            headings = controls.locator(".command-panel .card-title")
            expect(headings).to_have_count(6)
            expected_titles = [translate(catalog_data, key) for key in (
                "CommandRelayServers", "CommandAlwaysRelay", "CommandMustLogin",
                "CommandBlocklist", "CommandBlacklist", "CommandUsage")]
            rendered_titles = headings.all_inner_texts()
            require(rendered_titles == expected_titles,
                    f"{lang}: command panel headings {rendered_titles} != {expected_titles}")
            require(all("(" not in title and ")" not in title for title in rendered_titles),
                    f"{lang}: command panel headings contain parenthesized aliases")
            usage_panel = controls.locator(".command-panel").filter(
                has=page.get_by_role("heading", name=expected_titles[-1], exact=True))
            expect(usage_panel.locator(".usage-table-view .data-table")).to_contain_text("192.0.2.10")
            expected_headers = [translate(catalog_data, key) for key in (
                "CommandUsageIp", "CommandUsageTime", "CommandUsageTotal",
                "CommandUsageHighest", "CommandUsageAvg", "CommandUsageSpeed")]
            rendered_headers = usage_panel.locator(".usage-table-view .data-table th .cell").all_inner_texts()
            require(rendered_headers == expected_headers,
                    f"{lang}: usage table headers {rendered_headers} != {expected_headers}")
            controls.get_by_role("tab", name=translate(catalog_data, "Advanced"), exact=True).click()
            controls.get_by_role("button", name=translate(catalog_data, "CommandCreate"), exact=True).click()
            create_dialog = page.get_by_role("dialog", name=translate(catalog_data, "CommandCreate"))
            expect(create_dialog).to_be_visible()
            close_labels = {"en": "Close this dialog", "ru": "Закрыть это диалоговое окно", "zh-CN": "关闭此对话框"}
            dialog_close = create_dialog.locator(".el-dialog__headerbtn")
            expect(dialog_close).to_have_accessible_name(close_labels[lang])
            require(dialog_close.get_attribute("aria-label") == close_labels[lang],
                    f"{lang}: dialog close accessible label was {dialog_close.get_attribute('aria-label')!r}")
            if lang == "ru":
                require(dialog_close.get_attribute("aria-label") != "Close this dialog",
                        "ru dialog close button fell back to English")
            page.keyboard.press("Escape")
            expect(create_dialog).not_to_be_visible()
            controls.get_by_role("tab", name=translate(catalog_data, "Simple"), exact=True).click()
            panel = page.locator(".command-policies .command-panel").filter(has=page.locator(".el-input__inner"))
            expect(panel).to_have_count(1)
            relay_input = panel.locator("input.el-input__inner")
            expect(relay_input).to_have_value("relay.example:21117")
            relay_input.fill("relay2.example:21117")
            panel.locator("button.el-button--primary").click()
            toasts = page.locator(".el-message--error")
            expect(toasts.filter(has_text=message)).to_be_visible()
            page.wait_for_timeout(50)
            require(toasts.count() == 1,
                    f"{lang}: relay save failure showed {toasts.count()} error toasts instead of one")
            require(toasts.locator(".el-message__content").all_inner_texts() == [message],
                    f"{lang}: relay save failure didn't show only the localized error toast")
            require(not pageerrors, f"pageerror during {lang} command error feedback: {pageerrors}")
    print("PASS localized command headings/usage headers and one error toast without raw duplicate (en, ru, zh-CN)", flush=True)


def verify_app_dialog_consumer(browser):
    pending, hold, created = [], [False], []

    def create_api(route):
        if hold[0]:
            hold[0] = False
            pending.append(route)
        else:
            created.append(route.request.post_data_json)
            route.fulfill(json={"code": 0, "data": None})

    with authenticated_context(browser) as context:
        context.route("**/api/admin/device_group/create", create_api)
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/devices/groups", wait_until="domcontentloaded")
        create_button = page.get_by_role("button", name="Create", exact=True)
        expect(create_button).to_be_visible()
        page.wait_for_load_state("networkidle")
        create_button.click()
        dialog = page.get_by_role("dialog", name="Create")
        expect(dialog).to_be_visible()
        name = dialog.get_by_role("textbox", name="Name")
        name.fill("Lab devices")
        confirm = dialog.get_by_role("button", name="Create", exact=True)
        hold[0] = True
        confirm.focus()
        page.keyboard.press("Enter")
        expect(confirm).to_be_disabled()
        wait_pending(page, pending, "group create request was not held")
        require_focus_within(dialog, "async group dialog lost focus to body while busy")
        for key in ("Tab", "Shift+Tab"):
            page.keyboard.press(key)
            require_focus_within(dialog, f"{key} escaped a busy group dialog")
        page.keyboard.press("Escape")
        expect(dialog).to_be_visible()
        pending.pop().fulfill(json={"code": 101, "message": "Create failed"})
        expect(confirm).to_be_enabled()
        expect(name).to_be_focused()
        for key in ("Tab", "Shift+Tab"):
            page.keyboard.press(key)
            require_focus_within(dialog, f"{key} escaped a group dialog after failure")
        dialog.get_by_role("button", name="Cancel").click()
        expect(dialog).not_to_be_visible()
        expect(create_button).to_be_focused()
        create_button.click()
        dialog = page.get_by_role("dialog", name="Create")
        dialog.get_by_role("textbox", name="Name").fill("Lab devices")
        dialog.get_by_role("button", name="Create", exact=True).click()
        expect(dialog).not_to_be_visible()
        require(created and created[-1]["name"] == "Lab devices", "group create payload changed")
        require(not pageerrors, f"pageerror during group dialog consumer: {pageerrors}")
    print("PASS shared AppDialog consumer: group create busy, failure, cancel and success focus", flush=True)


def verify_catalog(browser):
    rows = [
        {"id": 1, "cmd": "h", "alias": "help", "option": "", "target": "21115", "explain": "Help"},
        {"id": 2, "cmd": "u", "alias": "usage", "option": "", "target": "21117", "explain": "Usage"},
    ]
    state = {
        "list_fail": True,
        "hold_list": False,
        "create_fail": True,
        "update_fail": True,
        "delete_fail": True,
        "next_id": 3,
    }
    pending, mutations, send_calls = [], [], []

    def api(route):
        path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
        if path == "rustdesk/cmdList":
            if state["hold_list"]:
                state["hold_list"] = False
                pending.append(route)
                return
            if state["list_fail"]:
                route.fulfill(json={"code": 101, "message": "Load failed"})
                return
            route.fulfill(json={"code": 0, "data": {"list": rows, "total": len(rows)}})
            return
        if path in ("rustdesk/cmdCreate", "rustdesk/cmdUpdate", "rustdesk/cmdDelete"):
            payload = route.request.post_data_json
            mutations.append((path, payload))
            if path == "rustdesk/cmdCreate":
                if state["create_fail"]:
                    state["create_fail"] = False
                    route.fulfill(json={"code": 101, "message": "Raw create failure"})
                    return
                created = dict(payload)
                created["id"] = state["next_id"]
                state["next_id"] += 1
                rows.append(created)
                route.fulfill(json={"code": 0, "data": None})
                return
            if path == "rustdesk/cmdUpdate":
                if state["update_fail"]:
                    state["update_fail"] = False
                    route.fulfill(json={"code": 101, "message": "Raw update failure"})
                    return
                for row in rows:
                    if row["id"] == payload["id"]:
                        row.update(payload)
                route.fulfill(json={"code": 0, "data": None})
                return
            if state["delete_fail"]:
                state["delete_fail"] = False
                route.fulfill(json={"code": 101, "message": "Raw delete failure"})
                return
            rows[:] = [row for row in rows if row["id"] != payload["id"]]
            route.fulfill(json={"code": 0, "data": None})
            return
        if path == "rustdesk/sendCmd":
            payload = command_request(route)
            cmd = payload["cmd"]
            if cmd == "test":
                send_calls.append(payload)
                if state.get("send_fail"):
                    route.fulfill(json={"code": 101, "message": "Raw send failure"})
                    return
                route.fulfill(json={"code": 0, "data": "result line 1\nresult line 2"})
                return
            values = command_responses(payload["target"])
            route.fulfill(json={"code": 0, "data": values[cmd]})
            return
        mock_sidebar_api(route)

    def dialog_metrics(locator):
        return locator.evaluate("""el => {
            const cs = getComputedStyle(el)
            const rect = node => { const r = node.getBoundingClientRect(); return {x: r.x, y: r.y, width: r.width, height: r.height, right: r.right, bottom: r.bottom} }
            const header = el.querySelector('.el-dialog__header')
            const footer = el.querySelector('.el-dialog__footer')
            const appFooter = el.querySelector('.app-dialog__footer')
            const body = el.querySelector('.app-dialog__body')
            const hs = header ? getComputedStyle(header) : null
            const fs = appFooter ? getComputedStyle(appFooter) : null
            const bs = body ? getComputedStyle(body) : null
            const overlay = el.closest('.el-overlay')
            return {
                box: rect(el),
                maxWidth: cs.maxWidth,
                headerPadding: hs ? [hs.paddingTop, hs.paddingRight, hs.paddingBottom, hs.paddingLeft].map(parseFloat) : null,
                footerPadding: footer ? getComputedStyle(footer).padding : null,
                appFooterPadding: fs ? [fs.paddingTop, fs.paddingRight, fs.paddingBottom, fs.paddingLeft].map(parseFloat) : null,
                bodyMaxHeight: bs ? parseFloat(bs.maxHeight) : null,
                bodyOverflowY: bs ? bs.overflowY : null,
                bodyScrollHeight: body ? body.scrollHeight : null,
                bodyClientHeight: body ? body.clientHeight : null,
                footerButtons: Array.from(el.querySelectorAll('.app-dialog__footer .el-button')).map(rect),
                overlayOverflow: overlay ? overlay.scrollWidth - overlay.clientWidth : null,
                documentOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            }
        }""")

    with authenticated_context(browser, viewport=(1280, 900)) as context:
        context.grant_permissions(["clipboard-read", "clipboard-write"])
        context.route("**/api/admin/**", api)
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        controls.get_by_role("tab", name="Advanced", exact=True).click()
        list_body = controls.locator(".list-body")
        expect(list_body).to_be_visible()

        error_alert = list_body.locator(".data-table__empty [role=alert]")
        expect(error_alert).to_be_visible()
        expect(error_alert).to_contain_text("Failed to load")
        expect(list_body.get_by_role("alert")).to_have_count(1)
        expect(list_body.get_by_text("No records", exact=True)).to_have_count(0)
        expect(list_body.get_by_role("button", name="Refresh")).to_have_count(2)
        require(page.locator(".el-message--error").count() == 0, "list load failure showed an interceptor toast")
        require(page.locator(".el-message").filter(has_text="Load failed").count() == 0,
                "list load failure leaked the raw server message")
        save_browser_screenshot(page, "catalog-list-error-1280x900-en-light", full_page=True)

        state["list_fail"] = False
        state["hold_list"] = True
        retry = error_alert.get_by_role("button", name="Refresh", exact=True)
        retry.focus()
        page.keyboard.press("Enter")
        wait_pending(page, pending, "list retry request was not held")
        expect(list_body.locator(".el-loading-mask:visible").first).to_be_visible()
        require_focus_within(list_body, "list retry dropped focus outside the catalog while loading")
        pending.pop().fulfill(json={"code": 0, "data": {"list": rows, "total": len(rows)}})
        pending.clear()
        table_rows = list_body.locator(".el-table__body tbody tr")
        expect(table_rows).to_have_count(2)
        expect(list_body).to_contain_text("help")
        require_focus_within(list_body, "list retry did not keep focus inside the catalog after rows rendered")

        top_refresh = list_body.locator(".page-section__actions").get_by_role("button", name="Refresh", exact=True)
        state["hold_list"] = True
        top_refresh.focus()
        page.keyboard.press("Enter")
        expect(top_refresh).to_be_disabled()
        wait_pending(page, pending, "catalog refresh request was not held")
        require_focus_within(list_body, "catalog refresh dropped focus outside the catalog while loading")
        pending.pop().fulfill(json={"code": 0, "data": {"list": rows, "total": len(rows)}})
        pending.clear()
        expect(top_refresh).to_be_enabled()
        expect(top_refresh).to_be_focused()

        # A failed refresh hides stale rows behind the DataTable error state and recovers on retry.
        state["list_fail"] = True
        top_refresh.click()
        failed_alert = list_body.locator(".data-table__empty [role=alert]")
        expect(failed_alert).to_be_visible()
        expect(failed_alert).to_contain_text("Failed to load")
        expect(list_body.get_by_role("alert")).to_have_count(1)
        expect(list_body.get_by_text("No records", exact=True)).to_have_count(0)
        expect(table_rows).to_have_count(0)
        require(list_body.get_by_text("help", exact=True).count() == 0,
                "failed catalog refresh kept stale rows visible")
        state["list_fail"] = False
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdList")):
            failed_alert.get_by_role("button", name="Refresh", exact=True).click()
        expect(table_rows).to_have_count(2)
        expect(list_body).to_contain_text("help")
        expect(list_body.get_by_role("alert")).to_have_count(0)

        # Row action overflow commands restore focus to the surviving trigger.
        restore_row = table_rows.filter(has_text="h")
        restore_trigger = restore_row.locator(".row-actions__trigger")
        restore_trigger.click()
        expect(page.locator(".row-actions-menu:visible")).to_be_visible()
        page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text="Edit").click()
        edit_probe = page.get_by_role("dialog", name="Edit command")
        expect(edit_probe).to_be_visible()
        page.keyboard.press("Escape")
        expect(edit_probe).not_to_be_visible()
        expect(restore_trigger).to_be_focused()
        restore_trigger.focus()
        expect(restore_trigger).to_be_focused()
        page.keyboard.press("Enter")
        expect(page.locator(".row-actions-menu:visible")).to_be_visible()
        page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text="Edit").click()
        edit_probe = page.get_by_role("dialog", name="Edit command")
        expect(edit_probe).to_be_visible()
        page.keyboard.press("Escape")
        expect(edit_probe).not_to_be_visible()
        expect(restore_trigger).to_be_focused()
        restore_trigger.click()
        expect(page.locator(".row-actions-menu:visible")).to_be_visible()
        page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text="Delete").click()
        delete_probe = page.locator(".el-message-box:visible")
        expect(delete_probe).to_be_visible()
        delete_probe.get_by_role("button", name="Cancel", exact=True).click()
        expect(delete_probe).not_to_be_visible()
        expect(restore_trigger).to_be_focused()
        expect(table_rows).to_have_count(2)

        # Create validation, failure and success.
        list_body.get_by_role("button", name="Create command", exact=True).click()
        create_dialog = page.get_by_role("dialog", name="Create command")
        expect(create_dialog).to_be_visible()
        mutations_before = len(mutations)
        create_dialog.get_by_role("button", name="Create", exact=True).click()
        expect(page.locator(".el-message--warning").filter(has_text="Enter a command and select a server.")).to_be_visible()
        require(len(mutations) == mutations_before, "empty command creation sent a request")
        create_dialog.get_by_role("textbox", name="Command", exact=True).fill("newcmd")
        create_dialog.get_by_role("textbox", name="Alias", exact=True).fill("alias1")
        create_dialog.get_by_role("textbox", name="Arguments / example", exact=True).fill("opt")
        create_dialog.get_by_role("textbox", name="Description", exact=True).fill("explain")
        create_dialog.locator(".el-radio", has_text="ID server").click()
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdCreate")) as create_fail_response:
            create_dialog.get_by_role("button", name="Create", exact=True).click()
        require(create_fail_response.value.ok, "create failure response was not delivered")
        error_toasts = page.locator(".el-message--error")
        expect(error_toasts.filter(has_text="Operation failed")).to_be_visible()
        require(error_toasts.count() == 1, f"create failure showed {error_toasts.count()} error toasts instead of one")
        require(error_toasts.locator(".el-message__content").all_inner_texts() == ["Operation failed"],
                "create failure did not show only the localized error toast")
        require(page.locator(".el-message").filter(has_text="Raw create failure").count() == 0,
                "create failure leaked the raw server message into a toast")
        expect(create_dialog).to_be_visible()
        expect(create_dialog.get_by_role("textbox", name="Command", exact=True)).to_have_value("newcmd")
        expect(create_dialog.get_by_role("textbox", name="Alias", exact=True)).to_have_value("alias1")
        require(mutations[-1][0] == "rustdesk/cmdCreate" and mutations[-1][1]["cmd"] == "newcmd",
                "create failure sent an unexpected payload")
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdCreate")) as create_ok_response:
            create_dialog.get_by_role("button", name="Create", exact=True).click()
        require(create_ok_response.value.ok, "create success response was not delivered")
        expect(create_dialog).not_to_be_visible()
        expect(table_rows).to_have_count(3)
        expect(table_rows.filter(has_text="newcmd")).to_have_count(1)
        expect(page.locator(".el-message--success").filter(has_text="Operation Success").last).to_be_visible()

        # Edit failure and success through the row action menu.
        row = table_rows.filter(has_text="newcmd")
        row.locator(".row-actions__trigger").click()
        edit_item = page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text="Edit")
        expect(edit_item).to_be_visible()
        edit_item.click()
        edit_dialog = page.get_by_role("dialog", name="Edit command")
        expect(edit_dialog).to_be_visible()
        edit_inputs = edit_dialog.get_by_role("textbox")
        edit_values = [edit_inputs.nth(index).input_value() for index in range(edit_inputs.count())]
        require(edit_values == ["newcmd", "alias1", "opt", "explain"],
                f"edit dialog did not prefill values: {edit_values}")
        edit_inputs.nth(1).fill("alias2")
        expect(page.locator(".el-message--error")).to_have_count(0, timeout=5000)
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdUpdate")) as update_fail_response:
            edit_dialog.get_by_role("button", name="Save", exact=True).click()
        require(update_fail_response.value.ok, "update failure response was not delivered")
        expect(page.locator(".el-message--error")).to_have_count(1)
        expect(page.locator(".el-message--error").filter(has_text="Operation failed")).to_be_visible()
        require(page.locator(".el-message--error .el-message__content").all_inner_texts() == ["Operation failed"],
                "update failure did not show only the localized error toast")
        require(page.locator(".el-message").filter(has_text="Raw update failure").count() == 0,
                "update failure leaked the raw server message into a toast")
        expect(edit_dialog).to_be_visible()
        expect(edit_inputs.nth(1)).to_have_value("alias2")
        expect(table_rows.filter(has_text="newcmd")).to_contain_text("alias1")
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdUpdate")) as update_ok_response:
            edit_dialog.get_by_role("button", name="Save", exact=True).click()
        require(update_ok_response.value.ok, "update success response was not delivered")
        expect(edit_dialog).not_to_be_visible()
        expect(table_rows.filter(has_text="newcmd")).to_contain_text("alias2")
        expect(page.locator(".el-message--success").filter(has_text="Operation Success").last).to_be_visible()

        # Delete failure keeps the row, success removes it.
        row = table_rows.filter(has_text="newcmd")
        row.locator(".row-actions__trigger").click()
        delete_item = page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text="Delete")
        expect(delete_item).to_be_visible()
        delete_item.click()
        delete_confirm = page.locator(".el-message-box:visible")
        expect(delete_confirm).to_be_visible()
        expect(page.locator(".el-message--error")).to_have_count(0, timeout=5000)
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdDelete")) as delete_fail_response:
            delete_confirm.get_by_role("button", name="Confirm", exact=True).click()
        require(delete_fail_response.value.ok, "delete failure response was not delivered")
        expect(page.locator(".el-message--error")).to_have_count(1)
        expect(page.locator(".el-message--error").filter(has_text="Operation failed")).to_be_visible()
        require(page.locator(".el-message--error .el-message__content").all_inner_texts() == ["Operation failed"],
                "delete failure did not show only the localized error toast")
        require(page.locator(".el-message").filter(has_text="Raw delete failure").count() == 0,
                "delete failure leaked the raw server message into a toast")
        expect(table_rows).to_have_count(3)
        expect(table_rows.filter(has_text="newcmd")).to_have_count(1)
        row = table_rows.filter(has_text="newcmd")
        row.locator(".row-actions__trigger").click()
        delete_item = page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text="Delete")
        expect(delete_item).to_be_visible()
        delete_item.click()
        delete_confirm = page.locator(".el-message-box:visible")
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/cmdDelete")) as delete_ok_response:
            delete_confirm.get_by_role("button", name="Confirm", exact=True).click()
        require(delete_ok_response.value.ok, "delete success response was not delivered")
        expect(table_rows).to_have_count(2)
        expect(table_rows.filter(has_text="newcmd")).to_have_count(0)
        expect(page.locator(".el-message--success").filter(has_text="Operation Success").last).to_be_visible()

        # Send dialog from the toolbar: cancel, confirm success, copy/clear and inline failure.
        list_body.get_by_role("button", name="Send to ID server", exact=True).click()
        send_dialog = page.get_by_role("dialog", name="Send Cmd")
        expect(send_dialog).to_be_visible()
        send_inputs = send_dialog.locator("input")
        send_inputs.nth(0).fill("test")
        send_inputs.nth(1).fill("arg")
        send_dialog.get_by_role("button", name="Send", exact=True).click()
        send_confirm = page.locator(".el-message-box:visible")
        expect(send_confirm).to_be_visible()
        expect(send_confirm).to_contain_text("Send command to ID server?")
        expect(send_confirm).to_contain_text("test arg")
        send_confirm.get_by_role("button", name="Cancel", exact=True).click()
        expect(send_confirm).not_to_be_visible()
        require(not send_calls, "cancelled send still sent the command")
        expect(send_dialog).to_be_visible()
        send_dialog.get_by_role("button", name="Send", exact=True).click()
        send_confirm = page.locator(".el-message-box:visible")
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/sendCmd")) as send_ok_response:
            send_confirm.get_by_role("button", name="Send", exact=True).click()
        require(send_ok_response.value.ok, "send success response was not delivered")
        toolbar = send_dialog.locator(".command-result-toolbar")
        expect(toolbar).to_contain_text("Command sent")
        result_area = send_dialog.locator(".command-result textarea")
        expect(result_area).to_have_value("result line 1\nresult line 2")
        require(result_area.get_attribute("readonly") is not None, "command result textarea is not read-only")
        copy_button = send_dialog.get_by_role("button", name="Copy", exact=True)
        clear_button = send_dialog.get_by_role("button", name="Clear", exact=True)
        expect(copy_button).to_be_enabled()
        expect(clear_button).to_be_enabled()
        save_browser_screenshot(page, "catalog-send-result-1280x900-en-light")
        copy_button.click()
        expect(page.locator(".el-message--success").filter(has_text="Copy Success")).to_be_visible()
        require(page.evaluate("navigator.clipboard.readText()") == "result line 1\nresult line 2",
                "copy did not place the command result on the clipboard")
        clear_button.click()
        expect(result_area).to_have_value("")
        expect(copy_button).to_be_disabled()
        expect(clear_button).to_be_disabled()
        state["send_fail"] = True
        send_inputs.nth(0).fill("test")
        expect(page.locator(".el-message--error")).to_have_count(0, timeout=5000)
        send_dialog.get_by_role("button", name="Send", exact=True).click()
        send_confirm = page.locator(".el-message-box:visible")
        with page.expect_response(lambda response: response.url.split("?")[0].endswith("/rustdesk/sendCmd")) as send_fail_response:
            send_confirm.get_by_role("button", name="Send", exact=True).click()
        require(send_fail_response.value.ok, "send failure response was not delivered")
        expect(toolbar).to_contain_text("Failed to load")
        expect(result_area).to_have_value("")
        expect(copy_button).to_be_disabled()
        expect(clear_button).to_be_disabled()
        expect(page.locator(".el-message--error")).to_have_count(0)
        require(page.locator(".el-message").filter(has_text="Raw send failure").count() == 0,
                "send failure leaked the raw server message into a toast")

        # Dialog geometry, focus wrapping and artifacts at desktop and narrow viewports.
        wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
        dialog = page.locator(".el-dialog.app-dialog:visible")
        desktop_send = dialog_metrics(dialog)
        box = desktop_send["box"]
        require(abs(box["width"] - 600) <= 2, f"desktop dialog width changed: {desktop_send}")
        require(abs((box["x"] + box["right"]) / 2 - 640) <= 2, f"desktop dialog is not centered: {desktop_send}")
        require(desktop_send["maxWidth"] != "none", "desktop dialog lost its responsive max-width")
        require(abs(desktop_send["bodyMaxHeight"] - 540) <= 1 and desktop_send["bodyOverflowY"] == "auto",
                f"desktop dialog body max-height/overflow changed: {desktop_send}")
        require(desktop_send["bodyScrollHeight"] > desktop_send["bodyClientHeight"],
                "send dialog body did not scroll within max-height")
        require(desktop_send["headerPadding"] == [24, 64, 16, 24],
                f"dialog header padding changed: {desktop_send}")
        require(desktop_send["documentOverflow"] <= 1 and desktop_send["overlayOverflow"] <= 1,
                f"desktop dialog overflowed: {desktop_send}")
        page.keyboard.press("Escape")
        expect(send_dialog).not_to_be_visible()

        list_body.get_by_role("button", name="Create command", exact=True).click()
        create_dialog = page.get_by_role("dialog", name="Create command")
        expect(create_dialog).to_be_visible()
        wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
        dialog = page.locator(".el-dialog.app-dialog:visible")
        desktop_create = dialog_metrics(dialog)
        require(abs(desktop_create["box"]["width"] - 600) <= 2 and abs((desktop_create["box"]["x"] + desktop_create["box"]["right"]) / 2 - 640) <= 2,
                f"desktop create dialog geometry changed: {desktop_create}")
        require(desktop_create["headerPadding"] == [24, 64, 16, 24], f"create dialog header padding changed: {desktop_create}")
        require(desktop_create["footerPadding"] == "0px" and desktop_create["appFooterPadding"] == [16, 24, 16, 24],
                f"create dialog footer padding changed: {desktop_create}")
        require(abs(desktop_create["bodyMaxHeight"] - 540) <= 1 and desktop_create["bodyOverflowY"] == "auto",
                f"create dialog body max-height/overflow changed: {desktop_create}")
        require(len(desktop_create["footerButtons"]) == 2 and
                all(button["x"] >= 0 and button["right"] <= 1280 and button["bottom"] <= 900 for button in desktop_create["footerButtons"]),
                f"desktop dialog footer actions are unreachable: {desktop_create}")
        require(desktop_create["documentOverflow"] <= 1 and desktop_create["overlayOverflow"] <= 1,
                f"desktop create dialog overflowed: {desktop_create}")
        save_browser_screenshot(page, "catalog-create-dialog-1280x900-en-light")
        verify_dialog_wrap(page, create_dialog, "1280x900 create dialog", 1280, 900)
        page.keyboard.press("Escape")
        expect(create_dialog).not_to_be_visible()

        original_viewport = page.viewport_size
        try:
            page.set_viewport_size({"width": 390, "height": 844})
            list_body.get_by_role("button", name="Create command", exact=True).click()
            create_dialog = page.get_by_role("dialog", name="Create command")
            expect(create_dialog).to_be_visible()
            wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
            dialog = page.locator(".el-dialog.app-dialog:visible")
            mobile_create = dialog_metrics(dialog)
            box = mobile_create["box"]
            require(box["x"] >= -1 and box["right"] <= 391 and box["width"] <= 390,
                    f"mobile create dialog left the viewport: {mobile_create}")
            require(mobile_create["maxWidth"] != "none" and abs(box["width"] - 342) <= 2,
                    f"mobile dialog max-width was not applied: {mobile_create}")
            require(mobile_create["headerPadding"] == [24, 64, 16, 24] and
                    mobile_create["footerPadding"] == "0px" and mobile_create["appFooterPadding"] == [16, 24, 16, 24],
                    f"mobile dialog padding changed: {mobile_create}")
            require(abs(mobile_create["bodyMaxHeight"] - 506.4) <= 1 and mobile_create["bodyOverflowY"] == "auto",
                    f"mobile dialog body max-height/overflow changed: {mobile_create}")
            require(len(mobile_create["footerButtons"]) == 2 and
                    all(button["x"] >= 0 and button["right"] <= 390 and button["y"] >= 0 and button["bottom"] <= 844
                        for button in mobile_create["footerButtons"]),
                    f"mobile dialog footer actions are unreachable: {mobile_create}")
            require(mobile_create["documentOverflow"] <= 1 and mobile_create["overlayOverflow"] <= 1,
                    f"mobile create dialog overflowed: {mobile_create}")
            save_browser_screenshot(page, "catalog-create-dialog-390x844-en-light")
            verify_dialog_wrap(page, create_dialog, "390x844 create dialog", 390, 844)
            page.keyboard.press("Escape")
            expect(create_dialog).not_to_be_visible()

            list_body.get_by_role("button", name="Send to ID server", exact=True).click()
            send_dialog = page.get_by_role("dialog", name="Send Cmd")
            expect(send_dialog).to_be_visible()
            wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
            dialog = page.locator(".el-dialog.app-dialog:visible")
            mobile_send = dialog_metrics(dialog)
            box = mobile_send["box"]
            require(box["x"] >= -1 and box["right"] <= 391 and box["width"] <= 390,
                    f"mobile send dialog left the viewport: {mobile_send}")
            require(mobile_send["maxWidth"] != "none" and abs(box["width"] - 342) <= 2,
                    f"mobile send dialog max-width was not applied: {mobile_send}")
            require(abs(mobile_send["bodyMaxHeight"] - 506.4) <= 1 and mobile_send["bodyOverflowY"] == "auto",
                    f"mobile send dialog body max-height/overflow changed: {mobile_send}")
            require(mobile_send["bodyScrollHeight"] > mobile_send["bodyClientHeight"],
                    "mobile send dialog body did not scroll within max-height")
            require(mobile_send["documentOverflow"] <= 1 and mobile_send["overlayOverflow"] <= 1,
                    f"mobile send dialog overflowed: {mobile_send}")
            page.keyboard.press("Escape")
            expect(send_dialog).not_to_be_visible()

            for short_width, short_height in ((640, 400), (320, 256)):
                page.set_viewport_size({"width": short_width, "height": short_height})
                list_body.get_by_role("button", name="Create command", exact=True).click()
                create_dialog = page.get_by_role("dialog", name="Create command")
                expect(create_dialog).to_be_visible()
                wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
                if short_width == 640:
                    save_browser_screenshot(page, "catalog-create-dialog-640x400-en-light")
                verify_dialog_wrap(page, create_dialog, f"{short_width}x{short_height} create dialog", short_width, short_height)
                page.keyboard.press("Escape")
                expect(create_dialog).not_to_be_visible()
        finally:
            if original_viewport:
                page.set_viewport_size(original_viewport)
        require(not pageerrors, f"pageerror during catalog/send scenarios: {pageerrors}")
    print("PASS command catalog retry, CRUD, send, copy/clear, inline failure and responsive dialog geometry", flush=True)


COLOR_JS_HELPERS = r"""
  const oklabToSrgb = (L, a, b) => {
    const l_ = L + 0.3963377774 * a + 0.2158037573 * b
    const m_ = L - 0.1055613458 * a - 0.0638541728 * b
    const s_ = L - 0.0894841775 * a - 1.2914855480 * b
    const l = l_ ** 3, m = m_ ** 3, s = s_ ** 3
    const r = 4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s
    const g = -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s
    const bl = -0.0041960863 * l - 0.7034186147 * m + 1.7076147010 * s
    const enc = v => { v = Math.max(0, Math.min(1, v)); return v <= 0.0031308 ? 12.92 * v : 1.055 * Math.pow(v, 1 / 2.4) - 0.055 }
    return [enc(r) * 255, enc(g) * 255, enc(bl) * 255]
  }
  const parseColor = value => {
    const text = (value || '').trim()
    const rgb = text.match(/^rgba?\(([^)]+)\)$/)
    if (rgb) { const p = rgb[1].split(/[,\s/]+/).filter(Boolean).map(Number); return [p[0], p[1], p[2], p.length > 3 ? p[3] : 1] }
    const srgb = text.match(/^color\(srgb\s+([^)]+)\)$/)
    if (srgb) {
      const p = srgb[1].trim().split(/[\s/]+/).filter(Boolean).map(Number)
      return [p[0] * 255, p[1] * 255, p[2] * 255, p.length > 3 ? p[3] : 1]
    }
    const ok = text.match(/^oklab\(([^)]+)\)$/)
    if (ok) {
      const p = ok[1].trim().split(/[\s/]+/).filter(Boolean).map(Number)
      return oklabToSrgb(p[0], p[1], p[2]).concat(p.length > 3 ? p[3] : 1)
    }
    const lch = text.match(/^oklch\(([^)]+)\)$/)
    if (lch) {
      const p = lch[1].trim().split(/[\s/]+/).filter(Boolean).map(Number)
      const h = (p[2] || 0) * Math.PI / 180
      return oklabToSrgb(p[0], p[1] * Math.cos(h), p[1] * Math.sin(h)).concat(p.length > 3 ? p[3] : 1)
    }
    throw new Error('unsupported color: ' + text)
  }
  const overColor = (fg, bg) => [0, 1, 2].map(i => fg[i] * fg[3] + bg[i] * (1 - fg[3])).concat(1)
  const effectiveBackground = node => {
    const layers = []
    for (let n = node; n; n = n.parentElement) { const c = parseColor(getComputedStyle(n).backgroundColor); if (c[3] > 0) layers.push(c) }
    let out = [255, 255, 255, 1]
    for (let i = layers.length - 1; i >= 0; i--) out = overColor(layers[i], out)
    return out
  }
  const relativeLuminance = c => {
    const f = v => { v /= 255; return v <= 0.04045 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4) }
    return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2])
  }
  const contrastRatio = (foreground, background) => {
    const a = relativeLuminance(foreground), b = relativeLuminance(background)
    return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
  }
"""

CONTRAST_JS = "(el) => {\n" + COLOR_JS_HELPERS + r"""
  const cs = getComputedStyle(el)
  const fg = parseColor(cs.color)
  const bg = effectiveBackground(el)
  const text = fg[3] < 1 ? overColor(fg, bg) : fg
  return {
    ratio: contrastRatio(text, bg),
    fg: cs.color,
    bg: `rgb(${bg.slice(0, 3).map(v => Math.round(v)).join(', ')})`,
  }
}
"""


def contrast(locator):
    return locator.evaluate(CONTRAST_JS)


def require_contrast(measurement, label):
    require(measurement["ratio"] >= 4.5, f"{label} contrast {measurement['ratio']:.2f}:1 ({measurement['fg']} on {measurement['bg']})")
    return measurement["ratio"]


def require_icon_contrast(measurement, label):
    require(measurement["ratio"] >= 3.0,
            f"{label} contrast {measurement['ratio']:.2f}:1 ({measurement['fg']} on {measurement['bg']})")
    return measurement["ratio"]


def oklab_to_srgb(lightness, a, b):
    l_ = lightness + 0.3963377774 * a + 0.2158037573 * b
    m_ = lightness - 0.1055613458 * a - 0.0638541728 * b
    s_ = lightness - 0.0894841775 * a - 1.2914855480 * b
    l, m, s = l_ ** 3, m_ ** 3, s_ ** 3
    r = 4.0767416621 * l - 3.3077115913 * m + 0.2309699292 * s
    g = -1.2684380046 * l + 2.6097574011 * m - 0.3413193965 * s
    bl = -0.0041960863 * l - 0.7034186147 * m + 1.7076147010 * s

    def encode(value):
        value = max(0.0, min(1.0, value))
        return 12.92 * value if value <= 0.0031308 else 1.055 * (value ** (1 / 2.4)) - 0.055

    return tuple(int(round(encode(channel) * 255)) for channel in (r, g, bl))


def css_channels(value):
    text = (value or "").strip()
    match = re.match(r"^rgba?\(([^)]+)\)$", text)
    if match:
        parts = [part for part in re.split(r"[,\s/]+", match.group(1)) if part]
        return tuple(int(round(float(parts[index]))) for index in range(3))
    match = re.match(r"^color\(srgb\s+([^)]+)\)$", text)
    if match:
        parts = [part for part in re.split(r"[\s/]+", match.group(1).strip()) if part]
        return tuple(int(round(float(parts[index]) * 255)) for index in range(3))
    match = re.match(r"^oklab\(([^)]+)\)$", text)
    if match:
        parts = [part for part in re.split(r"[\s/]+", match.group(1).strip()) if part]
        return oklab_to_srgb(float(parts[0]), float(parts[1]), float(parts[2]))
    match = re.match(r"^oklch\(([^)]+)\)$", text)
    if match:
        parts = [part for part in re.split(r"[\s/]+", match.group(1).strip()) if part]
        import math
        hue = float(parts[2].replace("deg", "")) * math.pi / 180
        return oklab_to_srgb(float(parts[0]), float(parts[1]) * math.cos(hue), float(parts[1]) * math.sin(hue))
    raise AssertionError(f"unsupported color: {text}")


def channels_differ(first, second, minimum=16):
    return max(abs(first[index] - second[index]) for index in range(3)) >= minimum


def channels_in_text(text):
    return [css_channels(match.group(0)) for match in
            re.finditer(r"rgba?\([^)]*\)|color\(srgb\s+[^)]*\)|oklab\([^)]*\)|oklch\([^)]*\)", text or "")]


def relative_luminance(channels):
    def linear(value):
        normalized = value / 255
        return normalized / 12.92 if normalized <= 0.04045 else ((normalized + 0.055) / 1.055) ** 2.4
    return 0.2126 * linear(channels[0]) + 0.7152 * linear(channels[1]) + 0.0722 * linear(channels[2])


def contrast_ratio(first, second):
    a = relative_luminance(first)
    b = relative_luminance(second)
    return (max(a, b) + 0.05) / (min(a, b) + 0.05)


EFFECTIVE_BG_JS = "(el) => {\n" + COLOR_JS_HELPERS + r"""
  return effectiveBackground(el).slice(0, 3).map(v => Math.round(v))
}
"""

TOKEN_JS = r"""
() => {
  const probe = (prop, name) => {
    const el = document.createElement('span')
    el.style.position = 'absolute'
    el.style.visibility = 'hidden'
    el.style.left = '-9999px'
    el.style[prop] = `var(${name})`
    document.body.appendChild(el)
    const value = getComputedStyle(el)[prop]
    el.remove()
    return value
  }
  return {
    surface: probe('color', '--color-surface'),
    bg: probe('color', '--color-bg'),
    muted: probe('color', '--color-muted'),
    border: probe('color', '--color-border'),
    inputBg: probe('backgroundColor', '--color-input-bg'),
    inputBorder: probe('color', '--color-input-border'),
    tableHeaderBg: probe('backgroundColor', '--color-table-header-bg'),
  }
}
"""

TAB_TOKENS_JS = r"""
() => {
  const probe = (name) => {
    const el = document.createElement('span')
    el.style.position = 'absolute'
    el.style.visibility = 'hidden'
    el.style.left = '-9999px'
    el.style.color = `var(${name})`
    document.body.appendChild(el)
    const value = getComputedStyle(el).color
    el.remove()
    return value
  }
  return {
    primary: probe('--color-primary'),
    bg: probe('--color-bg'),
    tabInk: probe('--tab-active-ink'),
  }
}
"""

SEMANTIC_TOKENS_JS = r"""
() => {
  const probe = (prop, name) => {
    const el = document.createElement('span')
    el.style.position = 'absolute'
    el.style.visibility = 'hidden'
    el.style.left = '-9999px'
    el.style[prop] = `var(${name})`
    document.body.appendChild(el)
    const value = getComputedStyle(el)[prop]
    el.remove()
    return value
  }
  return {
    '--tab-active-ink': probe('color', '--tab-active-ink'),
    '--semantic-success-ink': probe('color', '--semantic-success-ink'),
    '--semantic-warning-ink': probe('color', '--semantic-warning-ink'),
    '--semantic-danger-ink': probe('color', '--semantic-danger-ink'),
    '--semantic-info-ink': probe('color', '--semantic-info-ink'),
    '--semantic-success-bg': probe('backgroundColor', '--semantic-success-bg'),
    '--semantic-warning-bg': probe('backgroundColor', '--semantic-warning-bg'),
    '--semantic-danger-bg': probe('backgroundColor', '--semantic-danger-bg'),
    '--semantic-info-bg': probe('backgroundColor', '--semantic-info-bg'),
  }
}
"""

FOCUS_RING_JS = "(el) => {\n" + COLOR_JS_HELPERS + r"""
  const cs = getComputedStyle(el)
  const ring = parseColor(cs.outlineColor)
  const base = effectiveBackground(el.parentElement || document.body)
  const visible = ring[3] < 1 ? overColor(ring, base) : ring
  return {
    focusVisible: el.matches(':focus-visible'),
    outlineStyle: cs.outlineStyle,
    outlineWidth: parseFloat(cs.outlineWidth),
    outlineOffset: parseFloat(cs.outlineOffset),
    ratio: contrastRatio(visible, base),
    outlineColor: cs.outlineColor,
  }
}
"""


def check_focus_ring(target, label, measured):
    info = target.evaluate(FOCUS_RING_JS)
    require(info["focusVisible"], f"{label}: button is not :focus-visible")
    require(info["outlineStyle"] == "solid" and info["outlineWidth"] >= 2 and info["outlineOffset"] >= 2,
            f"{label}: focus outline is not visible {info}")
    require(info["ratio"] >= 3.0,
            f"{label}: focus ring contrast {info['ratio']:.2f}:1 ({info['outlineColor']})")
    measured[label] = round(info["ratio"], 2)


def verify_tab_ink(page, tabs, label, measured):
    tokens = page.evaluate(TAB_TOKENS_JS)
    active = tabs.locator(".el-tabs__item.is-active")
    expect(active).to_be_visible()
    active_color = active.evaluate("el => getComputedStyle(el).color")
    require(css_channels(active_color) == css_channels(tokens["tabInk"]),
            f"{label}: active tab ink does not match --tab-active-ink ({active_color} vs {tokens['tabInk']})")
    foreground = css_channels(active_color)
    base_bg = css_channels(tokens["bg"])
    primary = css_channels(tokens["primary"])
    worst_bg = tuple(0.12 * primary[index] + 0.88 * base_bg[index] for index in range(3))
    base_ratio = contrast_ratio(foreground, base_bg)
    worst_ratio = contrast_ratio(foreground, worst_bg)
    require(base_ratio >= 4.5 and worst_ratio >= 4.5,
            f"{label}: active tab contrast base {base_ratio:.2f}:1 worst-case {worst_ratio:.2f}:1")
    measured[f"{label} tab ink base"] = round(base_ratio, 2)
    measured[f"{label} tab ink worst"] = round(worst_ratio, 2)

    inactive = tabs.locator(".el-tabs__item:not(.is-active):not(.is-disabled)").first
    expect(inactive).to_be_visible()
    inactive.hover()
    expect(inactive).to_have_css("color", tokens["tabInk"])
    page.mouse.move(2, 2)
    page.keyboard.press("Tab")
    inactive.evaluate("el => el.focus()")
    require(inactive.evaluate("el => el.matches(':focus-visible')"),
            f"{label}: inactive tab did not become focus-visible")
    expect(inactive).to_have_css("color", tokens["tabInk"])
    page.evaluate("document.activeElement?.blur()")
    page.mouse.move(2, 2)


def verify_theme_surfaces(page, label, measured):
    tokens = page.evaluate(TOKEN_JS)
    body_bg = page.evaluate("getComputedStyle(document.body).backgroundColor")
    card_bg = page.locator(".page-section.el-card").first.evaluate("el => getComputedStyle(el).backgroundColor")
    require(css_channels(body_bg) != css_channels(card_bg),
            f"{label}: body and card surfaces do not differ ({body_bg} vs {card_bg})")
    require(css_channels(body_bg) == css_channels(tokens["bg"]),
            f"{label}: body background does not match theme bg token ({body_bg} vs {tokens['bg']})")
    require(css_channels(card_bg) == css_channels(tokens["surface"]),
            f"{label}: card surface does not match theme surface token ({card_bg} vs {tokens['surface']})")

    table = page.locator(".usage-table-view .el-table")
    expect(table).to_be_visible()
    header = table.locator("th.el-table__cell").first
    row = table.locator(".el-table__body tbody tr").first
    expect(row).to_be_visible()
    cell = row.locator("td.el-table__cell").first
    header_bg = header.evaluate("el => getComputedStyle(el).backgroundColor")
    surface = css_channels(tokens["surface"])
    require(css_channels(header_bg) == css_channels(tokens["tableHeaderBg"]),
            f"{label}: table header background does not match token ({header_bg} vs {tokens['tableHeaderBg']})")
    require(channels_differ(css_channels(header_bg), surface, 4),
            f"{label}: table header is not distinct from surface")
    row_bg = cell.evaluate(EFFECTIVE_BG_JS)
    require(tuple(row_bg) == surface, f"{label}: table body background {row_bg} != surface {surface}")
    cell.scroll_into_view_if_needed()
    row.hover()
    page.wait_for_timeout(200)
    hover_bg = cell.evaluate(EFFECTIVE_BG_JS)
    page.mouse.move(2, 2)
    page.wait_for_timeout(50)
    require(channels_differ(tuple(row_bg), tuple(hover_bg), 4),
            f"{label}: table row hover did not change background ({row_bg} -> {hover_bg})")
    measured[f"{label} table body"] = require_contrast(contrast(cell.locator(".cell")), f"{label} table body")
    border = cell.evaluate("""el => {
        const cs = getComputedStyle(el)
        return { width: parseFloat(cs.borderBottomWidth), style: cs.borderBottomStyle, color: cs.borderBottomColor }
    }""")
    require(border["width"] >= 1 and border["style"] == "solid",
            f"{label}: table cell border missing {border}")
    require(css_channels(border["color"]) == css_channels(tokens["border"]),
            f"{label}: table border color does not match border token {border}")
    thead = table.locator("thead").evaluate("""el => {
        const cs = getComputedStyle(el)
        const th = el.querySelector('th.el-table__cell')
        return {
            textTransform: cs.textTransform,
            fontWeight: cs.fontWeight,
            color: cs.color,
            thTextTransform: th ? getComputedStyle(th).textTransform : null,
        }
    }""")
    require(thead["textTransform"] == "none" and thead["thTextTransform"] == "none",
            f"{label}: table header text-transform is not none {thead}")
    require(thead["fontWeight"] == "600", f"{label}: table header weight changed {thead}")
    require(css_channels(thead["color"]) == css_channels(tokens["muted"]),
            f"{label}: table header color does not resolve to muted token {thead}")

    relay_input = page.locator(".server-control-page").get_by_role("textbox", name="Relay servers")
    wrapper = relay_input.evaluate("""el => {
        const wrapper = el.closest('.el-input').querySelector('.el-input__wrapper')
        const cs = getComputedStyle(wrapper)
        return { backgroundColor: cs.backgroundColor, boxShadow: cs.boxShadow }
    }""")
    require(css_channels(wrapper["backgroundColor"]) == css_channels(tokens["inputBg"]),
            f"{label}: input wrapper background does not match input token {wrapper}")
    require(any(color == css_channels(tokens["inputBorder"]) for color in channels_in_text(wrapper["boxShadow"])),
            f"{label}: input wrapper border does not match input border token {wrapper}")
    return tokens


def measure_toast(page, kind, message, label, measured, accents=None):
    toasts = page.locator(f".el-message--{kind}").filter(has_text=message)
    expect(toasts).to_be_visible()
    page.wait_for_timeout(50)
    require(toasts.count() == 1, f"{label}: expected one {kind} toast, found {toasts.count()}")
    require(toasts.locator(".el-message__content").all_inner_texts() == [message],
            f"{label}: {kind} toast did not show the expected localized message")
    measured[f"{kind} toast"] = require_contrast(
        contrast(toasts.locator(".el-message__content")), f"{label} {kind} toast")
    icon = toasts.locator(f".el-message-icon--{kind}")
    expect(icon).to_be_visible()
    icon_measurement = contrast(icon)
    require(icon_measurement["ratio"] >= 3.0,
            f"{label} {kind} toast icon contrast {icon_measurement['ratio']:.2f}:1 "
            f"({icon_measurement['fg']} on {icon_measurement['bg']})")
    measured[f"{kind} toast icon"] = icon_measurement["ratio"]
    toast_style = toasts.first.evaluate("""el => {
        const cs = getComputedStyle(el)
        return {
            backgroundColor: cs.backgroundColor,
            borderColor: cs.borderTopColor,
            borderWidth: parseFloat(cs.borderTopWidth),
            borderStyle: cs.borderTopStyle,
        }
    }""")
    require(toast_style["borderWidth"] >= 1 and toast_style["borderStyle"] == "solid",
            f"{label}: {kind} toast border is not visible {toast_style}")
    background = css_channels(toast_style["backgroundColor"])
    border_color = css_channels(toast_style["borderColor"])
    require(channels_differ(background, border_color, 16),
            f"{label}: {kind} toast border is not distinct from its surface {toast_style}")
    measured[f"{kind} toast border"] = max(abs(background[index] - border_color[index]) for index in range(3))
    if accents is not None:
        accents[kind] = {
            "border": border_color,
            "icon": css_channels(icon_measurement["fg"]),
        }


def check_contrast_states(page, locator, label):
    locator.scroll_into_view_if_needed()
    ratios = [require_contrast(contrast(locator), label + " default")]
    locator.hover()
    page.wait_for_timeout(150)
    ratios.append(require_contrast(contrast(locator), label + " hover"))
    box = locator.bounding_box()
    page.mouse.move(box["x"] + box["width"] / 2, box["y"] + box["height"] / 2)
    page.mouse.down()
    page.wait_for_timeout(150)
    try:
        ratios.append(require_contrast(contrast(locator), label + " active"))
    finally:
        page.mouse.move(2, 2)
        page.mouse.up()
    page.wait_for_timeout(150)
    locator.focus()
    page.wait_for_timeout(20)
    ratios.append(require_contrast(contrast(locator), label + " focus"))
    return min(ratios)


def verify_server_ui_contrast(browser):
    summary = {}
    light_semantic_tokens = None
    for theme in ("light", "dark"):
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}, color_scheme=theme) as context:
            context.set_default_timeout(20000)
            settings = product_fixture()
            title_row = next(row for row in settings["settings"] if row["name"] == "admin.title")
            title_row.update(desired="Changed title", desired_source="override", saved=True, pending=True)
            settings_state = {"fail": False, "denied": False}
            h_state = {"mode": "ok", "pending": []}
            entries = {"blocklist": ["192.0.2.10", "192.0.2.11"], "blacklist": []}
            relay_servers = ["relay.example:21117"]

            def api(route):
                path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
                if path == "config/product_settings":
                    route.fulfill(json={"code": 0, "data": settings})
                    return
                if path.startswith("config/product_settings/"):
                    suffix = path[len("config/product_settings"):]
                    body = route.request.post_data_json if suffix != "/apply" else {}
                    if settings_state["denied"]:
                        route.fulfill(status=403, json={"code": 403, "message": "RecentLoginRequired", "data": None})
                        return
                    if settings_state["fail"]:
                        route.fulfill(status=500, json={"code": 500, "message": "Save failed", "data": None})
                        return
                    if suffix in ("/save", "/reset"):
                        row = next(item for item in settings["settings"] if item["name"] == body["name"])
                        if suffix == "/save":
                            row.update(desired=body["value"], desired_source="override", saved=True)
                        else:
                            row.update(desired=row["fallback"], desired_source=row["fallback_source"], saved=False)
                        row["pending"] = row["desired"] != row["value"] or row["desired_source"] != row["source"]
                    elif suffix == "/apply":
                        for row in settings["settings"]:
                            row.update(value=row["desired"], source=row["desired_source"], pending=False)
                        settings["generation"] = f"generation-{int(settings['generation'].split('-')[-1]) + 1}"
                    else:
                        raise AssertionError(f"unexpected settings mutation {suffix}")
                    route.fulfill(json={"code": 0, "data": None})
                    return
                if path == "peer/list":
                    route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
                    return
                if path == "rustdesk/cmdList":
                    route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
                    return
                if path == "rustdesk/sendCmd":
                    payload = command_request(route)
                    cmd = payload["cmd"]
                    if cmd == "h":
                        if h_state["mode"] == "hold":
                            h_state["pending"].append(route)
                            return
                        if h_state["mode"] == "relay-fail" and payload.get("target") == "21117":
                            route.fulfill(json={"code": 101, "message": "Probe failed"})
                            return
                    if cmd == "rs":
                        if payload.get("option") == "relay3.example:21117":
                            if theme == "dark":
                                route.fulfill(status=500, json={"code": 500, "message": "Save failed"})
                            else:
                                route.fulfill(json={"code": 101, "message": "Save failed"})
                        else:
                            relay_servers[:] = [server for server in payload.get("option", "").split(",") if server]
                            route.fulfill(json={"code": 0, "data": ""})
                        return
                    values = {
                        "h": command_help(payload["target"]),
                        "rsc": json.dumps({"servers": relay_servers, "locked": False}),
                        "aur": "ALWAYS_USE_RELAY: false",
                        "ml": "MUST_LOGIN: true",
                        "u": USAGE_ROW,
                    }
                    if cmd in entries:
                        values[cmd] = "\n".join(entries[cmd])
                    route.fulfill(json={"code": 0, "data": values[cmd]})
                    return
                mock_sidebar_api(route, swagger=1, web_client=1)

            context.route("**/api/admin/**", api)
            context.add_init_script(
                "localStorage.setItem('access_token', 'sidebar-test-token');"
                "localStorage.setItem('lang', 'en');"
                f"localStorage.setItem('theme-mode', '{theme}')")
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
            controls = page.locator(".server-control-page")
            blocked = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Blocked IPs"))
            expect(blocked.locator(".command-ip-list li")).to_have_count(2)
            page.wait_for_load_state("networkidle")
            semantic_tokens = page.evaluate(SEMANTIC_TOKENS_JS)
            if theme == "light":
                light_semantic_tokens = semantic_tokens
            alert = controls.locator(".command-runtime-alert")
            require("el-alert--warning" in (alert.get_attribute("class") or ""),
                    f"{theme}: runtime alert lost warning semantics")
            measured = {
                "alert": require_contrast(contrast(alert.locator(".el-alert__title")),
                                          f"{theme} runtime alert"),
                f"{theme} runtime alert icon": require_icon_contrast(
                    contrast(alert.locator(".el-alert__icon")), f"{theme} runtime alert icon"),
            }
            verify_tab_ink(page, controls.locator(".server-command-tabs"), f"{theme} commands", measured)
            accents = {}
            tokens = verify_theme_surfaces(page, theme, measured)

            solid = blocked.locator("button.el-button--danger:not(.is-plain):not(.is-text)")
            plain = blocked.get_by_role("button", name="Clear list")
            row_danger = blocked.get_by_role("button", name="Delete: 192.0.2.10", exact=True)
            blocked_add = blocked.get_by_role("button", name="Add", exact=True)
            measured[f"{theme} primary button"] = check_contrast_states(page, blocked_add, f"{theme} primary button")
            measured[f"{theme} default button"] = check_contrast_states(
                page, blocked.get_by_role("button", name="Refresh", exact=True), f"{theme} default button")
            for label, locator in (("solid delete", solid), ("clear list", plain), ("row delete", row_danger)):
                measured[label] = check_contrast_states(page, locator, f"{theme} {label}")

            relay_panel = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Relay servers"))
            relay_input = relay_panel.get_by_role("textbox", name="Relay servers")
            relay_refresh = relay_panel.get_by_role("button", name="Refresh", exact=True)
            relay_save = relay_panel.get_by_role("button", name="Save", exact=True)
            relay_input.focus()
            page.keyboard.press("Tab")
            expect(relay_refresh).to_be_focused()
            check_focus_ring(relay_refresh, f"{theme} default focus ring", measured)
            page.keyboard.press("Tab")
            expect(relay_save).to_be_focused()
            check_focus_ring(relay_save, f"{theme} primary focus ring", measured)
            last_row_delete = blocked.get_by_role("button", name="Delete: 192.0.2.11", exact=True)
            blocked_add.focus()
            page.keyboard.press("Shift+Tab")
            expect(last_row_delete).to_be_focused()
            check_focus_ring(last_row_delete, f"{theme} row delete focus ring", measured)
            blocked_add.focus()
            page.keyboard.press("Tab")
            expect(solid).to_be_focused()
            check_focus_ring(solid, f"{theme} solid delete focus ring", measured)
            page.keyboard.press("Tab")
            expect(plain).to_be_focused()
            check_focus_ring(plain, f"{theme} clear list focus ring", measured)

            plain.click()
            clear_box = page.locator(".el-message-box:visible")
            expect(clear_box).to_be_visible()
            page.keyboard.press("Tab")
            message_box_close = clear_box.locator(".el-message-box__headerbtn")
            message_box_close.focus()
            expect(message_box_close).to_be_focused()
            message_box_ring = message_box_close.evaluate(FOCUS_RING_JS)
            require(message_box_ring["focusVisible"] and message_box_ring["outlineStyle"] == "solid" and
                    abs(message_box_ring["outlineWidth"] - 2) <= 0.1 and abs(message_box_ring["outlineOffset"] - 2) <= 0.1,
                    f"{theme}: message box close focus ring missing {message_box_ring}")
            require(message_box_ring["ratio"] >= 3.0,
                    f"{theme}: message box close focus ring contrast {message_box_ring['ratio']:.2f}:1")
            measured[f"{theme} messagebox close focus ring"] = round(message_box_ring["ratio"], 2)
            clear_box.get_by_role("button", name="Cancel", exact=True).click()
            expect(clear_box).not_to_be_visible()

            blocked_add.click()
            warning_dialog = page.get_by_role("dialog", name="Add: Blocked IPs")
            expect(warning_dialog).to_be_visible()
            dialog_bg = page.locator(".el-dialog.app-dialog:visible").evaluate(
                "el => getComputedStyle(el).backgroundColor")
            require(css_channels(dialog_bg) == css_channels(tokens["surface"]),
                    f"{theme}: dialog background {dialog_bg} does not match surface {tokens['surface']}")
            warning_dialog.get_by_role("button", name="Confirm").click()
            measure_toast(page, "warning", "Enter IP addresses; use Clear list to remove all entries.",
                          theme, measured, accents)
            warning_dialog.get_by_role("button", name="Cancel").click()
            expect(warning_dialog).not_to_be_visible()
            relay_input.fill("relay2.example:21117")
            relay_save.click()
            measure_toast(page, "success", "Operation Success", theme, measured, accents)
            expect(relay_save).to_be_enabled()
            relay_input.fill("relay3.example:21117")
            relay_save.click()
            measure_toast(page, "error", "Operation failed", theme, measured, accents)
            expect(relay_save).to_be_enabled()

            controls.get_by_role("tab", name="Advanced", exact=True).click()
            list_body = controls.locator(".list-body")
            expect(list_body).to_be_visible()
            list_body.get_by_role("button", name="Send to ID server", exact=True).click()
            send_dialog = page.get_by_role("dialog", name="Send Cmd")
            expect(send_dialog).to_be_visible()
            target_alert = send_dialog.locator(".command-target-alert")
            expect(target_alert).to_be_visible()
            measured[f"{theme} send target alert"] = require_contrast(
                contrast(target_alert.locator(".el-alert__title")), f"{theme} send target alert")
            measured[f"{theme} send target alert icon"] = require_icon_contrast(
                contrast(target_alert.locator(".el-alert__icon")), f"{theme} send target alert icon")
            page.keyboard.press("Escape")
            expect(send_dialog).not_to_be_visible()

            list_body.get_by_role("button", name="Create command", exact=True).click()
            create_dialog = page.get_by_role("dialog", name="Create command")
            expect(create_dialog).to_be_visible()
            wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
            create_dialog.locator("input").first.focus()
            dialog_close = create_dialog.locator(".el-dialog__headerbtn")
            page.keyboard.press("Shift+Tab")
            expect(dialog_close).to_be_focused()
            ring = dialog_close.evaluate(FOCUS_RING_JS)
            require(ring["focusVisible"] and ring["outlineStyle"] == "solid" and
                    abs(ring["outlineWidth"] - 2) <= 0.1 and abs(ring["outlineOffset"] - 2) <= 0.1,
                    f"{theme}: dialog close focus ring missing {ring}")
            require(ring["ratio"] >= 3.0,
                    f"{theme}: dialog close focus ring contrast {ring['ratio']:.2f}:1 ({ring['outlineColor']})")
            measured[f"{theme} dialog close focus ring"] = round(ring["ratio"], 2)
            page.keyboard.press("Escape")
            expect(create_dialog).not_to_be_visible()

            h_state["mode"] = "hold"
            # A check keeps the last known status (spinner on the button, aria-busy
            # on the bar), so the loading tags are only observable on a fresh load.
            page.reload(wait_until="domcontentloaded")
            tag_bar = controls.locator("div.mb-15[role='status']")
            info_tags = tag_bar.locator(".el-tag--info")
            expect(info_tags).to_have_count(2)
            wait_pending_count(page, h_state["pending"], 2, "capability probes were not held")
            measured[f"{theme} capability info tag"] = require_contrast(
                contrast(info_tags.first), f"{theme} capability info tag")
            held_routes = list(h_state["pending"])
            h_state["pending"].clear()
            for held in held_routes:
                payload = held.request.post_data_json
                if payload["target"] == "21115":
                    held.fulfill(json={"code": 0, "data": ID_HELP})
                else:
                    held.fulfill(json={"code": 101, "message": "Probe failed"})
            h_state["mode"] = "ok"
            expect(tag_bar.locator(".el-tag--success")).to_have_count(1)
            expect(tag_bar.locator(".el-tag--warning")).to_have_count(1)
            expect(tag_bar).to_contain_text("ID server: Available")
            expect(tag_bar).to_contain_text("Relay Server: Availability check failed")
            measured[f"{theme} capability success tag"] = require_contrast(
                contrast(tag_bar.locator(".el-tag--success")), f"{theme} capability success tag")
            measured[f"{theme} capability warning tag"] = require_contrast(
                contrast(tag_bar.locator(".el-tag--warning")), f"{theme} capability warning tag")

            page.goto(BASE + "/admin/#/admin/devices", wait_until="domcontentloaded")
            devices = page.locator(".devices-page")
            export_button = devices.get_by_role("button", name="Export", exact=True)
            expect(export_button).to_be_enabled()
            export_button.click()
            measure_toast(page, "info", "No records", theme, measured, accents)
            require(set(accents) == {"warning", "success", "error", "info"},
                    f"{theme}: missing toast accent samples {sorted(accents)}")
            require(len({value["border"] for value in accents.values()}) == 4,
                    f"{theme}: toast border accents are not distinct per type {accents}")
            require(len({value["icon"] for value in accents.values()}) == 4,
                    f"{theme}: toast icon accents are not distinct per type {accents}")

            page.goto(BASE + "/admin/#/register", wait_until="domcontentloaded")
            register_submit = page.get_by_role("button", name="Submit", exact=True)
            expect(register_submit).to_be_visible()
            expect(register_submit).to_be_enabled()
            measured[f"{theme} success button"] = check_contrast_states(
                page, register_submit, f"{theme} success button")
            register_passwords = page.locator(".login-form input[type='password']")
            expect(register_passwords).to_have_count(2)
            register_passwords.last.focus()
            page.keyboard.press("Tab")
            expect(register_submit).to_be_focused()
            check_focus_ring(register_submit, f"{theme} success focus ring", measured)

            page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
            editor = page.locator(".product-settings")
            title_input = editor.get_by_role("textbox", name="Server title", exact=True)
            expect(title_input).to_be_visible()
            page.wait_for_load_state("networkidle")
            tag = editor.locator(".el-tag--warning").first
            expect(tag).to_be_visible()
            measured["pending tag"] = require_contrast(contrast(tag), f"{theme} pending tag")
            verify_tab_ink(page, editor.locator(".product-settings-tabs"), f"{theme} config", measured)
            title_setting_row = editor.locator(".setting-row").filter(
                has=page.get_by_role("textbox", name="Server title", exact=True))

            title_input.fill("Saved title")
            with page.expect_response(lambda response: response.request.method == "POST" and
                                      response.url.split("?")[0].endswith("/config/product_settings/save")):
                title_setting_row.get_by_role("button", name="Save", exact=True).click()
            info_alert = editor.locator(".el-alert--info")
            expect(info_alert).to_be_visible()
            measured[f"{theme} product info alert"] = require_contrast(
                contrast(info_alert.locator(".el-alert__title")), f"{theme} product info alert")
            measured[f"{theme} product info alert icon"] = require_icon_contrast(
                contrast(info_alert.locator(".el-alert__icon")), f"{theme} product info alert icon")

            apply_button = editor.get_by_role("button", name="Apply and restart API")
            expect(apply_button).to_be_enabled()
            apply_button.click()
            page.locator(".el-message-box__btns .el-button--primary").click()
            success_alert = editor.locator(".el-alert--success")
            expect(success_alert).to_be_visible(timeout=15000)
            measured[f"{theme} product success alert"] = require_contrast(
                contrast(success_alert.locator(".el-alert__title")), f"{theme} product success alert")
            measured[f"{theme} product success alert icon"] = require_icon_contrast(
                contrast(success_alert.locator(".el-alert__icon")), f"{theme} product success alert icon")

            settings_state["fail"] = True
            title_input.fill("Error title")
            with page.expect_response(lambda response: response.request.method == "POST" and
                                      response.url.split("?")[0].endswith("/config/product_settings/save")):
                title_setting_row.get_by_role("button", name="Save", exact=True).click()
            settings_state["fail"] = False
            error_alert = editor.locator(".el-alert--error")
            expect(error_alert).to_be_visible()
            measured[f"{theme} product error alert"] = require_contrast(
                contrast(error_alert.locator(".el-alert__title")), f"{theme} product error alert")
            measured[f"{theme} product error alert icon"] = require_icon_contrast(
                contrast(error_alert.locator(".el-alert__icon")), f"{theme} product error alert icon")

            settings_state["denied"] = True
            title_input.fill("Denied title")
            with page.expect_response(lambda response: response.request.method == "POST" and
                                      response.url.split("?")[0].endswith("/config/product_settings/save")):
                title_setting_row.get_by_role("button", name="Save", exact=True).click()
            reauth_alert = editor.locator(".el-alert--warning")
            expect(reauth_alert).to_be_visible()
            measured[f"{theme} product reauth title"] = require_contrast(
                contrast(reauth_alert.locator(".el-alert__title")), f"{theme} product reauth title")
            measured[f"{theme} product reauth icon"] = require_icon_contrast(
                contrast(reauth_alert.locator(".el-alert__icon")), f"{theme} product reauth icon")
            reauth_description = reauth_alert.locator(".el-alert__description")
            expect(reauth_description).to_be_visible()
            measured[f"{theme} product reauth description"] = require_contrast(
                contrast(reauth_description), f"{theme} product reauth description")
            reauth_button = reauth_description.get_by_role("button")
            expect(reauth_button).to_be_visible()
            measured[f"{theme} product reauth button"] = require_contrast(
                contrast(reauth_button), f"{theme} product reauth button")

            require(not pageerrors, f"pageerror during {theme} contrast checks: {pageerrors}")
            summary[theme] = {key: round(value, 2) for key, value in measured.items()}

    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900},
                             color_scheme="light") as context:
        context.set_default_timeout(20000)
        context.route("**/api/admin/**", lambda route: mock_sidebar_api(route))
        context.add_init_script("localStorage.setItem('theme-mode', 'auto')")
        page = context.new_page()
        page.goto(BASE + "/admin/", wait_until="domcontentloaded")
        expect(page.locator(".login-card .login-form")).to_be_visible()
        resolved = page.evaluate(
            "({theme: document.documentElement.dataset.theme, dark: document.documentElement.classList.contains('dark')})")
        require(resolved == {"theme": "auto", "dark": False},
                f"auto light theme did not resolve without the dark class: {resolved}")
        auto_tokens = page.evaluate(SEMANTIC_TOKENS_JS)
        for name, value in light_semantic_tokens.items():
            require(css_channels(value) == css_channels(auto_tokens[name]),
                    f"auto-light semantic token {name} differs: {auto_tokens[name]} != {value}")
    summary["auto-light"] = "matches light tokens"
    print(f"PASS server UI computed contrast and theme surfaces {summary}", flush=True)


DESIGN_TOKENS_JS = r"""
() => {
  const probe = (prop, name) => {
    const el = document.createElement('span')
    el.style.position = 'absolute'
    el.style.visibility = 'hidden'
    el.style.left = '-9999px'
    el.style[prop] = `var(${name})`
    document.body.appendChild(el)
    const value = getComputedStyle(el)[prop]
    el.remove()
    return value
  }
  const root = getComputedStyle(document.documentElement)
  return {
    ui: probe('fontFamily', '--font-ui'),
    mono: probe('fontFamily', '--font-mono'),
    surface: probe('color', '--color-surface'),
    bg: probe('color', '--color-bg'),
    muted: probe('color', '--color-muted'),
    codeBg: probe('backgroundColor', '--color-code-bg'),
    tooltipBg: probe('backgroundColor', '--color-tooltip-bg'),
    tooltipText: probe('color', '--color-tooltip-text'),
    h1Size: root.getPropertyValue('--font-size-h1').trim(),
    sectionSize: root.getPropertyValue('--font-size-section').trim(),
    bodySize: root.getPropertyValue('--font-size-body').trim(),
    secondarySize: root.getPropertyValue('--font-size-secondary').trim(),
    lineHeightH1: root.getPropertyValue('--line-height-h1').trim(),
    lineHeightSection: root.getPropertyValue('--line-height-section').trim(),
    lineHeightSecondary: root.getPropertyValue('--line-height-secondary').trim(),
  }
}
"""


def element_style(locator):
    return locator.evaluate("""el => {
        const cs = getComputedStyle(el)
        return {
            fontFamily: cs.fontFamily,
            fontSize: cs.fontSize,
            textTransform: cs.textTransform,
            color: cs.color,
            backgroundColor: cs.backgroundColor,
        }
    }""")


def verify_design_system(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1600, "height": 900}) as guest:
        guest.set_default_timeout(20000)
        page = guest.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/", wait_until="domcontentloaded")
        expect(page.locator(".login-card .login-form")).to_be_visible()
        login_kicker = page.locator(".visual-kicker")
        expect(login_kicker).to_be_visible()
        guest_tokens = page.evaluate(DESIGN_TOKENS_JS)
        login_button = page.locator(".login-form .login-button").first
        expect(login_button).to_be_visible()
        require(login_button.bounding_box()["height"] >= 40, "authentication action is smaller than 40px")
        login_style = element_style(login_kicker)
        require(login_style["fontFamily"] == guest_tokens["ui"],
                f"login kicker is not UI font: {login_style['fontFamily']}")
        require(login_style["textTransform"] == "none",
                f"login kicker kept decorative uppercase: {login_style['textTransform']}")
        page.goto(BASE + "/admin/#/register", wait_until="domcontentloaded")
        expect(page.get_by_role("button", name="Submit", exact=True)).to_be_visible()
        page.wait_for_timeout(100)
        register_kicker = page.locator(".visual-kicker")
        expect(register_kicker).to_be_visible()
        register_style = element_style(register_kicker)
        require(register_style["fontFamily"] == guest_tokens["ui"],
                f"register kicker is not UI font: {register_style['fontFamily']}")
        require(register_style["textTransform"] == "none",
                f"register kicker kept decorative uppercase: {register_style['textTransform']}")
        require(not pageerrors, f"pageerror during guest design checks: {pageerrors}")

    health = {
        "active_connections": 1,
        "total_bandwidth": 100,
        "single_bandwidth": 100,
        "limit_speed": 100,
        "current_total_kbps": 10,
        "current_peak_kbps": 10,
        "id_server": {"online": True, "port": 21116},
        "relay_server": {"online": True, "port": 21117},
        "database": {"online": True},
        "usage": [{"ip": "192.0.2.10", "time": 30, "total": 12, "speed": 100}],
    }

    def send_api(route):
        payload = command_request(route)
        cmd = payload["cmd"]
        values = command_responses(payload["target"])
        route.fulfill(json={"code": 0, "data": values[cmd]})

    with authenticated_context(browser, viewport=(1280, 900)) as context:
        context.route("**/api/admin/dashboard/health", lambda route: route.fulfill(json={"code": 0, "data": health}))
        context.route("**/api/admin/rustdesk/sendCmd", send_api)
        context.route(re.compile(r"/api/admin/rustdesk/cmdList(?:\?.*)?$"),
                      lambda route: route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}}))
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/dashboard", wait_until="domcontentloaded")
        expect(page.locator(".brand-subtitle")).to_be_visible()
        page.wait_for_load_state("networkidle")
        expect(page.locator(".top-ip")).to_be_visible()
        tokens = page.evaluate(DESIGN_TOKENS_JS)
        geometry_tokens = {
            "--control-size-small": "24px", "--control-size-default": "32px",
            "--control-size-large": "40px", "--control-icon-size": "16px",
            "--control-radius": "10px", "--table-row-height": "44px",
            "--el-component-size-small": "24px", "--el-component-size": "32px",
            "--el-component-size-large": "40px",
        }
        actual_geometry = page.evaluate("""keys => Object.fromEntries(keys.map(key =>
            [key, getComputedStyle(document.documentElement).getPropertyValue(key).trim()]))""",
            list(geometry_tokens))
        require(actual_geometry == geometry_tokens, f"component geometry tokens changed: {actual_geometry}")
        body_font = page.evaluate("getComputedStyle(document.body).fontSize")
        require(body_font == "14px" and tokens["bodySize"] == "14px",
                f"body typography is not 14px: {body_font} / {tokens['bodySize']}")
        require(tokens["h1Size"] == "24px" and tokens["sectionSize"] == "16px" and tokens["secondarySize"] == "13px",
                f"typography scale tokens changed: {tokens}")

        for selector in (
            ".brand-subtitle", ".header-status", ".quick-actions-label", ".section-label",
            ".status-title", ".bw-label span:first-child", ".bw-label span:last-child", ".top-table th",
        ):
            locator = page.locator(selector).first
            expect(locator).to_be_visible()
            style = element_style(locator)
            require(style["fontFamily"] == tokens["ui"], f"{selector} is not UI font: {style['fontFamily']}")
        for selector in (".header-status", ".quick-actions-label", ".section-label", ".top-table th"):
            require(element_style(page.locator(selector).first)["textTransform"] == "none",
                    f"{selector} kept decorative uppercase")
        top_ip_style = element_style(page.locator(".top-ip").first)
        require(top_ip_style["fontFamily"] == tokens["mono"], f"top-ip is not mono: {top_ip_style['fontFamily']}")

        page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
        editor = page.locator(".product-settings")
        expect(editor.get_by_role("textbox", name="Server title", exact=True)).to_be_visible()
        page.wait_for_load_state("networkidle")
        header = page.locator(".page-header")
        header_info = header.evaluate("""el => {
            const h1 = el.querySelector('h1')
            const p = el.querySelector('p')
            const hcs = getComputedStyle(h1)
            const pcs = getComputedStyle(p)
            return {
                h1Size: hcs.fontSize,
                h1LineHeight: parseFloat(hcs.lineHeight),
                pSize: pcs.fontSize,
                pLineHeight: parseFloat(pcs.lineHeight),
                pWhiteSpace: pcs.whiteSpace,
                pOverflow: pcs.overflow,
                pTextOverflow: pcs.textOverflow,
                pMaxWidth: pcs.maxWidth,
                pColor: pcs.color,
                title: p.getAttribute('title'),
                text: p.textContent.trim(),
                pHeight: p.getBoundingClientRect().height,
            }
        }""")
        require(header_info["h1Size"] == "24px", f"PageHeader h1 size changed: {header_info}")
        require(abs(header_info["h1LineHeight"] - 24 * 1.25) <= 0.5,
                f"PageHeader h1 line-height changed: {header_info}")
        require(header_info["pSize"] == "13px" and header_info["pWhiteSpace"] == "nowrap" and
                header_info["pOverflow"] == "hidden" and header_info["pTextOverflow"] == "ellipsis" and
                header_info["pMaxWidth"] == "100%",
                f"PageHeader subtitle truncation contract changed: {header_info}")
        require(css_channels(header_info["pColor"]) == css_channels(tokens["muted"]),
                f"PageHeader subtitle color is not muted: {header_info}")
        require(header_info["title"] and header_info["title"] == header_info["text"],
                f"PageHeader subtitle lost its full-text title attribute: {header_info}")

        # Tooltip theme tokens: the dark popper and its arrow must resolve to
        # the tooltip background/text tokens with readable contrast in both themes.
        hint = editor.locator(".setting-row").filter(
            has=page.locator('[id="product-app.web-client"]')).locator(".info-hint__trigger")
        expect(hint).to_be_visible()
        tooltip = page.locator(".info-hint-popper:visible")
        tooltip_tokens = {}

        def verify_tooltip(theme):
            hint.hover()
            expect(tooltip).to_be_visible()
            tooltip_tokens[theme] = page.evaluate(DESIGN_TOKENS_JS)
            measured = tooltip.evaluate("""el => {
                const style = getComputedStyle(el)
                const arrow = el.querySelector('.el-popper__arrow')
                const arrowStyle = arrow ? getComputedStyle(arrow, '::before') : null
                const alpha = color => {
                    const parts = color.match(/rgba?\\(([^)]+)\\)/)
                    if (!parts) return 1
                    const values = parts[1].split(/[,\\s/]+/).filter(Boolean)
                    return values.length > 3 ? parseFloat(values[3]) : 1
                }
                const borders = arrowStyle
                    ? ['borderTopColor', 'borderRightColor', 'borderBottomColor', 'borderLeftColor']
                        .map(key => arrowStyle[key]).filter(color => alpha(color) > 0)
                    : null
                return {
                    color: style.color,
                    background: style.backgroundColor,
                    arrowBackground: arrowStyle?.backgroundColor ?? null,
                    arrowBorder: borders,
                }
            }""")
            require(css_channels(measured["color"]) == css_channels(tooltip_tokens[theme]["tooltipText"]),
                    f"{theme}: tooltip text does not resolve to --color-tooltip-text: {measured}")
            require(css_channels(measured["background"]) == css_channels(tooltip_tokens[theme]["tooltipBg"]),
                    f"{theme}: tooltip background does not resolve to --color-tooltip-bg: {measured}")
            require(measured["arrowBackground"] is not None and
                    css_channels(measured["arrowBackground"]) == css_channels(measured["background"]),
                    f"{theme}: tooltip arrow background does not match the popper: {measured}")
            require(measured["arrowBorder"], f"{theme}: tooltip arrow has no visible border: {measured}")
            for side in measured["arrowBorder"]:
                require(css_channels(side) == css_channels(measured["background"]),
                        f"{theme}: tooltip arrow border does not match the popper: {measured}")
            require_contrast(contrast(tooltip), f"{theme} tooltip")
            page.keyboard.press("Escape")
            expect(tooltip).to_have_count(0)
            page.mouse.move(0, 0)

        verify_tooltip("light")
        page.emulate_media(color_scheme="dark")
        expect(page.locator("html")).to_have_class(re.compile(r"\bdark\b"))
        verify_tooltip("dark")
        page.emulate_media(color_scheme="light")
        expect(page.locator("html")).not_to_have_class(re.compile(r"\bdark\b"))
        require(css_channels(tooltip_tokens["light"]["tooltipBg"]) !=
                css_channels(tooltip_tokens["dark"]["tooltipBg"]),
                f"tooltip background token does not follow the theme: {tooltip_tokens}")

        editor.get_by_role("tab", name=re.compile("^Client connection")).click()
        section_title = page.locator(".page-section__title").filter(has_text="Connection status")
        expect(section_title).to_be_visible()
        section_style = element_style(section_title)
        require(section_style["fontSize"] == "16px", f"PageSection title size changed: {section_style}")
        section_subtitle = page.locator(".page-section__subtitle").filter(has_text="Current deployment")
        expect(section_subtitle).to_be_visible()
        require(element_style(section_subtitle)["fontSize"] == "13px",
                f"PageSection subtitle size changed: {element_style(section_subtitle)}")
        public_key = page.locator(".public-key code")
        expect(public_key).to_be_visible()
        require(element_style(public_key)["fontFamily"] == tokens["mono"],
                f"public key code is not mono: {element_style(public_key)['fontFamily']}")
        card_bg = page.locator(".page-section.el-card").first.evaluate("el => getComputedStyle(el).backgroundColor")
        body_bg = page.evaluate("getComputedStyle(document.body).backgroundColor")
        require(css_channels(tokens["bg"]) != css_channels(tokens["surface"]) and
                css_channels(body_bg) != css_channels(card_bg),
                f"body and card surfaces do not differ: {body_bg} vs {card_bg}")
        require(css_channels(card_bg) == css_channels(tokens["surface"]),
                f"card background does not resolve to theme surface: {card_bg}")

        page.set_viewport_size({"width": 390, "height": 844})
        page.wait_for_timeout(200)
        mobile_header = header.evaluate("""el => {
            const p = el.querySelector('p')
            const cs = getComputedStyle(p)
            return {
                whiteSpace: cs.whiteSpace,
                overflow: cs.overflow,
                textOverflow: cs.textOverflow,
                lineHeight: parseFloat(cs.lineHeight),
                height: p.getBoundingClientRect().height,
            }
        }""")
        require(mobile_header["whiteSpace"] == "normal" and mobile_header["overflow"] == "visible" and
                mobile_header["textOverflow"] == "clip",
                f"PageHeader subtitle does not wrap at narrow widths: {mobile_header}")
        require(mobile_header["height"] > mobile_header["lineHeight"] + 1,
                f"PageHeader subtitle did not wrap to multiple lines: {mobile_header}")
        require(page.evaluate("document.documentElement.scrollWidth - document.documentElement.clientWidth") <= 1,
                "config page overflowed horizontally at 390px")
        page.set_viewport_size({"width": 1280, "height": 900})
        page.wait_for_timeout(150)

        page.goto(BASE + "/admin/#/admin/devices", wait_until="domcontentloaded")
        copyable = page.locator(".devices-page .el-table__body tbody .copyable-text").first
        expect(copyable).to_be_visible()
        require(element_style(copyable)["fontFamily"] == tokens["mono"],
                f"device ID is not mono: {element_style(copyable)['fontFamily']}")

        page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        usage = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Usage"))
        expect(usage.locator(".usage-table-view .data-table")).to_contain_text("192.0.2.10")
        page.wait_for_load_state("networkidle")
        refresh = usage.get_by_role("button", name="Refresh", exact=True)
        expect(refresh).to_be_enabled()
        require(refresh.bounding_box()["height"] >= 32, "default action is smaller than 32px")
        require(refresh.evaluate("el => getComputedStyle(el).borderTopLeftRadius") == "10px",
                "default action does not use the control radius")
        row = usage.locator(".usage-table-view .el-table__body tbody tr").first
        require(row.bounding_box()["height"] >= 44, "default table row is smaller than 44px")
        table_style = page.locator(".usage-table-view .el-table").evaluate("""table => {
            const head = table.querySelector('thead')
            const th = table.querySelector('th.el-table__cell')
            const cell = table.querySelector('th.el-table__cell > .cell')
            const cs = el => getComputedStyle(el)
            return {
                overflowWrap: cs(cell).overflowWrap,
                wordBreak: cs(cell).wordBreak,
                maxHeight: cs(cell).maxHeight,
                lineHeight: parseFloat(cs(cell).lineHeight),
                whiteSpace: cs(cell).whiteSpace,
                display: cs(cell).display,
                overflow: cs(cell).overflow,
                headTextTransform: cs(head).textTransform,
                thTextTransform: cs(th).textTransform,
                headFontWeight: cs(head).fontWeight,
                headColor: cs(head).color,
            }
        }""")
        require(table_style["overflowWrap"] == "normal" and table_style["wordBreak"] == "normal" and
                table_style["maxHeight"] == "32px" and abs(table_style["lineHeight"] - 16) <= 0.5 and
                table_style["whiteSpace"] == "normal" and table_style["display"] == "block" and
                table_style["overflow"] == "hidden",
                f"table header no-break contract changed: {table_style}")
        require(table_style["headTextTransform"] == "none" and table_style["thTextTransform"] == "none",
                f"table header text-transform changed: {table_style}")
        require(table_style["headFontWeight"] == "600", f"table header weight changed: {table_style}")
        require(css_channels(table_style["headColor"]) == css_channels(tokens["muted"]),
                f"table header color is not muted: {table_style}")

        controls.get_by_role("tab", name="Advanced", exact=True).click()
        eyebrow = page.locator(".danger-zone__eyebrow")
        expect(eyebrow).to_be_visible()
        eyebrow_style = element_style(eyebrow)
        require(eyebrow_style["fontFamily"] == tokens["ui"], f"danger eyebrow is not UI font: {eyebrow_style}")
        require(eyebrow_style["textTransform"] == "none", f"danger eyebrow kept uppercase: {eyebrow_style}")
        controls.get_by_role("button", name="Send to ID server", exact=True).click()
        send_dialog = page.get_by_role("dialog", name="Send Cmd")
        expect(send_dialog).to_be_visible()
        toolbar = send_dialog.locator(".command-result-toolbar")
        require(element_style(toolbar)["fontFamily"] == tokens["ui"],
                f"command result toolbar is not UI font: {element_style(toolbar)}")
        textarea = send_dialog.locator(".command-result textarea")
        textarea_style = element_style(textarea)
        require(textarea_style["fontFamily"] == tokens["mono"],
                f"command result textarea is not mono: {textarea_style}")
        require(css_channels(textarea_style["backgroundColor"]) == css_channels(tokens["codeBg"]),
                f"command result textarea lost code background: {textarea_style}")
        require_contrast(contrast(textarea), "command result textarea")
        dialog_bg = page.locator(".el-dialog.app-dialog:visible").evaluate(
            "el => getComputedStyle(el).backgroundColor")
        require(css_channels(dialog_bg) == css_channels(tokens["surface"]),
                f"dialog background does not resolve to theme surface: {dialog_bg}")
        page.keyboard.press("Escape")
        expect(send_dialog).not_to_be_visible()
        require(not pageerrors, f"pageerror during design-system checks: {pageerrors}")
    print("PASS design system typography, fonts, uppercase, table and surface contracts", flush=True)


def verify_oauth_secret_recovery(browser):
    # Exercise the built UI against the same status/envelope contract as the
    # Go controller recovery test. Only the API transport is mocked.
    locales = [
        ("en", "Edit", "Edit sign-in provider", "Save", "The stored client secret cannot be read. Verify the original installation encryption key, then enter a new client secret if the stored secret is damaged."),
        ("ru", "Редактировать", "Редактировать провайдера", "Сохранить", "Не удалось прочитать сохранённый секрет клиента. Проверьте исходный ключ шифрования установки; если секрет повреждён, введите новый секрет клиента."),
        ("zh-CN", "编辑", "编辑登录提供商", "保存", "无法读取已保存的客户端密钥。请检查安装时使用的原始加密密钥；如果已保存的密钥损坏，请输入新的客户端密钥。"),
    ]
    for lang, edit_label, dialog_title, save_label, message in locales:
        with browser.new_context(locale=lang, viewport={"width": 1280, "height": 800}) as context:
            context.set_default_timeout(20000)
            updates = []
            repaired = [False]
            provider = {
                "id": 7, "op": "github", "oauth_type": "github",
                "client_id": "oauth-client", "issuer": "", "scopes": "",
                "auto_register": False, "pkce_enable": False, "pkce_method": "S256",
                "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z",
            }

            def oauth_api(route):
                path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
                if path == "oauth/list":
                    route.fulfill(json={"code": 0, "data": {"list": [provider], "total": 1}})
                elif path == "oauth/update":
                    payload = route.request.post_data_json
                    updates.append((payload.get("id"), payload.get("client_secret")))
                    if not repaired[0] and not payload.get("client_secret"):
                        route.fulfill(status=500, json={"code": 500, "message": message, "data": None})
                    else:
                        repaired[0] = True
                        route.fulfill(json={"code": 0, "data": None})
                else:
                    mock_sidebar_api(route)

            context.route("**/api/admin/**", oauth_api)
            context.add_init_script(
                "localStorage.setItem('access_token', 'sidebar-test-token');"
                f"localStorage.setItem('lang', {json.dumps(lang)})")
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.goto(BASE + "/admin/#/admin/security/oauth", wait_until="domcontentloaded")
            edit = page.locator(".row-actions").get_by_role("button", name=edit_label, exact=True)
            expect(edit).to_be_visible()
            edit.click()
            dialog = page.get_by_role("dialog", name=dialog_title)
            expect(dialog).to_be_visible()
            secret = dialog.locator('input[autocomplete="new-password"]')
            save = dialog.get_by_role("button", name=save_label, exact=True)
            expect(secret).to_have_value("")
            expect(secret).to_have_attribute("type", "password")
            save.click()
            toast = page.locator(".el-message--error")
            expect(toast.filter(has_text=message)).to_be_visible()
            expect(dialog).to_be_visible()
            expect(save).to_be_enabled()
            require(toast.count() == 1, f"{lang}: duplicate recovery errors")
            require(updates == [(7, "")], f"{lang}: blank update did not reach provider")
            secret.fill("replacement-test-secret")
            save.click()
            expect(dialog).not_to_be_visible()
            require(updates == [(7, ""), (7, "replacement-test-secret")],
                    f"{lang}: replacement was not submitted correctly")
            edit.click()
            expect(dialog).to_be_visible()
            expect(secret).to_have_value("")
            save.click()
            expect(dialog).not_to_be_visible()
            require(updates == [(7, ""), (7, "replacement-test-secret"), (7, "")],
                    f"{lang}: repaired secret was not preserved on blank update")
            require(not pageerrors, f"{lang}: pageerror during OAuth recovery")
    print("PASS OAuth secret recovery: localized failure, explicit replacement and blank preservation (en, ru, zh-CN)", flush=True)



def verify_required_admin_mfa(browser):
    # Exercise the compiled UI; the Go router tests cover actual TOTP,
    # challenge consumption and session issuance independently.
    for primary in ("password", "oidc"):
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 800}) as context:
            context.set_default_timeout(20000)
            context.add_init_script("localStorage.setItem('lang', 'en')")
            if primary == "oidc":
                context.add_init_script("""localStorage.setItem('oidc_code', 'fixture-oidc-state');
                    localStorage.setItem('oidc_code_expiry', String(Date.now() + 60000))""")
            enrolled = False
            issued = False
            attempts = []
            premature = []
            codes = [f"fixture-recovery-{i}" for i in range(10)]
            enrollment = {
                "mfa_required": True, "challenge": "enroll:fixture",
                "enrollment": {
                    "secret": "JBSWY3DPEHPK3PXP",
                    "qr": "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='200' height='200'/%3E",
                    "proof": "fixture-proof",
                },
            }
            user = {"id": 1, "username": "sidebar-test", "token": "sidebar-test-token",
                    "route_names": ["*"], "role": "admin"}

            def api(route):
                nonlocal enrolled, issued
                request = route.request
                path = request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
                if not issued and request.headers.get("api-token"):
                    premature.append(path)
                if path == "login-options":
                    data = {"ops": ["oidc"] if primary == "oidc" else [],
                            "disable_pwd": False, "register": False,
                            "need_captcha": False, "auto_oidc": False}
                elif path in ("login", "oidc/auth-query"):
                    attempts.append(path)
                    data = ({"mfa_required": True, "challenge": "fixture-verify"}
                            if enrolled else enrollment)
                elif path == "login/2fa":
                    payload = request.post_data_json
                    attempts.append(payload)
                    if payload == {"challenge": "enroll:fixture", "code": "123456",
                                   "proof": "fixture-proof"} and not enrolled:
                        enrolled = True
                        data = {"recovery_codes": codes}
                    elif payload == {"challenge": "fixture-verify", "code": codes[0]} and enrolled and not issued:
                        issued = True
                        data = user
                    else:
                        route.fulfill(json={"code": 400, "message": "Invalid authentication code"})
                        return
                else:
                    mock_sidebar_api(route)
                    return
                route.fulfill(json={"code": 0, "data": data})

            context.route("**/api/admin/**", api)
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.goto(BASE + "/admin/#/login", wait_until="domcontentloaded")
            card = page.locator(".login-card")
            username = card.locator('input[autocomplete="username"]')
            password = card.locator('input[autocomplete="current-password"]')
            code = card.locator('input[autocomplete="one-time-code"]')
            confirm = card.get_by_role("button", name="Confirm", exact=True)

            def password_login():
                expect(username).to_be_visible()
                expect(card.locator(".login-options-status")).to_have_count(0)
                username.fill("sidebar-test")
                password.fill("fixture-password")
                card.locator('button[type="submit"]').click()

            def require_no_session():
                expect(page).to_have_url(re.compile(r"#/login(\?|$)"))
                require(page.evaluate("""() => localStorage.getItem('access_token') === null
                    && localStorage.getItem('user_info') === null"""), "premature account session")

            if primary == "password":
                password_login()
            expect(card.get_by_alt_text("TOTP QR")).to_be_visible()
            expect(card.locator("input[readonly]")).to_have_value(enrollment["enrollment"]["secret"])
            expect(password).to_have_count(0)
            require_no_session()

            code.fill("000000")
            confirm.click()
            expect(page.get_by_text("Invalid authentication code", exact=True)).to_be_visible()
            expect(code).to_have_value("")
            expect(card.get_by_alt_text("TOTP QR")).to_be_visible()
            require_no_session()

            card.get_by_role("button", name="Cancel", exact=True).click()
            expect(username).to_be_visible()
            expect(card.get_by_alt_text("TOTP QR")).to_have_count(0)
            require_no_session()
            password_login()
            expect(card.get_by_alt_text("TOTP QR")).to_be_visible()
            code.fill("123456")
            confirm.click()
            recovery = card.locator("textarea")
            expect(recovery).to_be_visible()
            expect(recovery).to_have_value("\n".join(codes))
            require_no_session()
            require(page.evaluate("() => !JSON.stringify(localStorage).includes('fixture-recovery-')"),
                    "recovery codes persisted")
            require(page.evaluate("() => !window.dispatchEvent(new Event('beforeunload', {cancelable: true}))"),
                    "unacknowledged recovery codes do not protect navigation")
            card.get_by_role("button", name="I saved the codes — sign in again", exact=True).click()
            expect(recovery).to_have_count(0)
            require_no_session()

            # Enrollment is not authentication: fresh primary login and a
            # second factor are required. Recovery codes must work here.
            password_login()
            expect(code).to_be_visible()
            expect(card.get_by_alt_text("TOTP QR")).to_have_count(0)
            require_no_session()
            code.fill(codes[0])
            confirm.click()
            expect(page).to_have_url(re.compile(r"#/dashboard$"))
            require(page.evaluate("localStorage.getItem('access_token')") == user["token"],
                    "completed MFA did not establish the session")
            require(attempts == [
                "login" if primary == "password" else "oidc/auth-query",
                {"challenge": "enroll:fixture", "code": "000000", "proof": "fixture-proof"},
                "login",
                {"challenge": "enroll:fixture", "code": "123456", "proof": "fixture-proof"},
                "login",
                {"challenge": "fixture-verify", "code": codes[0]},
            ], f"{primary}: unexpected MFA request sequence")
            require(not premature, f"{primary}: premature token sent to {premature}")
            require(not pageerrors, f"{primary}: pageerror during MFA: {pageerrors}")
    print("PASS required admin MFA: password/OIDC challenge, retry, cancel, enrollment, recovery acknowledgement and fresh login (mock API)", flush=True)

def select_el_option(page, input_id, option_text):
    """Pick an Element Plus select option by its visible label."""
    # The inner combobox input is covered by the select's own placeholder, so
    # open the dropdown through its actionability-checked wrapper.
    wrapper = page.locator(f"#{input_id}").locator(
        "xpath=ancestor::div[contains(@class, 'el-select__wrapper')]").first
    wrapper.click()
    option = page.locator(".el-select-dropdown__item:visible", has_text=option_text).first
    expect(option).to_be_visible()
    option.click()
    page.wait_for_timeout(50)


def wait_for_focus(page, element_id, message):
    for _ in range(100):
        if page.evaluate("document.activeElement?.id") == element_id:
            return
        page.wait_for_timeout(20)
    raise AssertionError(f"{message}: activeElement is {page.evaluate('document.activeElement?.id')}")


def custom_client_api(state):
    """Custom Client builder routes, layered over the shared sidebar mock."""

    def handler(route):
        path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
        if path == "custom_build/list":
            route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
        elif path == "custom_preset/list":
            route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
        elif path == "custom_build/versions":
            route.fulfill(json={"code": 0, "data": {"versions": [{"version": "1.4.8"}, {"version": "1.4.7"}]}})
        elif path == "custom_build/create":
            state["create"] += 1
            # Server-owned field reason in the same envelope as the Go API: the
            # UI must reveal the owning tab, focus the field and render it inline.
            route.fulfill(status=400, json={
                "code": 101, "message": "OperationFailed",
                "data": {"fields": [{"field": "key", "code": "invalid_format"}]},
            })
        else:
            mock_sidebar_api(route)

    return handler


def verify_custom_client(browser):
    english = catalog("en")
    tab_keys = ("BuilderTabClient", "CustomServer", "Security", "BuilderGroupInterface", "Branding")
    tab_labels = [translate(english, key) for key in tab_keys]
    pane_fields = {
        "client": ["BuilderSectionTarget", "BuilderSectionLinks", "Platform", "Version", "AppName",
                   "CompanyName", "CustomUrl", "WebsiteUrl", "PrivacyPolicy"],
        "connection": ["BuilderSectionEndpoints", "Host", "Key", "ApiServer", "RelayServer"],
        "security": ["BuilderSectionApproval", "BuilderSectionConnectionPolicy", "Permissions",
                     "BuilderSectionTransferDirection", "BuilderSectionAccessRestrictions",
                     "PasswordApproveMode", "PermanentPassword", "Direction", "DenyLan",
                     "HideConnectionManagement", "PermissionType", "Keyboard",
                     "BuilderOneWayClipboardRedirection", "BuilderAllowLogonScreenPassword",
                     "BuilderDisableChangePermanentPassword"],
        "interface": ["BuilderSectionAppearance", "BuilderSectionMainWindow",
                      "BuilderGroupSettingsAccess", "BuilderSectionAdvanced", "Theme",
                      "RemoveWallpaper", "BuilderHidePoweredBy", "BuilderMainWindowAlwaysOnTop",
                      "BuilderHideAccountPasswordLogin", "BuilderHideStopService", "CycleMonitor",
                      "XOffline", "RemoveNewVersionNotif", "AndroidAppId"],
        "branding": ["BuilderSectionImages", "AppIcon", "AppLogo", "PrivacyScreen",
                     "BrandingImagesMechanicsNote"],
    }

    with authenticated_context(browser, viewport=(1280, 800)) as context:
        state = {"create": 0}
        context.route("**/api/admin/**", custom_client_api(state))
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/custom-client", wait_until="domcontentloaded")
        expect(page.locator(".custom-client .el-form")).to_be_visible()

        tabs = page.locator(".el-tabs__item")
        require(tabs.count() == 5, f"expected five builder tabs, got {tabs.count()}")
        require(tabs.all_inner_texts() == tab_labels,
                f"tab labels {tabs.all_inner_texts()} != {tab_labels}")
        save_browser_screenshot(page, "custom-client-1280x800-en-light")

        for tab_name, label in zip(("client", "connection", "security", "interface", "branding"), tab_labels):
            page.get_by_role("tab", name=label, exact=True).click()
            pane = page.locator(f"#pane-{tab_name}")
            expect(pane).to_be_visible()
            for key in pane_fields[tab_name]:
                expect(pane.get_by_text(translate(english, key), exact=True).first).to_be_visible()
        save_browser_screenshot(page, "custom-client-tabs-branding-1280x800-en-light")

        # Required-field validation: the owning tab is revealed and the first
        # field in canonical visual order (Client -> platform) takes focus.
        page.get_by_role("button", name=translate(english, "StartBuild"), exact=True).click()
        expect(page.locator("#pane-client")).to_be_visible()
        require(page.locator(".el-tabs__item").first.get_attribute("aria-selected") == "true",
                "the Client tab was not activated for the first invalid field")
        wait_for_focus(page, "custom-client-platform-input",
                       "required-field validation did not focus the first invalid field")

        # Server-owned field error: local validation passes, the mocked create
        # rejects with key/invalid_format, and the owning tab + field react.
        select_el_option(page, "custom-client-platform-input", translate(english, "PlatformLinux"))
        select_el_option(page, "custom-client-version-input", "1.4.8")
        page.locator("#custom-client-app_name-input").fill("DeskForge Browser Test")
        page.locator(".el-tabs__item").nth(1).click()  # Connection owns key
        expect(page.locator("#pane-connection")).to_be_visible()
        page.locator("#custom-client-key-input").fill("browser-test-key")
        with page.expect_response(
                lambda response: response.request.method == "POST" and
                response.url.split("?")[0].endswith("/custom_build/create")):
            page.get_by_role("button", name=translate(english, "StartBuild"), exact=True).click()
        require(state["create"] == 1, f"expected one create request, got {state['create']}")
        expect(page.locator("#custom-client-key-error")).to_be_visible()
        expect(page.locator("#custom-client-key-error")).to_have_text(
            translate(english, "CustomClientKeyInvalidFormat"))
        expect(page.locator("#pane-connection")).to_be_visible()
        wait_for_focus(page, "custom-client-key-input",
                       "server field error did not focus its field")
        save_browser_screenshot(page, "custom-client-server-error-1280x800-en-light", full_page=True)

        # Sticky action bar: pinned below the app header while scrolling, and a
        # field scrolled to by focus lands below it, never underneath it.
        page.locator(".el-tabs__item").nth(2).click()  # Security: a tall pane
        expect(page.locator("#pane-security")).to_be_visible()
        page.evaluate("window.scrollTo(0, 0)")
        page.wait_for_timeout(100)
        bar = page.locator(".builder-action-bar")
        expect(bar).to_be_visible()
        header_height = page.locator(".app-header").evaluate("el => el.getBoundingClientRect().height")
        page.evaluate("window.scrollTo(0, 600)")
        page.wait_for_timeout(150)
        box = bar.bounding_box()
        require(abs(box["y"] - header_height) <= 1,
                f"sticky bar top {box['y']} != app header height {header_height}")
        require(box["y"] >= 0 and box["y"] + box["height"] <= 800,
                f"sticky bar left the viewport after scrolling: {box}")

        target = page.locator("#custom-client-pass_approve_mode-input")
        target_top = target.evaluate("el => el.getBoundingClientRect().top + window.scrollY")
        page.evaluate(f"window.scrollTo(0, {target_top + 400})")
        page.wait_for_timeout(100)
        target.focus()
        page.wait_for_timeout(150)
        measure = page.evaluate("""() => {
            const bar = document.querySelector('.builder-action-bar').getBoundingClientRect()
            const focused = document.activeElement.getBoundingClientRect()
            return { barTop: bar.top, barBottom: bar.bottom, focusedTop: focused.top, id: document.activeElement.id }
        }""")
        require(measure["id"] == "custom-client-pass_approve_mode-input",
                f"focus landed on {measure['id']}, not the requested field")
        require(measure["barTop"] >= 0, f"sticky bar left the viewport: {measure}")
        require(measure["focusedTop"] >= measure["barBottom"] - 1,
                f"focused field overlaps the sticky action bar: {measure}")

        # No page-level horizontal overflow at the reference widths; the
        # builder card fills the workspace content box like the other admin pages.
        for width, height in ((1280, 800), (899, 800), (1920, 1080), (3440, 1440)):
            page.set_viewport_size({"width": width, "height": height})
            page.wait_for_timeout(200)
            overflow = page.evaluate("document.documentElement.scrollWidth - window.innerWidth")
            require(overflow <= 0, f"{width}x{height} has {overflow}px of page-level horizontal overflow")
            widths = page.evaluate("""() => {
                const main = document.querySelector('.app-main')
                const style = getComputedStyle(main)
                const workspace = main.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight)
                const card = document.querySelector('.custom-client .new-build').getBoundingClientRect().width
                return { workspace, card }
            }""")
            require(abs(widths["card"] - widths["workspace"]) <= 2,
                    f"builder card at {width}x{height} is {widths['card']}px wide, "
                    f"expected the {widths['workspace']}px workspace content width")
            save_browser_screenshot(page, f"custom-client-{width}x{height}-en-light")

        page.wait_for_timeout(300)
        require(not pageerrors, f"pageerror on the Custom Client page: {pageerrors}")

    # Locales come from localStorage 'lang' (the store's own keys).
    for lang, tag in (("ru", "ru"), ("zh-CN", "zh_CN")):
        with authenticated_context(browser, viewport=(1280, 800), lang=lang) as context:
            context.route("**/api/admin/**", custom_client_api({"create": 0}))
            page = context.new_page()
            page.goto(BASE + "/admin/#/admin/custom-client", wait_until="domcontentloaded")
            expect(page.locator(".custom-client .el-form")).to_be_visible()
            localized = catalog(lang)
            expected = [translate(localized, key) for key in tab_keys]
            labels = page.locator(".el-tabs__item").all_inner_texts()
            require(labels == expected, f"{lang} tab labels {labels} != {expected}")
            save_browser_screenshot(page, f"custom-client-1280x800-{tag}-light", full_page=True)

    # Dark theme is a supported setting stored in localStorage 'theme-mode'.
    with authenticated_context(browser, viewport=(1280, 800), theme="dark") as context:
        context.route("**/api/admin/**", custom_client_api({"create": 0}))
        page = context.new_page()
        page.goto(BASE + "/admin/#/admin/custom-client", wait_until="domcontentloaded")
        expect(page.locator(".custom-client .el-form")).to_be_visible()
        require(page.evaluate("document.documentElement.classList.contains('dark')"),
                "dark theme was not applied from localStorage")
        save_browser_screenshot(page, "custom-client-1280x800-en-dark")

    if os.environ.get("DESKFORGE_VISUAL_BASE_DIST"):
        with authenticated_context(browser, viewport=(1280, 800)) as context:
            context.route("**/api/admin/**", custom_client_api({"create": 0}))
            page = context.new_page()
            page.goto(BASE + "/base/admin/#/admin/custom-client", wait_until="domcontentloaded")
            expect(page.locator(".custom-client .el-form")).to_be_visible()
            save_browser_screenshot(page, "base-custom-client-1280x800-en-light", full_page=True)
    print("PASS custom client: five tabs and pane fields, tab-aware invalid focus, "
          "server field error focus, sticky bar, 1280/899 widths, en/ru/zh-CN, dark", flush=True)


def capture_dialog_evidence(browser):
    if not os.environ.get("DESKFORGE_VISUAL_OUTPUT"):
        return

    def evidence_api(route):
        path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
        if path == "rustdesk/cmdList":
            route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
            return
        if path == "rustdesk/sendCmd":
            payload = route.request.post_data_json
            values = command_responses(payload["target"])
            route.fulfill(json={"code": 0, "data": values[payload["cmd"]]})
            return
        mock_sidebar_api(route)

    with browser.new_context(locale="ru-RU", viewport={"width": 390, "height": 844},
                             color_scheme="dark") as context:
        context.set_default_timeout(20000)
        context.route("**/api/admin/**", evidence_api)
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            "localStorage.setItem('lang', 'ru');"
            "localStorage.setItem('theme-mode', 'dark')")
        page = context.new_page()
        page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
        controls = page.locator(".server-control-page")
        controls.get_by_role("tab", name="Расширенный", exact=True).click()
        list_body = controls.locator(".list-body")
        expect(list_body).to_be_visible()
        list_body.get_by_role("button", name="Создать команду", exact=True).click()
        dialog = page.get_by_role("dialog", name="Создать команду")
        expect(dialog).to_be_visible()
        wait_dialog_settled(page.locator(".el-dialog.app-dialog:visible"))
        save_browser_screenshot(page, "catalog-create-dialog-390x844-ru-dark")
        page.keyboard.press("Escape")
        expect(dialog).not_to_be_visible()

    if os.environ.get("DESKFORGE_VISUAL_BASE_DIST"):
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900},
                                 color_scheme="light") as context:
            context.set_default_timeout(20000)
            context.route("**/api/admin/**", evidence_api)
            context.add_init_script(
                "localStorage.setItem('access_token', 'sidebar-test-token');"
                "localStorage.setItem('lang', 'en');"
                "localStorage.setItem('theme-mode', 'light')")
            page = context.new_page()
            page.goto(BASE + "/base/admin/#/admin/server/cmd", wait_until="domcontentloaded")
            controls = page.locator(".server-control-page")
            expect(controls.get_by_role("heading", name="Server Commands", level=1)).to_be_visible()
            controls.get_by_role("tab", name="Advanced", exact=True).click()
            list_body = controls.locator(".list-body")
            expect(list_body).to_be_visible()
            list_body.get_by_role("button", name="Create command", exact=True).click()
            dialog = page.get_by_role("dialog", name="Create command")
            expect(dialog).to_be_visible()
            save_browser_screenshot(page, "base-catalog-create-dialog-1280x900-en-light")
            page.keyboard.press("Escape")
            expect(dialog).not_to_be_visible()



def verify_message_box_localization(browser):
    close_labels = {
        "en": "Close this dialog",
        "ru": "Закрыть это диалоговое окно",
        "zh-CN": "关闭此对话框",
    }
    locales = [("en", "en-US"), ("ru", "ru-RU"), ("zh-CN", "zh-CN")]

    def locale_fixture():
        data = product_fixture()
        title_row = next(row for row in data["settings"] if row["name"] == "admin.title")
        title_row.update(desired="Changed title", desired_source="override", saved=True, pending=True)
        secret_row = next(row for row in data["settings"] if row["name"] == "ldap.bind-password")
        secret_row.update(desired=True)
        return data

    def locale_api(data):
        def api(route):
            path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
            if path == "config/product_settings":
                route.fulfill(json={"code": 0, "data": data})
                return
            if path == "rustdesk/cmdList":
                route.fulfill(json={"code": 0, "data": {"list": [
                    {"id": 1, "cmd": "h", "alias": "help", "option": "", "target": "21115", "explain": "Help"},
                ], "total": 1}})
                return
            if path == "rustdesk/sendCmd":
                payload = command_request(route)
                cmd = payload["cmd"]
                option = payload.get("option", "")
                if cmd == "h":
                    result = command_help(payload["target"])
                elif cmd == "rsc":
                    result = json.dumps({"servers": ["relay.example:21117"], "locked": False})
                elif cmd == "rs":
                    result = ""
                elif cmd in ("aur", "ml"):
                    result = "" if option else ("ALWAYS_USE_RELAY" if cmd == "aur" else "MUST_LOGIN") + ": false"
                elif cmd == "u":
                    result = USAGE_ROW
                elif cmd == "blocklist":
                    result = "192.0.2.10\n192.0.2.11"
                elif cmd == "blacklist":
                    result = "203.0.113.8"
                elif cmd in ("blocklist-add", "blocklist-remove", "blacklist-add", "blacklist-remove"):
                    result = ""
                else:
                    raise AssertionError(f"unexpected command: {payload}")
                route.fulfill(json={"code": 0, "data": result})
                return
            mock_sidebar_api(route)
        return api

    for lang, locale in locales:
        catalog_data = catalog(lang)
        def t(key, **params):
            value = translate(catalog_data, key)
            for name, replacement in params.items():
                value = value.replace("{" + name + "}", replacement)
            return value
        close_label = close_labels[lang]
        with browser.new_context(locale=locale, viewport={"width": 1280, "height": 900},
                                 color_scheme="light") as context:
            context.set_default_timeout(20000)
            context.route("**/api/admin/**", locale_api(locale_fixture()))
            context.add_init_script(
                "localStorage.setItem('access_token', 'sidebar-test-token');"
                f"localStorage.setItem('lang', {json.dumps(lang)})")
            page = context.new_page()
            pageerrors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
            expect(page.locator("html")).to_have_attribute("lang", lang)
            editor = page.locator(".product-settings")
            title_input = editor.locator('input[id="product-admin.title"]')
            expect(title_input).to_be_visible()
            page.wait_for_load_state("networkidle")
            title_row = editor.locator(".setting-row").filter(has=page.locator('input[id="product-admin.title"]'))

            title_row.get_by_role("button", name=t("Reset"), exact=True).click()
            box = page.locator(".el-message-box:visible")
            require_localized_message_box(
                page, box, title=t("Confirm"), message=t("ProductResetConfirm"),
                buttons=[t("Cancel"), t("Confirm")], close_label=close_label, lang=lang)
            box.get_by_role("button", name=t("Cancel"), exact=True).click()
            expect(box).not_to_be_visible()

            editor.get_by_role("button", name=t("ProductApply"), exact=True).click()
            box = page.locator(".el-message-box:visible")
            require_localized_message_box(
                page, box, title=t("ProductApply"), message=t("ProductApplyConfirm"),
                buttons=[t("Cancel"), t("Confirm")], close_label=close_label, lang=lang)
            box.get_by_role("button", name=t("Cancel"), exact=True).click()
            expect(box).not_to_be_visible()

            title_input.fill("Dirty title")
            page.locator(".server-config .page-header button").click()
            box = page.locator(".el-message-box:visible")
            require_localized_message_box(
                page, box, title=t("Confirm"), message=t("ProductDiscardConfirm"),
                buttons=[t("Cancel"), t("Confirm")], close_label=close_label, lang=lang)
            if lang == "ru":
                save_browser_screenshot(page, "product-confirm-ru-1280x900-light")
            box.get_by_role("button", name=t("Cancel"), exact=True).click()
            expect(box).not_to_be_visible()

            editor.get_by_role("tab", name=re.compile("^" + re.escape(t("ProductLDAP")))).click()
            clear_password = editor.get_by_role("button", name=t("ProductSecretClear"), exact=True)
            expect(clear_password).to_be_visible()
            clear_password.click()
            box = page.locator(".el-message-box:visible")
            require_localized_message_box(
                page, box, title=t("Confirm"), message=t("ProductSecretClearConfirm"),
                buttons=[t("Cancel"), t("Confirm")], close_label=close_label, lang=lang)
            box.get_by_role("button", name=t("Cancel"), exact=True).click()
            expect(box).not_to_be_visible()

            page.goto(BASE + "/admin/#/admin/server/cmd", wait_until="domcontentloaded")
            expect(page.locator("html")).to_have_attribute("lang", lang)
            controls = page.locator(".server-control-page")
            expect(controls).to_be_visible()
            page.wait_for_load_state("networkidle")
            for panel_key, list_key in (("CommandBlocklist", "CommandBlocklist"), ("CommandBlacklist", "CommandBlacklist")):
                panel = controls.locator(".command-panel").filter(
                    has=page.get_by_role("heading", name=t(panel_key), exact=True))
                panel.get_by_role("button", name=t("CommandClearList"), exact=True).click()
                box = page.locator(".el-message-box:visible")
                require_localized_message_box(
                    page, box, title=t("CommandClearList"),
                    message=t("CommandClearListConfirm", list=t(list_key)),
                    buttons=[t("Cancel"), t("CommandClearList")], close_label=close_label, lang=lang)
                box.get_by_role("button", name=t("Cancel"), exact=True).click()
                expect(box).not_to_be_visible()

            controls.get_by_role("tab", name=t("Advanced"), exact=True).click()
            list_body = controls.locator(".list-body")
            expect(list_body).to_be_visible()
            row = list_body.locator(".el-table__body tbody tr").first
            row.locator(".row-actions__trigger").click()
            page.locator(".row-actions-menu:visible .el-dropdown-menu__item").filter(has_text=t("Delete")).click()
            box = page.locator(".el-message-box:visible")
            require_localized_message_box(
                page, box, title=t("Delete"), message=t("Confirm?", param=t("Delete")),
                buttons=[t("Cancel"), t("Confirm")], close_label=close_label, lang=lang)
            box.get_by_role("button", name=t("Cancel"), exact=True).click()
            expect(box).not_to_be_visible()
            expect(list_body.locator(".el-table__body tbody tr")).to_have_count(1)

            list_body.get_by_role("button", name=t("CommandSendId"), exact=True).click()
            send_dialog = page.locator(".el-dialog.app-dialog:visible")
            expect(send_dialog).to_be_visible()
            send_dialog.locator("input").first.fill("test")
            send_dialog.get_by_role("button", name=t("Send"), exact=True).click()
            box = page.locator(".el-message-box:visible")
            require_localized_message_box(
                page, box, title=t("SendCmd"),
                message=t("CommandConfirmSend", target=t("CommandIdServer")) + "\ntest",
                buttons=[t("Cancel"), t("Send")], close_label=close_label, lang=lang)
            box.get_by_role("button", name=t("Cancel"), exact=True).click()
            expect(box).not_to_be_visible()
            page.keyboard.press("Escape")
            expect(send_dialog).not_to_be_visible()
            require(not pageerrors, f"{lang}: pageerror during message box localization: {pageerrors}")

    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900},
                             color_scheme="light") as context:
        context.set_default_timeout(20000)
        context.route("**/api/admin/**", locale_api(locale_fixture()))
        context.add_init_script(
            "localStorage.setItem('access_token', 'sidebar-test-token');"
            "localStorage.setItem('lang', 'en')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
        expect(page.locator("html")).to_have_attribute("lang", "en")
        editor = page.locator(".product-settings")
        title_input = editor.locator('input[id="product-admin.title"]')
        expect(title_input).to_be_visible()

        page.locator(".setting .el-dropdown .title .el-icon.el-tooltip__trigger").click()
        language_items = page.locator(".el-dropdown-menu:visible .el-dropdown-menu__item")
        expect(language_items.filter(has_text="Русский")).to_be_visible()
        language_items.filter(has_text="Русский").click()
        expect(page.locator("html")).to_have_attribute("lang", "ru")
        catalog_ru = catalog("ru")
        expect(editor.get_by_role("tablist")).to_have_accessible_name(translate(catalog_ru, "ServerConfig"))
        title_input.fill("Dirty title")
        page.locator(".server-config .page-header button").click()
        box = page.locator(".el-message-box:visible")
        require_localized_message_box(
            page, box, title=translate(catalog_ru, "Confirm"),
            message=translate(catalog_ru, "ProductDiscardConfirm"),
            buttons=[translate(catalog_ru, "Cancel"), translate(catalog_ru, "Confirm")],
            close_label=close_labels["ru"], lang="ru")
        box.get_by_role("button", name=translate(catalog_ru, "Cancel"), exact=True).click()
        expect(box).not_to_be_visible()

        page.locator(".setting .el-dropdown .title .el-icon.el-tooltip__trigger").click()
        language_items = page.locator(".el-dropdown-menu:visible .el-dropdown-menu__item")
        expect(language_items.filter(has_text="中文")).to_be_visible()
        language_items.filter(has_text="中文").click()
        expect(page.locator("html")).to_have_attribute("lang", "zh-CN")
        catalog_zh = catalog("zh-CN")
        expect(editor.get_by_role("tablist")).to_have_accessible_name(translate(catalog_zh, "ServerConfig"))
        require(page.evaluate("localStorage.getItem('lang')") == "zh-CN", "language switch did not persist")
        require(not pageerrors, f"pageerror during runtime language switch: {pageerrors}")
    print("PASS message box localization: localized titles, buttons, close names, accessible names and runtime language switch (en, ru, zh-CN)", flush=True)


def main():
    pageerrors = []
    channel = os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL") or None
    with sync_playwright() as playwright, playwright.chromium.launch(
        channel=channel
    ) as browser:
        with browser.new_context(
            locale="en-US", viewport={"width": 1280, "height": 900}
        ) as context:
            context.set_default_timeout(20000)
            page = context.new_page()
            page.on("pageerror", lambda error: pageerrors.append(str(error)))

            response = page.goto(BASE + "/admin/", wait_until="domcontentloaded")
            require(
                response is not None and response.ok,
                f"/admin/ page unavailable: HTTP {response.status if response else None}",
            )

            # Stable authored classes from admin-ui/src/views/login/login.vue,
            # not chunk hashes or translated copy.
            login_form = page.locator("#app .login-card .login-form")
            try:
                expect(login_form).to_be_visible(timeout=15000)
            except AssertionError as error:
                app_children = page.locator("#app").evaluate(
                    "element => element.childElementCount"
                )
                raise AssertionError(
                    "admin app did not mount/render the login form "
                    f"(url={page.url}, #app children={app_children}, "
                    f"pageerrors={pageerrors})"
                ) from error

            require(
                page.locator("#app").evaluate("element => element.childElementCount") > 0,
                "#app is empty (blank screen)",
            )
            expect(page.locator('.login-form input[type="password"]')).to_be_visible()
            require(
                page.locator(".login-form input").count() >= 2,
                "login form does not render username and password inputs",
            )
            expect(page.locator(".login-card .login-button").first).to_be_visible()
            expect(page).to_have_url(re.compile(r"#/login(\?|$)"))

            # Give late module/import errors a chance to surface.
            page.wait_for_timeout(500)
            require(not pageerrors, f"pageerror during /admin/ load: {pageerrors}")

        verify_authenticated_sidebar(browser)
        verify_console_roles(browser)
        verify_api_documentation_menu(browser)
        verify_refresh_stability(browser)
        verify_product_settings(browser)
        verify_public_key_fallback(browser)
        verify_server_commands(browser)
        verify_usage_states(browser)
        verify_command_capabilities(browser)
        verify_command_error_feedback(browser)
        verify_app_dialog_consumer(browser)
        verify_catalog(browser)
        verify_oauth_secret_recovery(browser)
        verify_required_admin_mfa(browser)
        verify_message_box_localization(browser)
        verify_server_ui_contrast(browser)
        verify_design_system(browser)
        verify_custom_client(browser)
        capture_dialog_evidence(browser)

    print("PASS admin UI mounts and renders the login form without pageerrors", flush=True)


if __name__ == "__main__":
    main()
