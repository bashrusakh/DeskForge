"""Real admin UI enrollment against a disposable, mandatory-policy CI server."""
import re
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright

from webclient_mfa_browser import (
    BASE, CERT_SPKI, PASSWORD, assert_no_session, envelope, new_context, require,
    safe_step,
)


def login(page):
    # The login form's first two inputs are username and password. Scope
    # selection to the form; no direct store calls or mocked API responses.
    form = page.locator(".login-form")
    form.locator("input").nth(0).fill("admin")
    form.locator("input").nth(1).fill(PASSWORD)
    with page.expect_response(
        lambda r: r.url == BASE + "/api/admin/login" and r.request.method == "POST"
    ) as pending:
        form.get_by_role("button", name="Login", exact=True).click()
    return envelope(pending.value, "admin first factor")


def confirm(page, code):
    page.locator('input[autocomplete="one-time-code"]').fill(code)
    with page.expect_response(
        lambda r: r.url == BASE + "/api/admin/login/2fa" and r.request.method == "POST"
    ) as pending:
        page.get_by_role("button", name="Confirm", exact=True).click()
    return envelope(pending.value, "admin MFA confirmation")


def deny_native(context):
    response = context.request.post(
        BASE + "/api/login",
        data={"username": "admin", "password": PASSWORD, "type": "account"},
    )
    require(response.status == 400, "unenrolled native admin was not rejected")
    require(not response.json().get("access_token"), "native login issued a token")



def verify_sidebar_scroll(page):
    # Exercise the actual authenticated layout, independent of dashboard data.
    # Temporary spacers guarantee overflow in both areas and are removed after.
    original_viewport = page.viewport_size
    try:
        for width, height in [(1920, 1080), (3440, 1440), (1280, 720)]:
            page.set_viewport_size({"width": width, "height": height})
            expect(page.locator(".app-left")).to_be_visible()
            if height == 1440:
                require(page.locator(".app-left .el-scrollbar__wrap").evaluate(
                    "el => el.scrollHeight <= el.clientHeight + 1"),
                    "short menu unexpectedly scrolls in tall viewport")
            metrics = page.evaluate("""async () => {
                const sidebar = document.querySelector('.app-left')
                const menu = sidebar.querySelector('.menus')
                const wrap = sidebar.querySelector('.el-scrollbar__wrap')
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
            const wrap = document.querySelector('.app-left .el-scrollbar__wrap')
            const active = wrap?.querySelector('.el-menu-item.is-active')
            if (!active || active.textContent.trim() !== "Server Config" ||
                !active.getClientRects().length) return false
            const a = active.getBoundingClientRect(), b = wrap.getBoundingClientRect()
            return a.top >= b.top - 1 && a.bottom <= b.bottom + 1
        }""")
        # Menu-wheel at the boundary must not scroll the page.
        page.evaluate("""() => {
            const spacer = document.createElement('div')
            spacer.id = 'sidebar-test-page-spacer'
            spacer.style.height = '200vh'
            document.querySelector('.app-main').append(spacer)
            window.scrollTo(0, 0)
            const wrap = document.querySelector('.app-left .el-scrollbar__wrap')
            wrap.scrollTop = wrap.scrollHeight
        }""")
        wrap = page.locator(".app-left .el-scrollbar__wrap")
        require(wrap.evaluate("(el) => el.scrollHeight > el.clientHeight"),
                "short viewport did not overflow menu")
        require(wrap.evaluate("(el) => getComputedStyle(el).overscrollBehaviorY") == "contain",
                "menu scroll chaining not contained")
        box = wrap.bounding_box()
        page.mouse.move(box["x"] + box["width"] / 2, box["y"] + box["height"] / 2)
        page.mouse.wheel(0, 600)
        # Wheel scrolling is asynchronous in Chromium.
        page.wait_for_timeout(200)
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
        page.set_viewport_size({"width": 390, "height": 500})
        expect(page.locator(".app-left")).not_to_be_visible()
        toggle.click()
        drawer = page.locator(".mobile-nav-drawer")
        expect(drawer).to_be_visible()
        expect(drawer.locator(".menus")).not_to_have_class(
            re.compile(r"el-menu--collapse"))
        page.wait_for_function("""() => {
            const wrap = document.querySelector('.mobile-nav-drawer .el-scrollbar__wrap')
            const active = wrap?.querySelector('.el-menu-item.is-active')
            if (!active || active.textContent.trim() !== "Server Config") return false
            const a = active.getBoundingClientRect(), b = wrap.getBoundingClientRect()
            return a.height > 0 && a.top >= b.top - 1 && a.bottom <= b.bottom + 1
        }""")
        metrics = drawer.evaluate("""el => {
            const body = el.querySelector('.el-drawer__body')
            const wrap = el.querySelector('.el-scrollbar__wrap')
            return { outer: body.scrollHeight - body.clientHeight,
                     menu: wrap.scrollHeight - wrap.clientHeight,
                     height: wrap.clientHeight }
        }""")
        require(metrics["outer"] <= 1 and metrics["height"] > 0 and metrics["menu"] > 0,
                f"mobile drawer has outer scroll or missing menu: {metrics}")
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


