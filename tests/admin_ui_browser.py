"""Headless Chromium smoke test for the built admin UI served at /admin/.

Catches the blank-white-screen regression from issue #282 (Pinia 4 removed
the single-object defineStore({ id }) form, so store creation crashed before
mount): the app must mount, redirect to the hash login route and render the
login form without any pageerror. No live Go API is required; the app handles
the pre-login config requests failing before the form is shown.

The static dist directory is served under /admin/ by admin_ui_browser.sh.
"""
import os
import re

from playwright.sync_api import expect, sync_playwright


BASE = os.environ["DESKFORGE_TEST_URL"].rstrip("/")


def require(condition, message):
    if not condition:
        raise AssertionError(message)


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

    print("PASS admin UI mounts and renders the login form without pageerrors", flush=True)


if __name__ == "__main__":
    main()
