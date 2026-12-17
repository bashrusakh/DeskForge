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

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright


BASE = os.environ["DESKFORGE_TEST_URL"].rstrip("/")


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def authenticated_context(browser, viewport=(1280, 900)):
    context = browser.new_context(locale="en-US", viewport={"width": viewport[0], "height": viewport[1]})
    context.set_default_timeout(20000)
    context.route("**/api/admin/**", mock_sidebar_api)
    context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token'); localStorage.setItem('lang', 'en')")
    return context


def wait_pending(page, pending, message):
    for _ in range(100):
        if pending:
            break
        page.wait_for_timeout(10)
    require(len(pending) == 1, message)


def require_dialog_focus(dialog, message):
    require(dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"), message)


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


def peer_fixture():
    return {
        "list": [
            {"id": str(123456780 + i), "row_id": i + 1, "hostname": f"peer-{i}",
             "last_online_time": 990, "group_id": 0, "os": "Linux"}
            for i in range(3)
        ],
        "total": 3, "snapshot_at": 1000, "presence_window_seconds": 60,
    }


def product_fixture(id_server="old.example", generation="generation-1"):
    def setting(name, value, locked=False):
        return {"name": name, "value": value, "desired": value, "source": "deployment" if locked else "env",
                "desired_source": "deployment" if locked else "env", "fallback": value,
                "fallback_source": "env", "locked": locked, "saved": False, "pending": False}
    return {
        "settings": [
            setting("admin.title", "DeskForge"),
            setting("app.web-client", 1),
            setting("app.show-swagger", 1),
            setting("rustdesk.id-server", id_server),
            setting("rustdesk.ws-proxy", True),
            setting("rustdesk.ws-host", ""),
            setting("rustdesk.public-api-server", "https://desk.example", True),
            setting("proxy.enable", False),
            setting("proxy.host", "http://proxy.example:3128"),
        ],
        "generation": generation, "restart_available": True, "domain": "",
    }


def mock_sidebar_api(route, *, swagger=0, route_names=None, web_client=0):
    # All requests are intercepted in this isolated browser context only.
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    fixtures = {
        "user/current": {"id": 1, "username": "sidebar-test", "token": "sidebar-test-token",
                         "route_names": ["*"] if route_names is None else route_names,
                         "role": "admin" if route_names is None else "user"},
        "config/admin": {"title": "DeskForge"},
        "config/app": {"web_client": web_client, "show_swagger": swagger},
        "config/server": {},
        "config/all": {"id_server": "old.example", "key": "public-key"},
        "config/product_settings": product_fixture(),
        "user/2fa": {"enabled": True, "required": True, "configured": True},
        "dashboard/stats": {"snapshot_at": 0, "presence_window_seconds": 30,
                            "total_peers": 0, "online_peers": 0, "offline_peers": 0,
                            "unknown_peers": 0, "total_users": 0, "total_groups": 0,
                            "recent_logins": 0, "total_logins": 0},
        "dashboard/health": {"active_connections": 0, "usage": []},
        "login_log/list": {"list": [], "total": 0},
        "user/list": {"list": [], "total": 0},
        "device_group/list": {"list": [], "total": 0},
        "peer/list": peer_fixture(),
        "my/login_log/list": {"list": [], "total": 0},
    }
    if path not in fixtures:
        route.fulfill(status=404, json={"code": 404, "message": "Unexpected test API"})
        return
    route.fulfill(json={"code": 0, "data": fixtures[path]})


def verify_authenticated_sidebar(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}) as context:
        context.set_default_timeout(20000)
        context.route("**/api/admin/**", mock_sidebar_api)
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
        context.route("**/api/admin/**", mock_sidebar_api)
        context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/dashboard", wait_until="domcontentloaded")

        kpi = page.locator(".kpi-grid")
        expect(kpi.locator(".kpi-value").first).to_have_text("0 / 0")
        stats = dict.fromkeys(("online_ids", "registered_ids", "online_peers", "total_peers",
                               "total_users", "total_groups", "recent_logins", "total_logins"), 0)
        stats.update(online_ids=2, registered_ids=3)
        verify_delayed_refresh(page, "dashboard/stats", page.locator(".kpi-panel__meta button"),
                               kpi, stats,
                               lambda: expect(kpi.locator(".kpi-value").first).to_have_text("0 / 0"))
        expect(kpi.locator(".kpi-value").first).to_have_text("2 / 3")

        login = page.locator(".login-card")
        empty = login.locator(".el-empty")
        expect(empty).to_be_visible()
        verify_delayed_refresh(page, "login_log/list", login.locator(".dashboard-snapshot-controls button"),
                               empty, {"list": [], "total": 0})

        page.evaluate("location.hash = '#/admin/devices'")
        devices = page.locator(".devices-page")
        rows = devices.locator(".el-table__body-wrapper tbody tr")
        expect(rows).to_have_count(3)
        expect(devices.locator(".peer-snapshot")).to_contain_text("1970-01-01")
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
        expect(actions).to_have_count(2)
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
        verify_delayed_refresh(page, "config/product_settings", config.locator(".page-header button"),
                               content, product_fixture("new.example"),
                               lambda: expect(endpoint).to_have_value("old.example"))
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

        def settings_api(route):
            path = route.request.url.split("?", 1)[0].split("/config/product_settings", 1)[-1]
            if path == "":
                route.fulfill(json={"code": 0, "data": data})
                return
            body = route.request.post_data_json if path != "/apply" else {}
            if denied[0]:
                route.fulfill(status=403, json={"code": 403, "message": "RecentLoginRequired", "data": None})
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

        context.route("**/api/admin/**", mock_sidebar_api)
        context.route(re.compile(r"/api/admin/config/product_settings(?:/[^?]*)?(?:\?.*)?$"), settings_api)
        context.route("**/api/admin/config/app", lambda route: mock_sidebar_api(
            route, swagger=next(row["value"] for row in data["settings"] if row["name"] == "app.show-swagger"), web_client=1))
        context.add_init_script("localStorage.setItem('access_token', 'sidebar-test-token')")
        page = context.new_page()
        pageerrors = []
        page.on("pageerror", lambda error: pageerrors.append(str(error)))
        page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
        editor = page.locator(".product-settings")
        title = editor.get_by_role("textbox", name="Server title", exact=True)
        expect(title).to_have_value("DeskForge")
        row = editor.locator(".setting-row").filter(has=page.get_by_role("textbox", name="Server title", exact=True))
        apply = editor.get_by_role("button", name="Apply and restart API")
        expect(apply).to_be_disabled()
        editor.get_by_role("tab", name="Client builder", exact=False).click()
        expect(editor.get_by_role("textbox", name="Public API server")).to_be_disabled()
        editor.get_by_role("tab", name="Client connection", exact=False).click()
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
        row.get_by_role("button", name="Save", exact=True).click()
        expect(row).to_contain_text("Pending restart")
        expect(row).to_contain_text("Current value: DeskForge")
        expect(title).to_be_focused()
        expect(editor.get_by_role("tab", name=re.compile(r"^General"))).to_contain_text("(1)")
        require(writes[-1] == ("/save", {"name": "admin.title", "value": "Changed title"}), "unexpected saved setting")
        expect(apply).to_be_enabled()
        row.get_by_role("button", name="Reset", exact=True).click()
        page.locator(".el-message-box__btns .el-button--primary").click()
        expect(title).to_have_value("DeskForge")
        expect(apply).to_be_disabled()
        expect(title).to_be_focused()
        title.fill("New title")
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
        swagger_row.get_by_role("button", name="Save", exact=True).click()
        expect(swagger_row).to_contain_text("Pending restart")
        require(writes[-1] == ("/save", {"name": "app.show-swagger", "value": 0}), "unexpected Swagger setting")
        expect(menu).to_be_visible()
        expect(apply).to_be_enabled()
        apply.click()
        page.locator(".el-message-box__btns .el-button--primary").click()
        expect(editor).to_contain_text("API restarted and saved settings are active.")
        expect(apply).to_be_disabled()
        expect(editor.get_by_role("tab", name=re.compile(r"^General"))).to_be_focused()
        expect(menu).to_have_count(0)
        swagger_row.get_by_role("button", name="Reset", exact=True).click()
        page.locator(".el-message-box__btns .el-button--primary").click()
        expect(swagger_switch).to_be_checked()
        expect(menu).to_have_count(0)
        apply.click()
        page.locator(".el-message-box__btns .el-button--primary").click()
        expect(menu).to_be_visible()
        expect(apply).to_be_disabled()
        denied[0] = True
        title.fill("Denied title")
        row.get_by_role("button", name="Save", exact=True).click()
        expect(editor.get_by_role("button", name="Sign in again")).to_be_visible()
        expect(title).to_have_value("Denied title")
        require(not pageerrors, f"pageerror during product settings: {pageerrors}")
    print("PASS product settings save/reset/apply, locked fields and recent login", flush=True)



