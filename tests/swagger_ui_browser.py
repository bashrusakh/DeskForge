"""Exercise the packaged Swagger UI with both real DeskForge API documents."""
import os

from playwright.sync_api import expect, sync_playwright


BASE = os.environ["DESKFORGE_TEST_URL"].rstrip("/")


def verify(browser, prefix, operation, method, scheme, header, value):
    page = browser.new_page()
    external = []
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))

    def route_request(route):
        url = route.request.url
        if not url.startswith(BASE + "/"):
            external.append(url)
            route.abort()
        elif url == BASE + "/api" + operation:
            route.fulfill(json={"code": 0})
        else:
            route.continue_()

    page.route("**/*", route_request)
    try:
        page.goto(BASE + prefix + "/index.html")
        page.wait_for_function("window.ui && (window.ui.specSelectors.specJson().get('openapi') || '').startsWith('3.0')")
        # Swagger UI virtualizes operation lists with >=150 items; filter
        # through the real UI before locating an operation outside the viewport.
        assert page.evaluate("([path, method]) => window.ui.specSelectors.specJson().hasIn(['paths', path, method])", [operation, method])
        page.get_by_placeholder("Filter by tag or path").fill(operation)
        # The upstream input debounces changes by 250ms. Wait for the
        # filter to reach the layout store before interacting with the DOM.
        page.wait_for_function("(path) => window.ui.layoutSelectors.currentFilter() === path", arg=operation)
        block = page.locator(f".opblock-{method}").filter(
            has=page.locator(f'.opblock-summary-path[data-path="{operation}"]')
        )
        expect(block).to_have_count(1)
        page.evaluate("([scheme, value]) => window.ui.preauthorizeApiKey(scheme, value)", [scheme, value])
        summary = block.locator(".opblock-summary-control")
        expect(summary).to_have_attribute("aria-expanded", "false")
        summary.click()
        expect(summary).to_have_attribute("aria-expanded", "true")
        block.get_by_role("button", name="Try it out").click()
        with page.expect_request(lambda request: request.url == BASE + "/api" + operation) as request:
            block.get_by_role("button", name="Execute", exact=True).click()
        assert request.value.method == method.upper(), request.value.method
        assert request.value.headers.get(header) == value, request.value.headers
        expect(block.locator(".live-responses-table")).to_be_visible()
        assert not external, external
        assert not errors, errors
        print(f"PASS Swagger UI {prefix}: rendered, authenticated same-origin request, no external traffic")
    finally:
        page.close()


with sync_playwright() as playwright:
    channel = os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL")
    browser = playwright.chromium.launch(channel=channel or None)
    try:
        verify(browser, "/swagger", "/currentUser", "post", "BearerAuth", "authorization", "Bearer test-token")
        verify(browser, "/admin/swagger", "/admin/config/all", "get", "token", "api-token", "test-token")
    finally:
        browser.close()