def main():
    with sync_playwright() as playwright, playwright.chromium.launch(
        args=["--ignore-certificate-errors-spki-list=" + CERT_SPKI]
    ) as browser:
        with new_context(browser) as context:
            deny_native(context)
            page = context.new_page()
            # Capture only startup diagnostics before entering any credentials.
            # Do not log request bodies, response bodies, headers or query strings.
            errors, failed, http_errors = [], [], []
            def record_error(error):
                errors.append(str(error)[:400])
            def record_failure(req):
                failed.append((req.resource_type, urlsplit(req.url).path, req.failure))
            def record_response(res):
                if res.status >= 400:
                    http_errors.append((res.status, urlsplit(res.url).path))
            page.on("pageerror", record_error)
            page.on("requestfailed", record_failure)
            page.on("response", record_response)
            try:
                response = page.goto(BASE + "/admin/#/login", wait_until="domcontentloaded")
                require(response is not None and response.ok, "admin login page unavailable")
                expect(page.locator(".login-form input").first).to_be_visible(timeout=20000)
            except Exception:
                startup = page.evaluate("""() => ({
                    path: location.pathname,
                    route: location.hash.split('?')[0],
                    appChildren: document.querySelector('#app')?.childElementCount ?? -1,
                    scripts: [...document.scripts].map(s => new URL(s.src || location.href).pathname)
                })""")
                print(f"ADMIN UI startup: {startup}; pageerrors={errors}; "
                      f"failed={failed}; http_errors={http_errors}", flush=True)
                raise
            finally:
                page.remove_listener("pageerror", record_error)
                page.remove_listener("requestfailed", record_failure)
                page.remove_listener("response", record_response)
            first = login(page)
            require(first.get("mfa_required") is True and not first.get("token"),
                    "unenrolled admin received a session")
            setup = first.get("enrollment") or {}
            require(setup.get("qr", "").startswith("data:image/png;base64,"),
                    "mandatory enrollment QR missing")
            expect(page.locator("img[alt='TOTP QR']")).to_be_visible()
            assert_no_session(page)
            denied = context.request.get(
                BASE + "/api/admin/user/current",
                headers={"api-token": first["challenge"]},
            )
            require(denied.json().get("code") == 403,
                    "enrollment challenge authorized a protected API route")
            deny_native(context)  # must not overwrite the in-flight web enrollment
            _, code = safe_step(setup["secret"], previous=True)
            result = confirm(page, code)
            recovery = result.get("recovery_codes") or []
            require(len(recovery) == 10 and not result.get("token"),
                    "enrollment must return recovery codes, not a session")
            expect(page.locator(".login-form textarea")).to_be_visible()
            require(page.locator(".login-form textarea").input_value() == "\n".join(recovery),
                    "recovery codes were not displayed")
            assert_no_session(page)
            page.get_by_role("button", name="I saved the codes — sign in again", exact=True).click()

            first = login(page)
            require(first.get("mfa_required") is True and not first.get("enrollment")
                    and not first.get("token"), "enrolled admin did not receive normal MFA")
            assert_no_session(page)
            signed_in = confirm(page, recovery[0])
            token = signed_in.get("token")
            require(bool(token), "verified login did not issue a token")
            page.wait_for_function("(token) => localStorage.getItem('access_token') === token",
                                   arg=token)
            page.wait_for_function("location.hash.startsWith('#/dashboard')")
            verify_sidebar_scroll(page)
            verify_navigation_modes(page)
            headers = {"api-token": token}
            status = envelope(context.request.get(BASE + "/api/admin/user/2fa", headers=headers),
                              "required MFA status")
            require(status.get("enabled") is True and status.get("required") is True,
                    "server did not enforce admin MFA status")
            rejected = context.request.post(BASE + "/api/admin/user/2fa/disable", headers=headers)
            require(rejected.json().get("code") != 0, "admin disabled mandatory MFA")
            page.goto(BASE + "/admin/#/my/info", wait_until="domcontentloaded")
            expect(page.get_by_text("Two-factor authentication is required for administrators.",
                                    exact=True)).to_be_visible()
            expect(page.get_by_role("button", name="Disable 2FA", exact=True)).to_have_count(0)
    print("PASS mandatory admin UI enrollment, native rejection, recovery login, disable guard",
          flush=True)


if __name__ == "__main__":
    main()