def verify_server_commands(browser):
    with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 800}) as context:
        context.set_default_timeout(20000)
        entries = {"blocklist": ["192.0.2.10", "192.0.2.11"], "blacklist": []}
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
            payload = route.request.post_data_json
            cmd = payload["cmd"]
            option = payload.get("option", "")
            if cmd in hold:
                hold.remove(cmd)
                pending.append(route)
                pending_payload.append(payload)
                return
            if cmd == "h":
                result = "must-login\nalways-use-relay"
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
                result = "192.0.2.10 1 2 3 4 5"
            elif cmd in entries:
                if fail_reads[0]:
                    route.fulfill(json={"code": 101, "message": "Read failed"})
                    return
                result = "\n".join(entries[cmd])
            elif cmd in ("blocklist-add", "blocklist-remove"):
                writes.append(payload)
                if cmd.endswith("-add"):
                    entries["blocklist"].extend(option.split("|"))
                elif option == "all":
                    entries["blocklist"].clear()
                else:
                    entries["blocklist"] = [ip for ip in entries["blocklist"] if ip not in option.split("|")]
                result = ""
            else:
                raise AssertionError(f"unexpected command: {payload}")
            route.fulfill(json={"code": 0, "data": result})

        context.route("**/api/admin/**", mock_sidebar_api)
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
        expect(limited.get_by_text("No entries", exact=True)).to_be_visible()
        expect(controls.locator(".command-panel .data-table")).to_contain_text("192.0.2.10")
        expect(controls.get_by_role("heading", name="Server Commands", level=1)).to_be_visible()
        expect(blocked.get_by_role("heading", name="Blocked IPs", level=2)).to_be_visible()
        expect(controls.get_by_role("textbox", name="Relay servers")).to_have_value("relay.example:21117")
        runtime_alert = controls.locator(".command-runtime-alert")
        expect(runtime_alert).to_have_class(re.compile(r"\bel-alert--warning\b"))
        expect(runtime_alert.locator(".el-alert__title")).to_contain_text("Changes are sent to the running server")

        refresh = blocked.get_by_role("button", name="Refresh")
        add = blocked.get_by_role("button", name="Add", exact=True)
        bulk_delete = blocked.get_by_role("button", name="Delete", exact=True)
        clear = blocked.get_by_role("button", name="Clear list")
        refresh.scroll_into_view_if_needed()
        button_before = refresh.bounding_box()
        hold.append("blocklist")
        refresh.focus()
        page.keyboard.press("Enter")
        expect(refresh).to_be_disabled()
        wait_pending()
        require_stable_geometry(button_before, refresh.bounding_box(), "blocklist refresh button")
        for control in (refresh, add, bulk_delete, clear,
                        blocked.get_by_role("button", name="Delete: 192.0.2.10", exact=True)):
            expect(control).to_be_disabled()
        release("\n".join(entries["blocklist"]))
        expect(refresh).to_be_enabled()
        expect(add).to_be_enabled()
        expect(clear).to_be_enabled()
        expect(refresh).to_be_focused()

        limited_refresh = limited.get_by_role("button", name="Refresh")
        limited_add = limited.get_by_role("button", name="Add", exact=True)
        limited_refresh.scroll_into_view_if_needed()
        button_before = limited_refresh.bounding_box()
        hold.append("blacklist")
        limited_refresh.focus()
        page.keyboard.press("Enter")
        expect(limited_refresh).to_be_disabled()
        wait_pending()
        require_stable_geometry(button_before, limited_refresh.bounding_box(), "blacklist refresh button")
        expect(limited_add).to_be_disabled()
        release("")
        expect(limited_add).to_be_enabled()
        expect(limited_refresh).to_be_focused()

        usage = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Usage"))
        usage_refresh = usage.get_by_role("button", name="Refresh")
        usage_refresh.scroll_into_view_if_needed()
        button_before = usage_refresh.bounding_box()
        hold.append("u")
        usage_refresh.focus()
        page.keyboard.press("Enter")
        expect(usage_refresh).to_be_disabled()
        wait_pending()
        require_stable_geometry(button_before, usage_refresh.bounding_box(), "u refresh button")
        release("192.0.2.10 1 2 3 4 5")
        expect(usage_refresh).to_be_enabled()
        expect(usage_refresh).to_be_focused()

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

        clear.focus()
        page.keyboard.press("Enter")
        clear_dialog = page.get_by_role("dialog", name="Clear list")
        expect(clear_dialog).to_be_visible()
        clear_dialog.get_by_role("button", name="Cancel").click()
        require(not writes, "cancel sent a destructive command")
        add.click()
        dialog = page.get_by_role("dialog", name="Add: Blocked IPs")
        expect(dialog).to_be_visible()
        dialog.get_by_role("textbox").fill("192.0.2.12|192.0.2.13")
        dialog.get_by_role("button", name="Confirm").click()
        expect(blocked.locator(".command-ip-list li")).to_have_count(4)
        require(writes[-1]["option"] == "192.0.2.12|192.0.2.13", "multi-IP payload changed")
        row_delete = blocked.get_by_role("button", name="Delete: 192.0.2.12", exact=True)
        row_delete.focus()
        page.keyboard.press("Enter")
        dialog = page.get_by_role("dialog")
        expect(dialog.get_by_role("textbox", name="IP")).to_have_value("192.0.2.12")
        dialog.get_by_role("button", name="Confirm").click()
        expect(blocked.locator(".command-ip-list li")).to_have_count(3)
        require(writes[-1]["option"] == "192.0.2.12", "row deletion changed payload")
        expect(refresh).to_be_focused()

        add.click()
        dialog = page.get_by_role("dialog", name="Add: Blocked IPs")
        expect(dialog).to_be_visible()
        dialog.get_by_role("textbox").fill("192.0.2.20")
        hold.append("blocklist-add")
        dialog.get_by_role("button", name="Confirm").click()
        expect(dialog).to_be_visible()
        wait_pending()
        require(dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "dialog lost focus to body while busy")
        page.keyboard.press("Tab")
        require(dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "Tab escaped a busy dialog")
        page.keyboard.press("Shift+Tab")
        require(dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "Shift+Tab escaped a busy dialog")
        fail_pending("Write failed")
        expect(dialog).to_be_visible()
        expect(dialog.get_by_role("textbox", name="IP")).to_be_focused()
        expect(page.locator(".el-message--error").filter(has_text="Operation failed").last).to_be_visible()
        page.wait_for_timeout(50)
        require(page.locator(".el-message--error").filter(has_text="Write failed").count() == 0,
                "blocklist write failure leaked the raw server message into a toast")
        page.keyboard.press("Tab")
        require(dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "Tab escaped a dialog after failure")
        page.keyboard.press("Shift+Tab")
        require(dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "Shift+Tab escaped a dialog after failure")
        dialog.get_by_role("button", name="Cancel").click()
        expect(dialog).not_to_be_visible()
        expect(add).to_be_focused()

        row_delete = blocked.get_by_role("button", name="Delete: 192.0.2.10", exact=True)
        row_delete.focus()
        page.keyboard.press("Enter")
        delete_dialog = page.get_by_role("dialog", name="Delete: Blocked IPs")
        expect(delete_dialog).to_be_visible()
        hold.append("blocklist-remove")
        delete_dialog.get_by_role("button", name="Confirm").click()
        wait_pending()
        require(delete_dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "row delete dialog lost focus while busy")
        page.keyboard.press("Tab")
        require(delete_dialog.evaluate("el => el.contains(document.activeElement) && document.activeElement !== document.body"),
                "Tab escaped a busy row delete dialog")
        fail_pending("Remove failed")
        expect(delete_dialog).to_be_visible()
        expect(delete_dialog.get_by_role("textbox", name="IP")).to_be_focused()
        expect(page.locator(".el-message--error").filter(has_text="Operation failed").last).to_be_visible()
        page.wait_for_timeout(50)
        require(page.locator(".el-message--error").filter(has_text="Remove failed").count() == 0,
                "blocklist delete failure leaked the raw server message into a toast")
        delete_dialog.get_by_role("button", name="Cancel").click()
        expect(delete_dialog).not_to_be_visible()
        expect(row_delete).to_be_focused()
        fail_reads[0] = True
        refresh.focus()
        page.keyboard.press("Enter")
        expect(blocked.get_by_role("alert")).to_contain_text("Refresh failed")
        require(page.locator(".el-message--error").filter(has_text="Read failed").count() == 0,
                "blocklist refresh failure duplicated its inline alert with an interceptor toast")
        expect(blocked.locator(".command-ip-list li")).to_have_count(3)
        expect(clear).to_be_disabled()
        expect(refresh).to_be_focused()
        fail_reads[0] = False
        refresh.focus()
        page.keyboard.press("Enter")
        expect(clear).to_be_enabled()
        clear.focus()
        page.keyboard.press("Enter")
        clear_dialog = page.get_by_role("dialog", name="Clear list")
        expect(clear_dialog).to_be_visible()
        clear_dialog.get_by_role("button", name="Clear list").click()
        expect(blocked.get_by_text("No entries", exact=True)).to_be_visible()
        require(writes[-1]["option"] == "all", "clear payload changed")
        expect(clear).to_be_disabled()
        expect(refresh).to_be_focused()
        controls.get_by_role("tab", name="Advanced").click()
        expect(controls.get_by_text("Command catalog", exact=True)).to_be_visible()
        controls.get_by_role("tab", name="Simple").click()
        expect(blocked.get_by_text("No entries", exact=True)).to_be_visible()
        require(not pageerrors, f"pageerror during server commands: {pageerrors}")
    print("PASS server commands grouping, list readback, failure and confirmation", flush=True)


