"""Real admin UI enrollment against a disposable, mandatory-policy CI server."""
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


def main():
    with sync_playwright() as playwright, playwright.chromium.launch(
        args=["--ignore-certificate-errors-spki-list=" + CERT_SPKI]
    ) as browser:
        with new_context(browser) as context:
            deny_native(context)
            page = context.new_page()
            response = page.goto(BASE + "/admin/#/login", wait_until="domcontentloaded")
            require(response is not None and response.ok, "admin login page unavailable")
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
