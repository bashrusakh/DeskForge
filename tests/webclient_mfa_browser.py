"""Real Chromium smoke test against the freshly built DeskForge container.

No mocked login responses, injected adapter calls, production credentials or
remote machines are used. Enrollment/share fixtures use the real admin API.
"""
import base64
import hashlib
import hmac
import os
import struct
import time

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright


BASE = os.environ["DESKFORGE_TEST_URL"].rstrip("/")
PASSWORD = os.environ["DESKFORGE_TEST_PASSWORD"]
CERT_SPKI = os.environ["DESKFORGE_TEST_CERT_SPKI"]
PEER_ID = "987654321"


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def envelope(response, operation):
    require(response.ok, f"{operation}: HTTP {response.status}")
    result = response.json()
    require(result.get("code") == 0, f"{operation}: API code {result.get('code')}")
    return result.get("data")


def totp(secret, step):
    key = base64.b32decode(secret.upper() + "=" * (-len(secret) % 8))
    digest = hmac.new(key, struct.pack(">Q", step), hashlib.sha1).digest()
    offset = digest[-1] & 15
    value = struct.unpack(">I", digest[offset:offset + 4])[0] & 0x7FFFFFFF
    return f"{value % 1000000:06d}"


def safe_step(secret, previous=False, consumed=-1):
    """Avoid boundary races and adjacent-step collisions without changing time."""
    deadline = time.monotonic() + 70
    while time.monotonic() < deadline:
        now = time.time()
        current = int(now // 30)
        step = current - int(previous)
        code = totp(secret, step)
        if (
            2 <= now % 30 <= 20
            and step > consumed
            and all(code != totp(secret, other)
                    for other in range(current - 2, current + 3) if other != step)
        ):
            return step, code
        time.sleep(0.25)
    raise AssertionError("no safe TOTP time step")


def new_context(browser):
    context = browser.new_context(
        ignore_https_errors=True, locale="en-US", viewport={"width": 1280, "height": 900}
    )
    # The checked-in bundle supports the HTML renderer. It avoids fetching
    # CanvasKit from an external CDN while retaining real Flutter UI/events.
    context.add_init_script("window.flutterWebRenderer = 'html';")
    context.set_default_timeout(20000)
    return context


def named(page, text):
    # Old Flutter exposes its controls through semantic labels; the HTML
    # renderer can also expose visible text for the same control.
    return page.get_by_label(text, exact=True).or_(
        page.get_by_text(text, exact=True)
    ).filter(visible=True).first


def flutter_button(page, label):
    # The Flutter engine exposes the actual button as a semantic node.
    # Rendered flt-span text is not an actionable target.
    return page.locator(f'flt-semantics[role="button"][aria-label="{label}"]')


def enable_accessibility(page):
    placeholder = page.locator("flt-semantics-placeholder")
    menu = named(page, "Show menu")
    placeholder.or_(menu).first.wait_for(state="attached", timeout=60000)
    if placeholder.count():
        # Flutter places this accessibility activation element outside the
        # viewport. Dispatch the documented click rather than screen coords.
        placeholder.evaluate("(element) => element.click()")
    menu.wait_for(state="visible", timeout=30000)


def open_client(context):
    page = context.new_page()
    response = page.goto(BASE + "/webclient/", wait_until="domcontentloaded")
    require(response is not None and response.ok, "WebClient page unavailable")
    enable_accessibility(page)
    return page


def menu_state(page, stage):
    # This probe only runs in fresh contexts before credentials are entered.
    # Do not log request/response bodies, storage values, or input values.
    controls = page.locator("flt-semantics[aria-label]").evaluate_all("""nodes =>
        nodes.slice(0, 60).map(el => ({
            label: el.getAttribute('aria-label'),
            role: el.getAttribute('role'),
            width: Math.round(el.getBoundingClientRect().width),
            height: Math.round(el.getBoundingClientRect().height),
            pointerEvents: getComputedStyle(el).pointerEvents
        }))""")
    print(f"MENU {stage}: {controls}", flush=True)
    for label in ("Show menu", "Login", "ID/Relay Server", "About RustDesk"):
        print(f"MENU {stage}: {label}: "
              f"labels={page.get_by_label(label, exact=True).count()} "
              f"text={page.get_by_text(label, exact=True).count()} "
              f"visible={named(page, label).count()}", flush=True)


def probe_menu(browser, semantic=False):
    with new_context(browser) as context:
        page = open_client(context)
        menu = named(page, "Show menu")
        mode = "semantic" if semantic else "forced"
        print(f"MENU {mode} target: " + str(menu.evaluate("""el => {
            const rect = el.getBoundingClientRect();
            const x = rect.x + rect.width / 2, y = rect.y + rect.height / 2;
            let hit = document.elementFromPoint(x, y);
            while (hit && hit.shadowRoot) {
                const child = hit.shadowRoot.elementFromPoint(x, y);
                if (!child || child === hit) break;
                hit = child;
            }
            return {tag: el.tagName, role: el.getAttribute('role'),
                label: el.getAttribute('aria-label'),
                pointerEvents: getComputedStyle(el).pointerEvents,
                hitTag: hit && hit.tagName,
                hitLabel: hit && hit.getAttribute('aria-label'),
                hitIsTarget: hit === el, hitWithinTarget: !!hit && el.contains(hit)};
        }""")), flush=True)
        menu_state(page, mode + " before")
        if semantic:
            menu.dispatch_event("click")
        else:
            menu.click(force=True)
        try:
            named(page, "Login").wait_for(state="visible", timeout=20000)
            result = True
        except PlaywrightTimeoutError:
            result = False
        menu_state(page, mode + " after")
        print(f"MENU RESULT {mode}: Login visible={result}", flush=True)
        return result


def is_login(response):
    return response.url == BASE + "/api/login" and response.request.method == "POST"


def credential_field(page, label):
    # The shipped engine creates actual input/textarea elements with this
    # marker and copies the semantic label to aria-label (A.aCy / A.xt).
    return page.locator(
        f'[data-semantics-role="text-field"][aria-label^="{label}"]'
    )


def enter_credential(page, label, value):
    field = credential_field(page, label)
    field.wait_for(state="visible")
    # Use the actual labeled editor, not a union with rendered label text.
    if not field.evaluate("(el) => el.matches(':focus')"):
        field.click()
    expect(field).to_be_focused()
    page.keyboard.press("Control+a")
    page.keyboard.insert_text(value)

    # Flutter's semantics tree can expose an obscured password rather than
    # its real value. The exact credential is asserted on the real POST.
    accepted = field.evaluate(
        """(el, args) => el.value === args.value ||
            (args.password && el.value === '\u2022'.repeat(args.value.length))""",
        {"value": value, "password": label == "Password"},
    )
    print(f"LOGIN {label}: focused labeled editor; value accepted={accepted}", flush=True)
    require(accepted, f"{label}: labeled editor did not reflect the complete input")


def first_factor(page):
    flutter_button(page, "Show menu").click()
    flutter_button(page, "Login").click()
    # The password widget schedules its own focus on mount. Enter it first
    # after that focus actually reaches its labeled editor, then Username.
    expect(credential_field(page, "Password")).to_be_focused()
    enter_credential(page, "Password", PASSWORD)
    enter_credential(page, "Username", "admin")

    return submit_first_factor(page)


def submit_first_factor(page):
    # The same submission path is used for a fresh login and a retry in the
    # existing Flutter credentials dialog after cancellation.
    # Keep the exact same-origin POST/response assertion. On failure report
    # only booleans and status codes, never URLs, bodies or error messages.
    requests = []
    responses = []
    failures = []
    def is_login_path(request):
        return request.url.split("?", 1)[0].rstrip("/").endswith("/api/login")

    def record_request(request):
        if is_login_path(request):
            requests.append({"post": request.method == "POST",
                             "expected_url": request.url == BASE + "/api/login"})

    def record_response(response):
        if is_login_path(response.request):
            responses.append(response.status)

    def record_failure(request):
        if is_login_path(request):
            failures.append(True)

    page.on("request", record_request)
    page.on("response", record_response)
    page.on("requestfailed", record_failure)
    try:
        with page.expect_response(is_login) as pending:
            flutter_button(page, "OK").click()
        response = pending.value
    finally:
        print(f"LOGIN transport: requests={requests} responses={responses} "
              f"failed={len(failures)}", flush=True)
        page.remove_listener("request", record_request)
        page.remove_listener("response", record_response)
        page.remove_listener("requestfailed", record_failure)
    payload = response.request.post_data_json
    require(isinstance(payload, dict) and payload.get("username") == "admin"
            and payload.get("password") == PASSWORD,
            "Flutter submitted incorrect credentials (values withheld)")
    require(response.ok, f"first factor HTTP {response.status}")
    return response.json()


def assert_no_session(page):
    require(not page.evaluate("localStorage.getItem('access_token')"), "premature access token")
    require(not page.evaluate("localStorage.getItem('user_info')"), "premature user state")


def assert_session(page, context, expected_token):
    require(bool(expected_token), "missing final token")
    page.wait_for_function(
        "(token) => localStorage.getItem('access_token') === token "
        "&& JSON.parse(localStorage.getItem('user_info') || '{}').name === 'admin'",
        arg=expected_token,
    )
    envelope(context.request.post(
        BASE + "/api/server-config-v2",
        headers={"Authorization": "Bearer " + expected_token},
    ), "authenticated WebClient request")


def challenge_dialog(page, context, first):
    require(first.get("type") == "email_check" and first.get("tfa_type") == "tfa_check",
            "expected native MFA challenge")
    require(not first.get("access_token") and bool(first.get("secret")),
            "challenge included an access token or lacked a secret")
    dialog = page.locator("dialog.deskforge-mfa-dialog")
    expect(dialog).to_be_visible()
    assert_no_session(page)
    denied = context.request.post(BASE + "/api/server-config-v2",
                                  headers={"Authorization": "Bearer " + first["secret"]})
    require(denied.status == 401, "challenge authorized a protected request")
    return dialog


def submit_code(page, dialog, code):
    dialog.get_by_label("Verification code").fill(code)
    with page.expect_response(is_login) as pending:
        dialog.get_by_role("button", name="Verify", exact=True).click()
    return pending.value


def assert_rejected(page, dialog, response):
    require(not response.ok, "invalid or replayed factor was accepted")
    expect(dialog.get_by_role("alert")).to_have_text(
        "Verification failed. Try another code, or cancel and sign in again."
    )
    assert_no_session(page)


def seed_account(request):
    login = envelope(request.post(BASE + "/api/admin/login",
                                 data={"username": "admin", "password": PASSWORD}),
                     "admin fixture login")
    headers = {"api-token": login["token"]}
    envelope(request.post(BASE + "/api/admin/address_book/create", headers=headers,
                          data={"id": PEER_ID, "user_id": login["id"], "platform": "Linux",
                                "hostname": "ci-peer", "tags": []}), "guest peer fixture")
    share = envelope(request.post(BASE + "/api/admin/address_book/shareByWebClient",
                                  headers=headers, data={"id": PEER_ID, "password_type": "once",
                                  "password": base64.b64encode(b"ci-guest").decode(), "expire": 1800}),
                     "guest share fixture")
    setup = envelope(request.post(BASE + "/api/admin/user/2fa/setup", headers=headers),
                     "MFA enrollment")
    require(setup["qr"].startswith("data:image/png;base64,"), "missing enrollment QR")
    step, code = safe_step(setup["secret"], previous=True)
    enabled = envelope(request.post(BASE + "/api/admin/user/2fa/enable", headers=headers,
                                    data={"proof": setup["proof"], "code": code}), "enable MFA")
    require(len(enabled["recovery_codes"]) == 10, "missing recovery codes")
    return setup["secret"], step, enabled["recovery_codes"], share["share_token"]


def check_guest_and_wss(browser, share_token):
    with new_context(browser) as context:
        page = context.new_page()
        with page.expect_response(lambda r: r.url == BASE + "/api/shared-peer") as pending:
            page.goto(BASE + "/webclient/#/?share_token=" + share_token,
                      wait_until="domcontentloaded")
        shared = envelope(pending.value, "guest share resolution")
        require(shared["peer"]["info"]["id"] == PEER_ID, "wrong shared peer")
        page.wait_for_function("(id) => localStorage.getItem('remote-id') === id "
                               "&& !!JSON.parse(localStorage.getItem('peers') || '{}')[id]",
                               arg=PEER_ID)
        assert_no_session(page)
        expect(page.locator("dialog.deskforge-mfa-dialog")).to_have_count(0)
        # Exercise real TLS and both same-origin WebSocket upgrade paths to
        # the Rust services. This is not a remote-desktop session.
        for endpoint in ("id", "relay"):
            opened = page.evaluate("""endpoint => new Promise(resolve => {
                const ws = new WebSocket(location.origin.replace(/^https:/, 'wss:') + '/ws/' + endpoint);
                const timer = setTimeout(() => { ws.close(); resolve(false); }, 10000);
                ws.onopen = () => { clearTimeout(timer); ws.close(); resolve(true); };
                ws.onerror = () => { clearTimeout(timer); resolve(false); };
            })""", endpoint)
            require(opened, f"WSS upgrade failed: {endpoint}")
    print("PASS guest sharing without login and WSS upgrades", flush=True)


def main():
    with sync_playwright() as playwright, playwright.chromium.launch(
        args=["--ignore-certificate-errors-spki-list=" + CERT_SPKI]
    ) as browser:
        original = probe_menu(browser)
        alternate = probe_menu(browser, semantic=True)
        print(f"MENU COMPARISON forced={original} semantic={alternate}", flush=True)
        require(original, "original menu click failed; see MENU COMPARISON above")
        with new_context(browser) as context:
            page = open_client(context)
            first = first_factor(page)
            require(first.get("type") == "access_token", "normal login unexpectedly challenged")
            assert_session(page, context, first["access_token"])
            expect(page.locator("dialog.deskforge-mfa-dialog")).to_have_count(0)
            secret, consumed, recovery, share_token = seed_account(context.request)
            denied = context.request.post(BASE + "/api/server-config-v2",
                                          headers={"Authorization": "Bearer " + first["access_token"]})
            require(denied.status == 401, "enrollment did not revoke the previous session")
        print("PASS normal Flutter login and enrollment session revocation", flush=True)

        with new_context(browser) as context:
            page = open_client(context)
            dialog = challenge_dialog(page, context, first_factor(page))
            dialog.get_by_role("button", name="Cancel", exact=True).click()
            expect(dialog).to_have_count(0)
            assert_no_session(page)
            # The adapter returns a cancellation error to Flutter. Its
            # credential dialog stays open; wait for its submit control to
            # become enabled before retrying the existing credentials.
            retry = flutter_button(page, "OK")
            expect(retry).to_be_visible()
            expect(retry).to_be_enabled()
            assert_no_session(page)
            print("PASS MFA cancellation returned to credential dialog", flush=True)
            dialog = challenge_dialog(page, context, submit_first_factor(page))
            current = int(time.time() // 30)
            forbidden = {totp(secret, n) for n in range(current - 2, current + 3)}
            wrong = next(f"{i:06d}" for i in range(10) if f"{i:06d}" not in forbidden)
            assert_rejected(page, dialog, submit_code(page, dialog, wrong))
            result = submit_code(page, dialog, recovery[0])
            require(result.ok, f"recovery login HTTP {result.status}")
            token = result.json().get("access_token")
            expect(dialog).to_have_count(0)
            assert_session(page, context, token)
            page.reload(wait_until="domcontentloaded")
            enable_accessibility(page)
            assert_session(page, context, token)
        print("PASS MFA cancellation/retry, invalid code, recovery and reload", flush=True)

        with new_context(browser) as context:
            page = open_client(context)
            dialog = challenge_dialog(page, context, first_factor(page))
            assert_rejected(page, dialog, submit_code(page, dialog, recovery[0]))
            _, code = safe_step(secret, consumed=consumed)
            result = submit_code(page, dialog, code)
            require(result.ok, f"TOTP login HTTP {result.status}")
            expect(dialog).to_have_count(0)
            assert_session(page, context, result.json().get("access_token"))
        print("PASS recovery replay rejection and fresh TOTP login", flush=True)

        check_guest_and_wss(browser, share_token)


if __name__ == "__main__":
    main()