def verify_usage_states(browser):
    state = {"fail": True, "data": "192.0.2.10 1 2 3 4 5", "available": True}

    def commands_api(route):
        payload = route.request.post_data_json
        cmd = payload["cmd"]
        if cmd == "h":
            data = "must-login\nalways-use-relay" if state["available"] else ""
        elif cmd == "rsc":
            data = json.dumps({"servers": ["relay.example:21117"], "locked": False})
        elif cmd == "aur":
            data = "ALWAYS_USE_RELAY: false"
        elif cmd == "ml":
            data = "MUST_LOGIN: false"
        elif cmd == "u":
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
        state["fail"] = False
        usage.get_by_role("button", name="Refresh").click()
        expect(usage.locator(".data-table")).to_contain_text("192.0.2.10")
        for header in ("IP", "Time", "Total", "Highest", "Average", "Speed"):
            expect(usage.locator(".data-table th").filter(has_text=header).first).to_be_visible()
        state["data"] = ""
        usage.get_by_role("button", name="Refresh").click()
        expect(usage.get_by_text("No records", exact=True)).to_have_count(1)
        state["fail"] = True
        usage.get_by_role("button", name="Refresh").click()
        expect(usage.get_by_role("alert")).to_contain_text("Refresh failed; showing the last loaded list.")
        require(page.locator(".el-message--error").filter(has_text="Usage failed").count() == 0,
                "stale usage refresh duplicated its inline alert with an interceptor toast")
        expect(usage.locator(".data-table")).to_be_visible()
        expect(usage.get_by_text("Failed to load", exact=True)).to_have_count(0)
        state["available"] = False
        controls.get_by_role("button", name="Check availability").click()
        expect(usage.get_by_role("status")).to_contain_text("Unknown")
        expect(usage.get_by_text("Unknown", exact=True)).to_have_count(1)
        expect(usage.locator(".data-table")).to_have_count(0)
        require(not pageerrors, f"pageerror during usage states: {pageerrors}")
    print("PASS usage states: error, localized headers, empty, stale and unknown without duplicate copy", flush=True)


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
                payload = route.request.post_data_json
                cmd = payload["cmd"]
                if cmd == "rs":
                    route.fulfill(json={"code": 101, "message": "Save failed"})
                    return
                values = {
                    "h": "must-login\nalways-use-relay",
                    "rsc": json.dumps({"servers": ["relay.example:21117"], "locked": False}),
                    "aur": "ALWAYS_USE_RELAY: false",
                    "ml": "MUST_LOGIN: false",
                    "u": "192.0.2.10 1 2 3 4 5",
                    "blocklist": "",
                    "blacklist": "",
                }
                route.fulfill(json={"code": 0, "data": values[cmd]})

            context.route("**/api/admin/**", mock_sidebar_api)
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
    print("PASS relay save failure shows one localized error toast without raw duplicate (en, ru, zh-CN)", flush=True)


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
        require_dialog_focus(dialog, "async group dialog lost focus to body while busy")
        for key in ("Tab", "Shift+Tab"):
            page.keyboard.press(key)
            require_dialog_focus(dialog, f"{key} escaped a busy group dialog")
        page.keyboard.press("Escape")
        expect(dialog).to_be_visible()
        pending.pop().fulfill(json={"code": 101, "message": "Create failed"})
        expect(confirm).to_be_enabled()
        expect(name).to_be_focused()
        for key in ("Tab", "Shift+Tab"):
            page.keyboard.press(key)
            require_dialog_focus(dialog, f"{key} escaped a group dialog after failure")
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


CONTRAST_JS = r"""
(el) => {
  const parse = value => {
    const text = (value || '').trim()
    const rgb = text.match(/^rgba?\(([^)]+)\)$/)
    if (rgb) { const p = rgb[1].split(/[,\s/]+/).filter(Boolean).map(Number); return [p[0], p[1], p[2], p.length > 3 ? p[3] : 1] }
    const srgb = text.match(/^color\(srgb\s+([^)]+)\)$/)
    if (!srgb) throw new Error('unsupported color: ' + text)
    const p = srgb[1].trim().split(/[\s/]+/).filter(Boolean).map(Number)
    return [p[0] * 255, p[1] * 255, p[2] * 255, p.length > 3 ? p[3] : 1]
  }
  const over = (fg, bg) => [0, 1, 2].map(i => fg[i] * fg[3] + bg[i] * (1 - fg[3])).concat(1)
  const background = node => {
    const layers = []
    for (let n = node; n; n = n.parentElement) { const c = parse(getComputedStyle(n).backgroundColor); if (c[3] > 0) layers.push(c) }
    let out = over(parse(getComputedStyle(document.body).backgroundColor), [255, 255, 255, 1])
    for (let i = layers.length - 1; i >= 0; i--) out = over(layers[i], out)
    return out
  }
  const luminance = c => {
    const f = v => { v /= 255; return v <= 0.04045 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4) }
    return 0.2126 * f(c[0]) + 0.7152 * f(c[1]) + 0.0722 * f(c[2])
  }
  const cs = getComputedStyle(el), fg = parse(cs.color), bg = background(el)
  const text = fg[3] < 1 ? over(fg, bg) : fg, a = luminance(text), b = luminance(bg)
  return { ratio: (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05), fg: cs.color, bg: `rgb(${bg.slice(0, 3).map(v => Math.round(v)).join(', ')})` }
}
"""


def contrast(locator):
    return locator.evaluate(CONTRAST_JS)


def require_contrast(measurement, label):
    require(measurement["ratio"] >= 4.5, f"{label} contrast {measurement['ratio']:.2f}:1 ({measurement['fg']} on {measurement['bg']})")
    return measurement["ratio"]


def measure_toast(page, kind, message, label, measured):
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
    for theme in ("light", "dark"):
        with browser.new_context(locale="en-US", viewport={"width": 1280, "height": 900}) as context:
            context.set_default_timeout(20000)
            settings = product_fixture()
            title_row = next(row for row in settings["settings"] if row["name"] == "admin.title")
            title_row.update(desired="Changed title", desired_source="override", saved=True, pending=True)
            entries = {"blocklist": ["192.0.2.10", "192.0.2.11"], "blacklist": []}
            relay_servers = ["relay.example:21117"]

            def api(route):
                path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
                if path == "config/product_settings":
                    route.fulfill(json={"code": 0, "data": settings})
                elif path == "peer/list":
                    route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
                elif path == "rustdesk/cmdList":
                    route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
                elif path == "rustdesk/sendCmd":
                    payload = route.request.post_data_json
                    cmd = payload["cmd"]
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
                        "h": "must-login\nalways-use-relay",
                        "rsc": json.dumps({"servers": relay_servers, "locked": False}),
                        "aur": "ALWAYS_USE_RELAY: false",
                        "ml": "MUST_LOGIN: true",
                        "u": "192.0.2.10 1 2 3 4 5",
                    }
                    if cmd in entries:
                        values[cmd] = "\n".join(entries[cmd])
                    route.fulfill(json={"code": 0, "data": values[cmd]})
                else:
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
            alert = controls.locator(".command-runtime-alert")
            require("el-alert--warning" in (alert.get_attribute("class") or ""),
                    f"{theme}: runtime alert lost warning semantics")
            measured = {
                "alert": require_contrast(contrast(alert.locator(".el-alert__title")),
                                          f"{theme} runtime alert"),
            }
            solid = blocked.locator("button.el-button--danger:not(.is-plain):not(.is-text)")
            plain = blocked.get_by_role("button", name="Clear list")
            row_danger = blocked.get_by_role("button", name="Delete: 192.0.2.10", exact=True)
            for label, locator in (("solid delete", solid), ("clear list", plain), ("row delete", row_danger)):
                measured[label] = check_contrast_states(page, locator, f"{theme} {label}")
            blocked.get_by_role("button", name="Add", exact=True).click()
            warning_dialog = page.get_by_role("dialog", name="Add: Blocked IPs")
            expect(warning_dialog).to_be_visible()
            warning_dialog.get_by_role("button", name="Confirm").click()
            measure_toast(page, "warning", "Enter IP addresses; use Clear list to remove all entries.",
                          theme, measured)
            warning_dialog.get_by_role("button", name="Cancel").click()
            expect(warning_dialog).not_to_be_visible()
            relay_panel = controls.locator(".command-panel").filter(has=page.get_by_role("heading", name="Relay servers"))
            relay_input = relay_panel.get_by_role("textbox", name="Relay servers")
            relay_save = relay_panel.get_by_role("button", name="Save", exact=True)
            relay_input.fill("relay2.example:21117")
            relay_save.click()
            measure_toast(page, "success", "Operation Success", theme, measured)
            expect(relay_save).to_be_enabled()
            relay_input.fill("relay3.example:21117")
            relay_save.click()
            measure_toast(page, "error", "Operation failed", theme, measured)
            expect(relay_save).to_be_enabled()
            page.goto(BASE + "/admin/#/admin/devices", wait_until="domcontentloaded")
            devices = page.locator(".devices-page")
            export_button = devices.get_by_role("button", name="Export", exact=True)
            expect(export_button).to_be_enabled()
            export_button.click()
            measure_toast(page, "info", "No records", theme, measured)
            page.goto(BASE + "/admin/#/admin/server/config", wait_until="domcontentloaded")
            tag = page.locator(".product-settings .el-tag--warning")
            expect(tag).to_be_visible()
            measured["pending tag"] = require_contrast(contrast(tag), f"{theme} pending tag")
            require(not pageerrors, f"pageerror during {theme} contrast checks: {pageerrors}")
            summary[theme] = {key: round(value, 2) for key, value in measured.items()}
    print(f"PASS server UI computed contrast {summary}", flush=True)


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
        verify_api_documentation_menu(browser)
        verify_refresh_stability(browser)
        verify_product_settings(browser)
        verify_public_key_fallback(browser)
        verify_server_commands(browser)
        verify_usage_states(browser)
        verify_command_error_feedback(browser)
        verify_app_dialog_consumer(browser)
        verify_oauth_secret_recovery(browser)
        verify_required_admin_mfa(browser)
        verify_server_ui_contrast(browser)

    print("PASS admin UI mounts and renders the login form without pageerrors", flush=True)


if __name__ == "__main__":
    main()
