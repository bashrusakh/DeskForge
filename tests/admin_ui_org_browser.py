"""Organization portal browser acceptance scenarios (mock API only).

Covers the U6 design actor matrix, auth landing/deep links, context gates,
switcher/query policy, tags, OrgUsers, OrgLicense, OrgAudit, OrgDevices,
OrgDeviceGroups, responsive layouts and keyboard/localization checks against
the compiled head admin-ui bundle served at /admin/. No live server access.
"""
import copy
import json
import os
import re
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright

from admin_ui_fixtures import (
    LOCALE_FILES,
    LOCALE_TAGS,
    ORG_DEFAULT_ID,
    ORG_DISABLED_ID,
    ORG_SECONDARY_ID,
    ORG_TEST_TOKEN,
    OrgMockAPI,
    org_management_organizations_fixture,
    product_fixture,
)


BASE = os.environ["DESKFORGE_TEST_URL"].rstrip("/")
CATALOG_DIR = Path(__file__).resolve().parents[1] / "admin-ui/src/utils/i18n"
CATALOGS = {
    lang: json.loads((CATALOG_DIR / filename).read_text(encoding="utf-8"))
    for lang, filename in LOCALE_FILES.items()
}
DEFAULT_TIMEOUT = 20000


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def t(lang, key, params=None, num=None):
    entry = CATALOGS[lang].get(key)
    if not entry:
        return key
    if lang == "ru" and isinstance(num, (int, float)) and "Few" in entry and "Many" in entry:
        form = "Few" if num % 10 in (2, 3, 4) and num % 100 not in (12, 13, 14) else (
            "One" if num % 10 == 1 and num % 100 != 11 else "Many")
        text = entry.get(form) or entry.get("One")
    else:
        text = entry.get("Other") if isinstance(num, (int, float)) and num > 1 and entry.get("Other") else entry.get("One")
    if not isinstance(text, str):
        return key
    for name, value in (params or {}).items():
        text = text.replace("{" + str(name) + "}", str(value))
    return text


def save_shot(page, name, full_page=True):
    raw = os.environ.get("DESKFORGE_VISUAL_OUTPUT")
    if not raw:
        return
    directory = Path(raw) / "org-browser"
    directory.mkdir(parents=True, exist_ok=True)
    page.screenshot(path=str(directory / (name + ".png")), full_page=full_page, animations="disabled")


@contextmanager
def org_page(browser, state, *, viewport=(1280, 900), lang="en", theme="light", token=ORG_TEST_TOKEN,
             extra_init=""):
    context = browser.new_context(
        locale=LOCALE_TAGS[lang], viewport={"width": viewport[0], "height": viewport[1]},
        color_scheme=theme, timezone_id="UTC",
    )
    context.set_default_timeout(DEFAULT_TIMEOUT)
    expect.set_options(timeout=DEFAULT_TIMEOUT)
    context.route("**/api/admin/**", state)
    script = (
        f"localStorage.setItem('lang', {json.dumps(lang)});"
        f"localStorage.setItem('theme-mode', {json.dumps(theme)});"
        f"localStorage.setItem('display-timezone', 'UTC');"
    )
    if token:
        script += f"localStorage.setItem('access_token', {json.dumps(token)});"
    script += extra_init
    context.add_init_script(script)
    page = context.new_page()
    pageerrors = []
    page.on("pageerror", lambda error: pageerrors.append(str(error)))
    try:
        yield page, pageerrors
    finally:
        context.close()


def hash_route(page):
    raw = page.evaluate("() => location.hash.replace(/^#/, '')")
    parts = urlsplit(raw)
    query = {key: values[-1] for key, values in parse_qs(parts.query, keep_blank_values=True).items()}
    return parts.path, query, raw


def goto(page, route):
    page.goto(BASE + "/admin/#" + route, wait_until="domcontentloaded")


def spa(page, route):
    page.evaluate("route => { location.hash = '#' + route }", route)


def wait_path(page, path, query=None):
    def matches():
        current_path, current_query, _ = hash_route(page)
        if current_path != path:
            return False
        if query is not None:
            for key, value in query.items():
                if current_query.get(key) != str(value):
                    return False
        return True

    for _ in range(200):
        if matches():
            return
        page.wait_for_timeout(25)
    current_path, current_query, raw = hash_route(page)
    raise AssertionError(f"expected route {path} {query}, got {current_path} {current_query} ({raw})")


def current_query(page):
    return hash_route(page)[1]


def form_item(scope, label):
    items = scope.locator(".el-form-item")
    # Dialogs and edit pages render a loading state before their form exists.
    for _ in range(DEFAULT_TIMEOUT // 20):
        for index in range(items.count()):
            item = items.nth(index)
            label_locator = item.locator(".el-form-item__label").first
            if label_locator.count() == 0:
                continue
            if " ".join(label_locator.inner_text().split()) == label:
                return item
        scope.page.wait_for_timeout(20)
    raise AssertionError(f"form item {label!r} not found")


def fill_field(scope, label, value):
    item = form_item(scope, label)
    field = item.locator("input, textarea").first
    field.fill(value)
    return field


def _wait_and_click_option(page, target, label, option_text):
    for _ in range(100):
        if target.count() > 0 and target.first.is_visible():
            target.first.click()
            return
        page.wait_for_timeout(20)
    options = page.locator(".el-select-dropdown__item:visible")
    visible_texts = [" ".join(options.nth(i).inner_text().split()) for i in range(options.count())]
    raise AssertionError(f"{label} option {option_text!r} not found in {visible_texts}")


def choose_select(page, scope, label, option_text, *, contains=False):
    item = form_item(scope, label) if label is not None else scope
    wrapper = item.locator(".el-select__wrapper").first
    wrapper.click()
    options = page.locator(".el-select-dropdown__item:visible")
    if contains:
        target = options.filter(has_text=option_text)
    else:
        target = options.filter(has_text=re.compile(r"^\s*" + re.escape(option_text) + r"\s*$"))
    _wait_and_click_option(page, target, label, option_text)


def choose_org(page, option_text, *, contains=True):
    page.locator(".app-header .org-switcher .el-select__wrapper").click()
    options = page.locator(".el-select-dropdown__item:visible")
    if "#" in option_text:
        name, ident = option_text.rsplit("#", 1)
        target = options.filter(has_text=name.strip()).filter(
            has=page.locator(".org-option__id", has_text="#" + ident.strip()))
    else:
        target = options.filter(has_text=option_text)
    _wait_and_click_option(page, target, "organization", option_text)


def user_form(page):
    form = page.locator(".org-user-form")
    expect(form).to_be_visible()
    return form


def table_rows(scope):
    return scope.locator(".el-table__body-wrapper tbody tr")


def row_with(scope, text):
    row = table_rows(scope).filter(has_text=text).first
    expect(row).to_be_visible()
    return row


def click_row_action(page, row, label):
    direct = row.locator(".row-actions > .el-button")
    for index in range(direct.count()):
        button = direct.nth(index)
        if " ".join(button.inner_text().split()) == label:
            button.click()
            return
    # Element Plus keeps a teleported row-actions menu visible while its leave
    # transition runs. Wait for any earlier menu to finish so the next action's
    # locator cannot latch onto a stale item with the same label as it hides.
    expect(page.locator(".row-actions-menu:visible")).to_have_count(0)
    trigger = row.locator(".row-actions__trigger")
    expect(trigger).to_be_visible()
    exact_label = re.compile(r"^\s*" + re.escape(label) + r"\s*$")
    for _ in range(2):
        expect(trigger).to_be_enabled()
        trigger.click()
        items = page.locator(
            ".row-actions-menu:visible .el-dropdown-menu__item:not(.el-dropdown-menu__item--divided)"
        ).filter(has_text=exact_label)
        for _ in range(100):
            if items.count() > 0 and items.first.is_visible():
                items.first.click()
                return
            page.wait_for_timeout(20)
    menu_items = page.locator(
        ".row-actions-menu:visible .el-dropdown-menu__item:not(.el-dropdown-menu__item--divided)")
    labels = [" ".join(menu_items.nth(i).inner_text().split()) for i in range(menu_items.count())]
    raise AssertionError(f"row action {label!r} not found in {labels}")


def row_actions_menu_labels(page, row):
    trigger = row.locator(".row-actions__trigger")
    if trigger.count() == 0 or not trigger.is_visible():
        return []
    trigger.click()
    menu = page.locator(".row-actions-menu:visible")
    expect(menu).to_be_visible()
    items = menu.locator(".el-dropdown-menu__item:not(.el-dropdown-menu__item--divided)")
    labels = [" ".join(items.nth(i).inner_text().split()) for i in range(items.count())]
    trigger.click()
    expect(menu).to_have_count(0)
    return labels


def dialog_locator(page, title=None):
    dialog = page.locator(".el-dialog.app-dialog:visible")
    expect(dialog).to_be_visible()
    if title is not None:
        expect(dialog.locator(".el-dialog__title")).to_have_text(title)
    return dialog


def confirm_message_box(page, *, message=None, confirm=None, cancel=None):
    box = page.locator(".el-message-box:visible")
    expect(box).to_be_visible()
    if message is not None:
        expect(box).to_contain_text(message)
    if confirm is not None:
        expect(box.locator(".el-message-box__btns .el-button").last).to_have_text(confirm)
    if cancel is not None:
        expect(box.locator(".el-message-box__btns .el-button").first).to_have_text(cancel)
    return box


def toast(page, kind, text):
    locator = page.locator(f".el-message--{kind}:visible").filter(has_text=text).last
    expect(locator).to_be_visible()
    return locator


def wait_until(page, predicate, message, attempts=200):
    for _ in range(attempts):
        value = predicate()
        if value:
            return value
        page.wait_for_timeout(20)
    raise AssertionError(message)


def tag_texts(page):
    return page.locator(".tag").evaluate_all(
        "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")


def check_no_overflow(page):
    return page.evaluate("""() => {
        const root = document.documentElement
        const main = document.querySelector('.app-main')
        return {
            page: root.scrollWidth - root.clientWidth,
            main: main ? main.scrollWidth - main.clientWidth : 0,
        }
    }""")


def wait_org_home(page, name=None):
    home = page.locator(".org-home")
    expect(home).to_be_visible()
    if name is not None:
        expect(home.locator(".page-header h1")).to_have_text(name)
    return home


def menu_top_entries(page):
    return page.evaluate("""() => Array.from(document.querySelectorAll('.app-left .menus > li')).map(el => ({
        group: el.dataset.menuGroup || '',
        route: el.dataset.menuRoute || '',
        text: (el.innerText || '').replace(/\\s+/g, ' ').trim(),
    }))""")


def all_row_action_labels(page, row):
    labels = []
    direct = row.locator(".row-actions > .el-button")
    for index in range(direct.count()):
        labels.append(" ".join(direct.nth(index).inner_text().split()))
    trigger = row.locator(".row-actions__trigger")
    if trigger.count() and trigger.is_visible():
        expect(page.locator(".row-actions-menu:visible")).to_have_count(0)
        trigger.click()
        menu = page.locator(".row-actions-menu:visible")
        expect(menu).to_be_visible()
        items = menu.locator(".el-dropdown-menu__item:not(.el-dropdown-menu__item--divided)")
        for index in range(items.count()):
            labels.append(" ".join(items.nth(index).inner_text().split()))
        trigger.click()
        expect(menu).to_have_count(0)
    return labels


def select_option_labels(page, wrapper_locator):
    expect(page.locator(".el-select-dropdown:visible")).to_have_count(0)
    options = page.locator(".el-select-dropdown__item:visible")
    for _ in range(60):
        wrapper_locator.click()
        for _ in range(30):
            if options.count() > 0:
                labels = [" ".join(options.nth(i).inner_text().split())
                          for i in range(options.count())]
                page.keyboard.press("Escape")
                expect(page.locator(".el-select-dropdown:visible")).to_have_count(0)
                return labels
            page.wait_for_timeout(20)
    raise AssertionError("select dropdown options did not open")


def assert_org_principal_requests(state, label):
    org_requests = [req for req in state.requests if req["path"].startswith("org/")]
    require(all("org_id" not in req["query"] for req in org_requests),
            f"{label} sent org_id on an organization request")
    management = [req for req in state.requests if req["path"].startswith("organization/")]
    require(not management, f"{label} called global organization management APIs: {management[:2]}")


# --- actor matrix ----------------------------------------------------------


def verify_org_admin_actor(browser):
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/")
        wait_path(page, "/org")
        home = wait_org_home(page, "Acme Health")
        # Keep subsequent route changes inside the same SPA document.
        expect(page.locator(".header-title")).to_contain_text(t("en", "Organization"))
        expect(page.locator(".org-badge")).to_contain_text("Acme Health")
        expect(page.locator(".org-switcher")).to_have_count(0)
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_be_visible()
        menu_routes = page.locator(".app-left [data-menu-route]").evaluate_all(
            "els => els.map(el => el.dataset.menuRoute)")
        org_menu = [name for name in menu_routes if name in (
            "OrgHome", "OrgUsers", "OrgUsers", "OrgUserAdd", "OrgUserEdit",
            "OrgDevices", "OrgDeviceGroups", "OrgAudit", "OrgLicense")]
        require(org_menu == ["OrgHome", "OrgUsers", "OrgDevices", "OrgDeviceGroups",
                             "OrgAudit", "OrgLicense"],
                f"org menu section order changed: {org_menu} / all={menu_routes}")
        require("DashboardHome" not in menu_routes and "UserList" not in menu_routes,
                f"org_admin received global menu routes: {menu_routes}")
        require(not state.requests_for("organization/list"),
                "org_admin must never call /admin/organization/list")
        expect(home.locator(".org-stat-value")).to_have_text(["5", "4", "1", "3", "3", "3"])
        expect(home).to_contain_text("4 / 5")
        expect(home).to_contain_text(t("en", "LicenseStateValid"))
        expect(home.locator(".org-quick-link")).to_have_count(3)
        save_shot(page, "org-admin-home-1280x900-en-light")

        # The primary Add member action targets the Add member route without org_id.
        add_member = home.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgHomeAddMember"), exact=True)
        expect(add_member).to_be_visible()
        add_href = add_member.get_attribute("href") or ""
        require("/org/users/add" in add_href and "org_id" not in add_href,
                f"org_admin Home Add member target changed: {add_href}")
        add_member.click()
        wait_path(page, "/org/users/add")
        expect(page.locator(".org-user-form")).to_be_visible()

        # Every org request belongs to the own org and omits org_id.
        spa(page, "/org/users?org_id=99")
        wait_path(page, "/org/users")
        rows = table_rows(page.locator(".org-users"))
        expect(rows).to_have_count(5)
        require(all("org_id" not in req["query"] for req in state.requests if req["path"].startswith("org/")),
                "org_admin sent org_id on an organization request")
        state.assert_query_policy()

        # Org routes are accessible, including deep links without query.
        spa(page, "/org/audit?tab=server")
        expect(page.locator(".org-audit")).to_be_visible()
        expect(page.locator(".org-audit [role='tab'][aria-selected='true']")).to_contain_text(
            t("en", "OrgAuditTabServer"))
        spa(page, "/org/device-groups")
        expect(page.locator(".org-device-groups")).to_be_visible()

        # Org mutation invalidates home dashboard/license caches: home refetches.
        spa(page, "/org/users")
        before = len(state.requests_for("org/dashboard"))
        row = row_with(page.locator(".org-users"), "carol")
        click_row_action(page, row, "Disable")
        box = confirm_message_box(page, message="carol", confirm="Disable", cancel="Cancel")
        box.locator(".el-message-box__btns .el-button").last.click()
        expect(table_rows(page.locator(".org-users")).filter(has_text="carol")).to_contain_text(
            t("en", "AccountBlocked"))
        spa(page, "/org")
        wait_org_home(page, "Acme Health")
        for _ in range(100):
            if len(state.requests_for("org/dashboard")) > before:
                break
            page.wait_for_timeout(20)
        require(len(state.requests_for("org/dashboard")) > before,
                "OrgHome did not refetch dashboard after an org user mutation")
        expect(page.locator(".org-stat-value")).to_have_text(["5", "3", "2", "3", "3", "3"])
        state.assert_query_policy()
        require(not errors, f"org_admin pageerror: {errors}")

    # U-B1: the permission-driven Add member action requires both
    # org.users.create and the OrgUserAdd route projection; without the route
    # it is omitted while the granted OrgUsers quick link stays reachable.
    state = OrgMockAPI("org_admin")
    state.principal["route_names"] = [
        name for name in state.principal["route_names"] if name != "OrgUserAdd"]
    with org_page(browser, state) as (page, errors):
        goto(page, "/org")
        home = wait_org_home(page, "Acme Health")
        expect(home.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgHomeAddMember"), exact=True)).to_have_count(0)
        users_link = home.locator(".org-quick-link").filter(has_text=t("en", "OrgHomeLinkUsers"))
        expect(users_link).to_be_visible()
        users_link.click()
        wait_path(page, "/org/users")
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        require(not errors, f"org_admin add-member projection pageerror: {errors}")
    print("PASS org_admin actor: OrgHome landing, org menu, badge, no switcher/global, no org_id, deep links, cache invalidation", flush=True)


def verify_org_member_actor(browser):
    state = OrgMockAPI("org_member")
    with org_page(browser, state) as (page, errors):
        goto(page, "/dashboard")
        wait_path(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_have_count(0)
        expect(page.locator(".org-badge")).to_have_count(0)
        expect(page.locator(".org-switcher")).to_have_count(0)
        goto(page, "/org/users")
        expect(page.locator(".not-found-page")).to_be_visible()
        require(not [req for req in state.requests if req["path"].startswith("org/")],
                "org_member called organization endpoints")
        require(not state.requests_for("org/current"),
                "org_member called /admin/org/current")
        require(not state.requests_for("organization/list"),
                "org_member called organization list")
        state.assert_query_policy()
        require(not errors, f"org_member pageerror: {errors}")
    print("PASS org_member actor: MyInfo landing, personal menu only, org route 404, no org APIs", flush=True)


def verify_operator_auditor_and_flag_off(browser):
    for actor in ("operator", "auditor"):
        state = OrgMockAPI(actor)
        with org_page(browser, state) as (page, errors):
            goto(page, "/dashboard")
            wait_path(page, "/dashboard")
            expect(page.locator(".dashboard")).to_be_visible()
            expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_have_count(0)
            expect(page.locator(".org-switcher")).to_have_count(0)
            expect(page.locator(".org-badge")).to_have_count(0)
            goto(page, "/org/users")
            expect(page.locator(".not-found-page")).to_be_visible()
            require(not [req for req in state.requests if req["path"].startswith("org/")],
                    f"{actor} called organization endpoints")
            state.assert_query_policy()
            require(not errors, f"{actor} pageerror: {errors}")
    state = OrgMockAPI("flag_off_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/dashboard")
        wait_path(page, "/dashboard")
        expect(page.locator(".dashboard")).to_be_visible()
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_have_count(0)
        expect(page.locator(".org-switcher")).to_have_count(0)
        expect(page.locator(".org-badge")).to_have_count(0)
        goto(page, "/org")
        expect(page.locator(".not-found-page")).to_be_visible()
        require(not [req for req in state.requests if req["path"].startswith("org/")
                     or req["path"] == "organization/list"],
                "flag-off legacy actor called organization endpoints")
        state.assert_query_policy()
        require(not errors, f"flag-off admin pageerror: {errors}")
    print("PASS operator/auditor/flag-off: unchanged dashboard landing, no org menu/switcher/routes/APIs", flush=True)


def verify_flag_off_self_service_tag_close(browser):
    state = OrgMockAPI("flag_off_self_service")
    with org_page(browser, state) as (page, errors):
        goto(page, "/my/info")
        wait_path(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        wait_until(page, lambda: t("en", "AccountInfo") in tag_texts(page),
                   f"flag-off self-service tag missing: {tag_texts(page)}")
        page.locator(".tag").filter(has_text=t("en", "AccountInfo")).locator(".el-tag__close").click()
        wait_path(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        wait_until(page, lambda: t("en", "AccountInfo") in tag_texts(page),
                   f"closing only AccountInfo tag hid the current route tag: {tag_texts(page)}")
        expect(page.locator(".header-tags")).to_be_visible()
        require(page.locator(".not-found-page").count() == 0,
                "closing the last flag-off self-service tag landed on 404")

        spa(page, "/my/tags")
        wait_path(page, "/my/tags")
        wait_until(page, lambda: t("en", "MyTags") in tag_texts(page),
                   f"personal tag missing: {tag_texts(page)}")
        page.locator(".tag").filter(has_text=t("en", "MyTags")).locator(".el-tag__close").click()
        wait_path(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        require(page.locator(".not-found-page").count() == 0,
                "closing the active flag-off self-service tag landed on 404")
        require(not state.requests_for("organization/list"),
                "flag-off self-service called organization list")
        require(not [req for req in state.requests if req["path"].startswith("org/")],
                "flag-off self-service called organization endpoints")
        state.assert_query_policy()
        require(not errors, f"flag-off self-service tags pageerror: {errors}")
    print("PASS flag-off self-service tag close: accessible MyInfo fallback instead of 404", flush=True)


def verify_tag_close_current_route(browser):
    # Closing only the current route's tag must keep the tag strip consistent with the rendered route.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org")
        home = wait_org_home(page, "Acme Health")
        wait_until(page, lambda: tag_texts(page) == [t("en", "OrgHome")],
                   f"org_admin single OrgHome tag missing: {tag_texts(page)}")
        page.locator(".header-tags .tag").filter(has_text=t("en", "OrgHome")).locator(
            ".el-tag__close").click()
        wait_path(page, "/org")
        expect(home).to_be_visible()
        expect(page.locator(".header-tags")).to_be_visible()
        wait_until(page, lambda: page.locator(".header-tags .tag").filter(
            has_text=t("en", "OrgHome")).is_visible(),
            f"closing only OrgHome tag hid the current tag: {tag_texts(page)}")
        require(tag_texts(page) == [t("en", "OrgHome")],
                f"closing only OrgHome tag changed tag strip: {tag_texts(page)}")
        require(page.locator(".not-found-page").count() == 0,
                "closing only OrgHome tag landed on 404")
        state.assert_query_policy()
        require(not errors, f"org_admin current-route tag close pageerror: {errors}")

    # Closing the only tag from a different route still navigates to the safe landing route and tags it.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users")
        expect(page.locator(".org-users")).to_be_visible()
        wait_until(page, lambda: tag_texts(page) == [t("en", "OrgUsers")],
                   f"org_admin single OrgUsers tag missing: {tag_texts(page)}")
        page.locator(".header-tags .tag").filter(has_text=t("en", "OrgUsers")).locator(
            ".el-tag__close").click()
        wait_path(page, "/org")
        wait_org_home(page, "Acme Health")
        wait_until(page, lambda: tag_texts(page) == [t("en", "OrgHome")],
                   f"last-tag close did not add the landing tag: {tag_texts(page)}")
        expect(page.locator(".header-tags")).to_be_visible()
        require(page.locator(".not-found-page").count() == 0,
                "last-tag close from another route landed on 404")
        state.assert_query_policy()
        require(not errors, f"org_admin last-tag close pageerror: {errors}")

    # Closing a non-active tag keeps the current route, active tag and query context intact.
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?org_id=2")
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        spa(page, "/org/devices?org_id=2")
        expect(page.locator(".org-devices")).to_be_visible()
        wait_until(page, lambda: t("en", "OrgUsers") in tag_texts(page) and
                   t("en", "OrgDevices") in tag_texts(page),
                   f"global admin tags missing before close: {tag_texts(page)}")
        page.locator(".header-tags .tag").filter(has_text=t("en", "OrgUsers")).locator(
            ".el-tag__close").click()
        wait_path(page, "/org/devices", {"org_id": "2"})
        wait_until(page, lambda: t("en", "OrgUsers") not in tag_texts(page),
                   f"closed non-active tag remained: {tag_texts(page)}")
        require(t("en", "OrgDevices") in tag_texts(page),
                f"closing non-active tag changed active tag: {tag_texts(page)}")
        state.assert_query_policy()
        require(not errors, f"global admin non-active tag close pageerror: {errors}")
    print("PASS tag close: only OrgHome stays on /org, last tag from another route lands+safe tag, non-active close keeps context", flush=True)


def verify_global_admin_switcher_and_gates(browser):
    state = OrgMockAPI("global_admin", organization_page_cap=2)
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?org_id=2")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        expect(page.locator(".app-header .org-switcher")).to_be_visible()
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_be_visible()
        expect(page.locator(".app-left [data-menu-route='DashboardHome']")).to_be_visible()
        expect(page.locator(".app-header .org-switcher")).to_contain_text("Acme Health #2")
        org_lists = state.requests_for("organization/list", "GET")
        require([req["query"].get("page") for req in org_lists[:3]] == ["1", "2", "3"],
                f"switcher did not load all organization pages: {[r['query'] for r in org_lists]}")
        require(all(req["query"].get("page_size") == "10000" for req in org_lists),
                "switcher did not request page_size=10000")
        require(all("org_id" not in req["query"] for req in org_lists),
                "organization list carried org_id")
        org_requests = [req for req in state.requests if req["path"].startswith("org/")]
        require(org_requests and all(req["query"].get("org_id") == "2" for req in org_requests),
                f"global admin org request missing org_id=2: {org_requests[:3]}")
        state.assert_query_policy()
        save_shot(page, "global-admin-org-users-1280x900-en-light")

        # Switcher options include all pages, duplicate names with #id and no disabled org.
        page.locator(".app-header .org-switcher .el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        options = page.locator(".el-select-dropdown__item:visible")
        option_texts = [" ".join(options.nth(i).inner_text().split()) for i in range(options.count())]
        require(any("Acme Health" in text and "#2" in text for text in option_texts), option_texts)
        require(any("Acme Health" in text and "#4" in text for text in option_texts), option_texts)
        require(any("Beta Operations" in text and "#3" in text for text in option_texts), option_texts)
        require(any("Gamma Labs" in text and "#6" in text for text in option_texts), option_texts)
        require(not any("Disabled Clinic" in text for text in option_texts), option_texts)
        page.keyboard.press("Escape")

        # Load OrgHome for org 2 first so the switch proves cache clearing/remount.
        spa(page, "/org?org_id=2")
        wait_org_home(page, "Acme Health")
        expect(page.locator(".org-stat-value")).to_have_text(["5", "4", "1", "3", "3", "3"])
        add_link = page.locator(".org-home .page-header").get_by_role(
            "link", name=t("en", "OrgHomeAddMember"), exact=True)
        expect(add_link).to_be_visible()
        add_href = add_link.get_attribute("href") or ""
        require("/org/users/add" in add_href and "org_id=2" in add_href,
                f"global admin Home Add member lost org_id: {add_href}")
        page.locator(".org-home").evaluate("el => { el.__orgMarker = 'org2-initial' }")
        # Switching always lands on OrgHome for the selected org and clears caches/tags.
        choose_org(page, "Beta Operations")
        wait_path(page, "/org", {"org_id": "3"})
        home = wait_org_home(page, "Beta Operations")
        require(home.evaluate("el => el.__orgMarker") is None, "org view was not remounted on org switch")
        require(not page.locator(".org-users").count(), "previous org view remained mounted")
        dashboard3 = [req for req in state.requests_for("org/dashboard", "GET")
                      if req["query"].get("org_id") == "3"]
        require(dashboard3, "dashboard did not refresh with org_id=3 after switch")
        wait_until(page,
                   lambda: t("en", "OrgUsers") not in tag_texts(page) and
                   tag_texts(page) == [t("en", "OrgHome")],
                   f"org tags did not clear on switch: {tag_texts(page)}")
        page.locator(".org-home").evaluate("el => { el.__orgMarker = 'org3' }")

        # Switching back re-fetches org 2 from fresh cache and remounts again.
        choose_org(page, "Acme Health #2")
        wait_path(page, "/org", {"org_id": "2"})
        wait_org_home(page, "Acme Health")
        require(page.locator(".org-home").evaluate("el => el.__orgMarker") is None,
                "org view was reused after switching back")
        dashboard2 = [req for req in state.requests_for("org/dashboard", "GET")
                      if req["query"].get("org_id") == "2"]
        for _ in range(100):
            dashboard2 = [req for req in state.requests_for("org/dashboard", "GET")
                          if req["query"].get("org_id") == "2"]
            if len(dashboard2) >= 2:
                break
            page.wait_for_timeout(20)
        require(len(dashboard2) >= 2, f"org cache was not cleared on switch back: {state.requests_for('org/dashboard')}")

        # Tag click/close and menu navigation preserve org_id; global routes drop it.
        spa(page, "/org/users?org_id=2")
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        spa(page, "/org/devices?org_id=2")
        expect(page.locator(".org-devices")).to_be_visible()
        wait_until(page, lambda: t("en", "OrgUsers") in tag_texts(page) and
                   t("en", "OrgDevices") in tag_texts(page),
                   f"org tags missing for visited routes: {tag_texts(page)}")
        page.locator(".tag").filter(has_text=t("en", "OrgUsers")).click()
        wait_path(page, "/org/users", {"org_id": "2"})
        page.locator(".app-left [data-menu-route='OrgDevices']").click()
        wait_path(page, "/org/devices", {"org_id": "2"})
        page.locator(".app-left [data-menu-route='DashboardHome']").click()
        wait_path(page, "/dashboard")
        expect(page.locator(".dashboard")).to_be_visible()
        require("org_id" not in current_query(page), "global route kept org_id")
        wait_until(page, lambda: bool(state.requests_for("dashboard/stats")),
                   "global dashboard did not load")
        spa(page, "/dashboard?org_id=2")
        wait_path(page, "/dashboard")
        require("org_id" not in current_query(page), "global route query was not stripped")
        expect(page.locator(".dashboard")).to_be_visible()
        require(all("org_id" not in req["query"] for req in state.requests_for("dashboard/stats")),
                "global dashboard request carried org_id")

        # Selection/invalid/disabled/unknown gates never call org data APIs or logout.
        before_org = len([req for req in state.requests if req["path"].startswith("org/")])
        spa(page, "/org/users")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "select")
        expect(gate).to_contain_text(t("en", "OrgContextSelectTitle"))
        expect(page.locator(".app-header .org-switcher")).to_be_visible()
        expect(page.locator(".org-context-state .org-switcher")).to_have_count(0)
        expect(page.locator(".org-context-control")).to_have_count(1)
        expect(page.locator(".org-switcher")).to_have_count(1)
        switcher_ids = page.locator(".org-context-control [id]").evaluate_all(
            "els => els.map(el => el.id)")
        require(len(switcher_ids) == len(set(switcher_ids)) and len(switcher_ids) > 0,
                f"org switcher DOM ids are not unique: {switcher_ids}")
        switcher_label = page.locator(".app-header .org-switcher__label")
        expect(switcher_label).to_have_count(1)
        label_target = switcher_label.get_attribute("for")
        require(label_target in switcher_ids,
                f"org switcher label is not associated: {label_target} / {switcher_ids}")
        require(len([req for req in state.requests if req["path"].startswith("org/")]) == before_org,
                "select gate called org data endpoints")
        spa(page, "/org/users?org_id=abc")
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t("en", "OrgContextInvalidTitle"))
        spa(page, f"/org/users?org_id={ORG_DISABLED_ID}")
        expect(gate).to_have_attribute("data-state", "invalid")
        spa(page, "/org/users?org_id=99")
        expect(gate).to_have_attribute("data-state", "invalid")
        require(len([req for req in state.requests if req["path"].startswith("org/")]) == before_org,
                "invalid gate called org data endpoints")
        require(not state.requests_for("logout"), "gate signed out unexpectedly")
        expect(page.locator(".login-card")).to_have_count(0)

        # Forbidden org context stays local and never redirects to login/logout.
        state.fail["org/current"] = (403, "NoAccess")
        spa(page, "/org/users?org_id=2")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenTitle"))
        wait_path(page, "/org/users", {"org_id": "2"})
        require(not state.requests_for("logout"), "forbidden org gate triggered logout")
        require(page.evaluate("localStorage.getItem('access_token')") == ORG_TEST_TOKEN,
                "forbidden org gate dropped the session token")
        expect(page.locator(".login-card")).to_have_count(0)
        state.clear_fail("org/current")
        state.assert_query_policy()
        require(not errors, f"global admin switcher/gates pageerror: {errors}")
    print("PASS global admin switcher/gates: paginated list, duplicate #id, disabled filter, switch/cache/tags/remount, query policy, gates", flush=True)


def verify_org_switcher_retry_recovers_gate(browser):
    # Header switcher Retry must recover an errored org gate without another action.
    state = OrgMockAPI("global_admin")
    state.fail["organization/list"] = (500, "organization list failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?org_id=2")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "error")
        expect(gate).to_contain_text(t("en", "OrgContextErrorTitle"))
        switcher = page.locator(".app-header .org-context-control")
        expect(switcher.locator(".org-switcher__error")).to_contain_text(
            t("en", "OrgSwitcherLoadFailed"))
        require(not state.requests_for("org/current"),
                "organization list failure still called org/current")
        state.clear_fail("organization/list")
        switcher.get_by_role("button", name=t("en", "Retry"), exact=True).click()
        wait_path(page, "/org/users", {"org_id": "2"})
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        expect(gate).to_have_count(0)
        expect(page.locator(".app-header .org-switcher")).to_contain_text("Acme Health #2")
        org_current = state.requests_for("org/current", "GET")
        require(org_current and org_current[-1]["query"].get("org_id") == "2",
                f"header Retry did not re-run org context sync: {org_current}")
        org_users = state.requests_for("org/users", "GET")
        require(org_users and org_users[-1]["query"].get("org_id") == "2",
                f"header Retry did not load org view data: {org_users}")
        require(len(state.requests_for("organization/list", "GET")) >= 2,
                "header Retry did not reload organizations")
        state.assert_query_policy()
        require(not errors, f"header retry recovery pageerror: {errors}")

    # Non-org routes repair the switcher list without running org context sync.
    state = OrgMockAPI("global_admin")
    state.fail["organization/list"] = (500, "organization list failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/dashboard")
        expect(page.locator(".dashboard")).to_be_visible()
        switcher = page.locator(".app-header .org-context-control")
        expect(switcher.locator(".org-switcher__error")).to_be_visible()
        state.clear_fail("organization/list")
        switcher.get_by_role("button", name=t("en", "Retry"), exact=True).click()
        wait_until(page, lambda: switcher.locator(".org-switcher__error").count() == 0,
                   "header Retry did not reload organizations on a non-org route")
        expect(page.locator(".dashboard")).to_be_visible()
        require(not state.requests_for("org/current") and not state.requests_for("org/users"),
                "non-org header Retry started org context sync")
        state.assert_query_policy()
        require(not errors, f"non-org header retry pageerror: {errors}")

    # The gate's own Retry continues to recover the org context.
    state = OrgMockAPI("global_admin")
    state.fail["organization/list"] = (500, "organization list failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org?org_id=2")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "error")
        state.clear_fail("organization/list")
        gate.get_by_role("button", name=t("en", "Retry"), exact=True).click()
        wait_org_home(page, "Acme Health")
        expect(gate).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"gate retry recovery pageerror: {errors}")
    print("PASS header switcher Retry: org gate recovery, non-org isolation, gate Retry preserved", flush=True)


# --- auth landing and deep links -------------------------------------------


def login_card(page):
    card = page.locator(".login-card")
    expect(card).to_be_visible()
    return card


def submit_password_login(page, username="org.admin", password="fixture-password"):
    card = login_card(page)
    card.locator('input[autocomplete="username"]').fill(username)
    card.locator('input[autocomplete="current-password"]').fill(password)
    card.locator('button[type="submit"]').click()


def verify_auth_landing(browser):
    # Deep link preserves fullPath/query through password login.
    state = OrgMockAPI("global_admin")
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/org/users?org_id=2")
        wait_path(page, "/login")
        require(current_query(page).get("redirect") == "/org/users?org_id=2",
                f"login redirect lost query: {current_query(page)}")
        save_shot(page, "login-deep-link-1280x900-en-light")
        submit_password_login(page, "global.admin")
        wait_path(page, "/org/users", {"org_id": "2"})
        expect(page.locator(".org-users")).to_be_visible()
        require(state.requests_for("org/users", "GET")[-1]["query"].get("org_id") == "2",
                "deep-linked org request missing org_id")
        state.assert_query_policy()
        require(not errors, f"password deep-link pageerror: {errors}")

    # Default landing matrix per actor.
    for actor, expected in [
        ("org_admin", "/org"), ("org_operator", "/org"), ("org_auditor", "/org"),
        ("org_member", "/my/info"),
        ("global_admin", "/dashboard"), ("operator", "/dashboard"),
        ("auditor", "/dashboard"), ("flag_off_admin", "/dashboard"),
    ]:
        state = OrgMockAPI(actor)
        with org_page(browser, state, token=None) as (page, errors):
            goto(page, "/login")
            login_card(page)
            submit_password_login(page, state.principal["username"])
            wait_path(page, expected)
            if expected == "/org":
                wait_org_home(page, "Acme Health")
            elif expected == "/my/info":
                expect(page.locator(".profile-page")).to_be_visible()
            else:
                expect(page.locator(".dashboard")).to_be_visible()
            require(not errors, f"{actor} login pageerror: {errors}")

    # Explicit deep link for org_admin preserves fullPath then strips org_id.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/org/users?org_id=2")
        wait_path(page, "/login")
        require(current_query(page).get("redirect") == "/org/users?org_id=2", current_query(page))
        submit_password_login(page, "org.admin")
        wait_path(page, "/org/users")
        expect(page.locator(".org-users")).to_be_visible()
        require(all("org_id" not in req["query"] for req in state.requests if req["path"].startswith("org/")),
                "org_admin deep-link login sent org_id")
        state.assert_query_policy()
        require(not errors, f"org_admin deep-link login pageerror: {errors}")

    # 2FA flow keeps redirect/query until the second factor completes.
    state = OrgMockAPI("global_admin", login_requires_mfa=True)
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/org/devices?org_id=2")
        wait_path(page, "/login")
        require(current_query(page).get("redirect") == "/org/devices?org_id=2", current_query(page))
        submit_password_login(page, "global.admin")
        card = login_card(page)
        expect(card.locator('input[autocomplete="one-time-code"]')).to_be_visible()
        expect(card).to_contain_text(t("en", "MFATitle"))
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                "2FA challenge created a session token")
        card.locator('input[autocomplete="one-time-code"]').fill("123456")
        card.get_by_role("button", name=t("en", "Confirm"), exact=True).click()
        wait_path(page, "/org/devices", {"org_id": "2"})
        expect(page.locator(".org-devices")).to_be_visible()
        require(state.requests_for("login/2fa", "POST")[-1]["body"] == {
            "challenge": "org-mfa-challenge", "code": "123456"}, state.requests_for("login/2fa"))
        require(not errors, f"2FA login pageerror: {errors}")

    # OIDC start persists redirect with the code; callback lands on full path.
    fake_idp = BASE + "/admin/fake-idp?state=org-oidc-state"
    state = OrgMockAPI("global_admin", login_ops=["oidc"], oidc_auth_url=fake_idp)
    with org_page(browser, state, token=None) as (page, errors):
        context = page.context
        context.route("**/fake-idp**", lambda route: route.fulfill(
            status=200, content_type="text/html", body="<html><body>Mock IdP</body></html>"))
        goto(page, "/login?redirect=/org/users?org_id=2")
        card = login_card(page)
        expect(card.locator(".oidc-btn")).to_be_visible()
        card.locator(".oidc-btn").first.click()
        page.wait_for_url(re.compile(r".*/admin/fake-idp"))
        page.wait_for_function(
            "() => localStorage.getItem('oidc_redirect') === '/org/users?org_id=2' && "
            "localStorage.getItem('oidc_code') === 'org-oidc-state'")
        require(state.requests_for("oidc/auth", "POST")[-1]["body"]["op"] == "oidc",
                "OIDC auth request missing provider")
        page.goto(BASE + "/admin/#/login", wait_until="domcontentloaded")
        wait_path(page, "/org/users", {"org_id": "2"})
        expect(page.locator(".org-users")).to_be_visible()
        require(state.requests_for("oidc/auth-query", "GET")[-1]["query"].get("code") == "org-oidc-state",
                "OIDC callback query lost code")
        require(page.evaluate("localStorage.getItem('oidc_redirect')") is None,
                "OIDC redirect was not consumed")
        require(not errors, f"OIDC login pageerror: {errors}")

    # Register form uses the landing helper with the preserved redirect.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/register?redirect=/org/devices?org_id=2")
        form = page.locator(".login-card .login-form")
        expect(form).to_be_visible()
        form.locator('input').nth(0).fill("new.admin")
        form.locator('input').nth(1).fill("new.admin@acme.test")
        form.locator('input[type="password"]').nth(0).fill("pass1")
        form.locator('input[type="password"]').nth(1).fill("pass1")
        form.get_by_role("button", name=t("en", "Submit"), exact=True).click()
        wait_path(page, "/org/devices")
        expect(page.locator(".org-devices")).to_be_visible()
        require(state.requests_for("user/register", "POST"), "register did not post")
        require(not errors, f"register landing pageerror: {errors}")

    # OAuth bind landing helper returns org_admin to OrgHome.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/oauth/bind/org-bind-code")
        card = page.locator(".oauth .card")
        expect(card).to_be_visible()
        expect(card).to_contain_text(t("en", "OauthBinding"))
        card.get_by_role("button", name=t("en", "Bind"), exact=True).click()
        wait_path(page, "/org")
        wait_org_home(page, "Acme Health")
        require(state.requests_for("oauth/info", "GET")[-1]["query"].get("code") == "org-bind-code",
                "OAuth bind info query lost code")
        require(state.requests_for("oauth/bindConfirm", "POST")[-1]["body"] == {"code": "org-bind-code"},
                "OAuth bind confirm body changed")
        require(not errors, f"OAuth bind pageerror: {errors}")

    # Disabled own organization keeps an org_admin on the local forbidden gate.
    state = OrgMockAPI("org_admin")
    state.organizations[0]["status"] = 0
    with org_page(browser, state) as (page, errors):
        goto(page, "/org")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenTitle"))
        wait_path(page, "/org")
        require(page.evaluate("localStorage.getItem('access_token')") == ORG_TEST_TOKEN,
                "disabled own org gate dropped the session token")
        require(not state.requests_for("logout"), "disabled own org gate signed out")
        expect(page.locator(".login-card")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"disabled org admin pageerror: {errors}")
    print("PASS auth landing: password/2FA/OIDC/register/OAuth-bind redirect/query, actor landings, disabled-org gate", flush=True)


def verify_tags_and_logout(browser):
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?org_id=2")
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        spa(page, "/org/audit?org_id=2&tab=files")
        audit = page.locator(".org-audit")
        expect(audit).to_be_visible()
        wait_until(page, lambda: t("en", "OrgUsers") in tag_texts(page) and
                   t("en", "OrgAudit") in tag_texts(page),
                   f"tags missing for visited org pages: {tag_texts(page)}")
        page.get_by_role("tab", name=t("en", "OrgAuditTabServer"), exact=True).click()
        wait_path(page, "/org/audit", {"tab": "server", "org_id": "2"})
        expect(page.locator(".org-audit [role='tab'][aria-selected='true']")).to_contain_text(
            t("en", "OrgAuditTabServer"))
        # Clicking a tag returns to its stored full path including query and org_id.
        page.locator(".tag").filter(has_text=t("en", "OrgUsers")).click()
        wait_path(page, "/org/users", {"org_id": "2"})
        page.locator(".tag").filter(has_text=t("en", "OrgAudit")).click()
        wait_path(page, "/org/audit", {"tab": "server", "org_id": "2"})
        # Closing the active tag navigates to the remaining tag with its query intact.
        active_tag = page.locator(".tag").filter(has_text=t("en", "OrgAudit"))
        active_tag.locator(".el-tag__close").click()
        wait_path(page, "/org/users", {"org_id": "2"})
        wait_until(page, lambda: t("en", "OrgAudit") not in tag_texts(page),
                   f"closed tag remained: {tag_texts(page)}")
        state.assert_query_policy()

        # Logout clears tags/routes/org state, then a new identity has fresh routes/tags.
        page.locator(".account-trigger").click()
        menu = page.locator(".el-dropdown-menu:visible")
        expect(menu).to_be_visible()
        menu.locator(".el-dropdown-menu__item").filter(has_text=t("en", "Logout")).click()
        wait_path(page, "/login")
        expect(page.locator(".login-card")).to_be_visible()
        require(tag_texts(page) == [], f"tags remained after logout: {tag_texts(page)}")
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                "logout did not clear access token")
        require(state.requests_for("logout", "POST"), "logout endpoint was not called")
        state.set_actor("org_member")
        submit_password_login(page, "alice")
        wait_path(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        require(not any("Organization" in text for text in tag_texts(page)),
                f"old organization tags persisted across identity change: {tag_texts(page)}")
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_have_count(0)
        spa(page, "/org/users")
        expect(page.locator(".not-found-page")).to_be_visible()
        state.assert_query_policy()
        require(not errors, f"tags/logout pageerror: {errors}")
    print("PASS tags/logout: tab+query tags, tag click/close preserves org_id, logout resets tags/routes, identity change rebuilds routes/tags", flush=True)


def verify_org_users_flows(browser):
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?page=1&page_size=20&sort_by=username&sort_order=desc")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(users.locator(".page-header h1")).to_have_text(t("en", "OrgUsers"))
        expect(table_rows(users)).to_have_count(5)
        alice = row_with(users, "alice")
        expect(alice).to_contain_text("Clinical Ops")
        expect(alice).to_contain_text(t("en", "OrgRoleMember"))
        expect(alice).to_contain_text(t("en", "AccountActive"))
        bob = row_with(users, "bob")
        expect(bob).to_contain_text("#99")
        expect(bob).to_contain_text(t("en", "AccountBlocked"))
        carol = row_with(users, "carol")
        expect(carol).to_contain_text(t("en", "OrgUserGroupDefault"))
        require(state.requests_for("org/group/list", "GET")[-1]["query"].get("sort_by") == "name",
                "group directory did not sort by name")

        # Self row protects status/delete actions; other rows expose them.
        self_row = row_with(users, "org.admin")
        require(row_actions_menu_labels(page, self_row) == [t("en", "ResetPassword")],
                f"self row exposed protected actions: {row_actions_menu_labels(page, self_row)}")
        other_admin = row_with(users, "ops.admin")
        require(row_actions_menu_labels(page, other_admin) == [
            t("en", "ResetPassword"), t("en", "OrgUserDisable"), t("en", "Delete")],
            f"other row actions changed: {row_actions_menu_labels(page, other_admin)}")

        # List filter/reset uses server query and preserves org_admin no org_id.
        filter_bar = users.locator(".filter-bar")
        fill_field(filter_bar, t("en", "Username"), "ali")
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(users)).to_have_count(1)
        expect(table_rows(users).first).to_contain_text("alice")
        require(state.requests_for("org/users", "GET")[-1]["query"].get("username") == "ali",
                "username filter was not sent")
        filter_bar.get_by_role("button", name=t("en", "Reset"), exact=True).click()
        expect(table_rows(users)).to_have_count(5)

        # Add page preserves list context; validation, default group 0 and passwordless.
        users.locator(".page-header").get_by_role("link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        _, add_query, _ = hash_route(page)
        require(add_query.get("page_size") == "20" and add_query.get("sort_by") == "username" and
                add_query.get("sort_order") == "desc", f"add route lost list context: {add_query}")
        form = user_form(page)
        expect(form).to_be_visible()
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        expect(form_item(form, t("en", "Username")).locator(".el-form-item__error")).to_contain_text(
            t("en", "ParamRequired", {"param": t("en", "Username")}))
        fill_field(form, t("en", "Username"), "dana")
        fill_field(form, t("en", "Nickname"), "Dana")
        fill_field(form, t("en", "Email"), "dana@acme.test")
        expect(form_item(form, t("en", "Group"))).to_contain_text(t("en", "OrgUserGroupDefault"))
        fill_field(form, t("en", "Password"), "pass1")
        fill_field(form, t("en", "Confirm Password"), "pass2")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        expect(form_item(form, t("en", "Confirm Password")).locator(".el-form-item__error")).to_contain_text(
            t("en", "PasswordNotMatchConfirmPassword"))
        form.locator(".el-checkbox").filter(has_text=t("en", "AccountWithoutLocalPassword")).click()
        expect(form.locator('input[type="password"]')).to_have_count(0)
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(6)
        expect(row_with(users, "dana")).to_be_visible()
        create_req = state.requests_for("org/users/create", "POST")[-1]["body"]
        require(create_req == {
            "username": "dana", "email": "dana@acme.test", "nickname": "Dana", "remark": "",
            "org_role": "org_member", "group_id": 0, "status": 1,
        }, f"passwordless create payload changed: {create_req}")
        _, back_query, _ = hash_route(page)
        require(back_query.get("page_size") == "20" and back_query.get("sort_order") == "desc",
                f"list context lost after create: {back_query}")

        # Standard password create sends password only and no form-only fields.
        users.locator(".page-header").get_by_role("link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        form = user_form(page)
        fill_field(form, t("en", "Username"), "erin")
        fill_field(form, t("en", "Nickname"), "Erin")
        fill_field(form, t("en", "Email"), "erin@acme.test")
        fill_field(form, t("en", "Password"), "pass1")
        fill_field(form, t("en", "Confirm Password"), "pass1")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(7)
        pwd_req = state.requests_for("org/users/create", "POST")[-1]["body"]
        require(pwd_req.get("username") == "erin" and pwd_req.get("password") == "pass1" and
                pwd_req.get("group_id") == 0 and "confirmPassword" not in pwd_req and
                "withoutLocalPassword" not in pwd_req, f"password create payload changed: {pwd_req}")

        # Edit via detail sends changed fields only and omits unchanged group_id.
        spa(page, "/org/users?page=1&page_size=20&sort_by=username&sort_order=desc")
        expect(table_rows(page.locator(".org-users"))).to_have_count(7)
        row_with(page.locator(".org-users"), "alice").locator(".row-actions > .el-button").filter(
            has_text=t("en", "Edit")).click()
        wait_path(page, "/org/users/edit/102")
        expect(page.locator(".org-user-form")).to_be_visible()
        require(state.requests_for("org/users/detail/102", "GET"), "edit route did not load user detail")
        form = user_form(page)
        expect(form_item(form, t("en", "Group"))).to_contain_text("Clinical Ops")
        expect(form_item(form, t("en", "Nickname")).locator("input")).to_have_value("Alice")
        fill_field(form, t("en", "Nickname"), "Alice Updated")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        _, edit_back_query, _ = hash_route(page)
        require(edit_back_query.get("page_size") == "20" and edit_back_query.get("sort_by") == "username",
                f"list context lost after edit: {edit_back_query}")
        expect(row_with(page.locator(".org-users"), "Alice Updated")).to_be_visible()
        update_req = state.requests_for("org/users/update", "POST")[-1]["body"]
        require(update_req == {"id": 102, "nickname": "Alice Updated"},
                f"unchanged group_id or extra fields were sent: {update_req}")
        save_shot(page, "org-users-list-1280x900-en-light")

        # Self edit disables the organization role select and maps its rejection.
        row_with(page.locator(".org-users"), "org.admin").locator(".row-actions > .el-button").filter(
            has_text=t("en", "Edit")).click()
        wait_path(page, "/org/users/edit/101")
        form = user_form(page)
        role_item = form_item(form, t("en", "OrgUserRoleColumn"))
        expect(role_item.locator(".el-select__wrapper")).to_have_class(re.compile(r"is-disabled"))
        expect(role_item).to_contain_text(t("en", "OrgUserSelfRoleHint"))
        state.fail["org/users/update"] = (101, "cannot change your own organization role")
        fill_field(form, t("en", "Nickname"), "Self Dirty")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        expect(page.locator(".org-user-form-page .el-alert--error").last).to_contain_text(
            t("en", "OrgErrorSelfRole"))
        state.clear_fail("org/users/update")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Cancel"), exact=True).click()
        box = confirm_message_box(page, message=t("en", "UnsavedChanges"))
        box.locator(".el-message-box__btns .el-button").last.click()
        wait_path(page, "/org/users")

        # Missing detail shows not-found with back action.
        spa(page, "/org/users/edit/9999")
        expect(page.locator(".org-user-form__state")).to_contain_text(t("en", "OrgUserNotFound"))
        page.get_by_role("button", name=t("en", "BackToOrgUsers"), exact=True).click()
        wait_path(page, "/org/users")

        # Reset password dialog validates and posts changePwd.
        users = page.locator(".org-users")
        click_row_action(page, row_with(users, "alice"), t("en", "ResetPassword"))
        dialog = dialog_locator(page, t("en", "ResetPassword"))
        expect(dialog).to_contain_text(t("en", "OrgUserResetPasswordRevoke"))
        expect(dialog).to_contain_text(t("en", "OrgUserResetPasswordTarget", {"id": 102, "username": "alice"}))
        password_item = form_item(dialog, t("en", "Password"))
        password_item.locator("input").fill("abc")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(password_item).to_contain_text(t("en", "AccountPasswordLength"))
        password_item.locator("input").fill("newpass1")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(state.requests_for("org/users/changePwd", "POST")[-1]["body"] == {
            "id": 102, "password": "newpass1"}, "password reset payload changed")

        # Enable/disable confirmation and status payloads.
        row = row_with(page.locator(".org-users"), "alice")
        click_row_action(page, row, t("en", "OrgUserDisable"))
        box = confirm_message_box(page, message=t("en", "OrgUserDisableConfirm", {"username": "alice"}),
                                  confirm=t("en", "OrgUserDisable"), cancel=t("en", "Cancel"))
        box.locator(".el-message-box__btns .el-button").first.click()
        expect(box).to_have_count(0)
        require(len(state.requests_for("org/users/status", "POST")) == 0, "cancelled disable posted")
        click_row_action(page, row_with(page.locator(".org-users"), "alice"), t("en", "OrgUserDisable"))
        box = confirm_message_box(page, confirm=t("en", "OrgUserDisable"))
        box.locator(".el-message-box__btns .el-button").last.click()
        expect(table_rows(page.locator(".org-users")).filter(has_text="alice")).to_contain_text(
            t("en", "AccountBlocked"))
        require(state.requests_for("org/users/status", "POST")[-1]["body"] == {"id": 102, "status": 2},
                "disable payload changed")
        click_row_action(page, row_with(page.locator(".org-users"), "alice"), t("en", "OrgUserEnable"))
        expect(table_rows(page.locator(".org-users")).filter(has_text="alice")).to_contain_text(
            t("en", "AccountActive"))
        require(state.requests_for("org/users/status", "POST")[-1]["body"] == {"id": 102, "status": 1},
                "enable payload changed")

        # Delete dialog modes are mutually exclusive: default disable sends permanent:false,
        # permanent mode is danger styled and sends permanent:true.
        click_row_action(page, row_with(page.locator(".org-users"), "carol"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgUserDeleteTitle"))
        expect(dialog.get_by_role("radio", name=t("en", "OrgUserDeleteDisable"))).to_be_checked()
        expect(dialog.locator(".app-dialog__footer .el-button").last).to_have_text(t("en", "OrgUserDeleteDisable"))
        expect(dialog).to_contain_text(t("en", "OrgUserDeleteDisableHelp"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(state.requests_for("org/users/delete", "POST")[-1]["body"] == {
            "id": 104, "permanent": False}, "default delete mode did not send permanent:false")
        expect(table_rows(page.locator(".org-users")).filter(has_text="carol")).to_contain_text(
            t("en", "AccountBlocked"))
        click_row_action(page, row_with(page.locator(".org-users"), "dana"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgUserDeleteTitle"))
        dialog.locator(".el-radio").filter(has_text=t("en", "OrgUserDeletePermanent")).click()
        expect(dialog).to_have_class(re.compile(r"app-dialog--danger"))
        expect(dialog.locator(".app-dialog__footer .el-button").last).to_have_text(t("en", "OrgUserDeletePermanent"))
        expect(dialog).to_contain_text(t("en", "OrgUserDeletePermanentHelp"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(state.requests_for("org/users/delete", "POST")[-1]["body"] == {
            "id": 107, "permanent": True}, "permanent delete mode did not send permanent:true")
        expect(table_rows(page.locator(".org-users")).filter(has_text="dana")).to_have_count(0)

        # Localized 402/409/101 errors on create and row actions.
        page.locator(".org-users .page-header").get_by_role(
            "link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        form = user_form(page)
        fill_field(form, t("en", "Username"), "error.user")
        form.locator(".el-checkbox").filter(has_text=t("en", "AccountWithoutLocalPassword")).click()
        for code, message, key in [
            (409, "organization seat limit exceeded", "OrgErrorSeatLimit"),
            (402, "license expired", "OrgErrorLicenseExpired"),
            (101, "username already exists", "OrgErrorUsernameExists"),
        ]:
            state.fail["org/users/create"] = (code, message)
            form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
            expect(page.locator(".org-user-form-page .el-alert--error").last).to_contain_text(t("en", key))
        state.clear_fail("org/users/create")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Cancel"), exact=True).click()
        box = confirm_message_box(page, message=t("en", "UnsavedChanges"))
        box.locator(".el-message-box__btns .el-button").last.click()
        wait_path(page, "/org/users")

        state.fail["org/users/status"] = (
            101, "the last active organization administrator cannot be demoted, disabled or deleted")
        click_row_action(page, row_with(page.locator(".org-users"), "ops.admin"), t("en", "OrgUserDisable"))
        box = confirm_message_box(page, confirm=t("en", "OrgUserDisable"))
        box.locator(".el-message-box__btns .el-button").last.click()
        toast(page, "error", t("en", "OrgErrorLastAdmin"))
        state.clear_fail("org/users/status")

        state.fail["org/users/delete"] = (101, "account still has verified device assignments")
        click_row_action(page, row_with(page.locator(".org-users"), "erin"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgUserDeleteTitle"))
        dialog.locator(".el-radio").filter(has_text=t("en", "OrgUserDeletePermanent")).click()
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgErrorVerifiedAssignment"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.clear_fail("org/users/delete")

        # Unsaved-change guard can cancel navigation or discard.
        row_with(page.locator(".org-users"), "Alice Updated").locator(".row-actions > .el-button").filter(
            has_text=t("en", "Edit")).click()
        wait_path(page, "/org/users/edit/102")
        form = user_form(page)
        fill_field(form, t("en", "Nickname"), "Dirty Alice")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Cancel"), exact=True).click()
        box = confirm_message_box(page, message=t("en", "UnsavedChanges"),
                                  confirm=t("en", "DiscardChanges"), cancel=t("en", "Cancel"))
        box.locator(".el-message-box__btns .el-button").first.click()
        expect(box).to_have_count(0)
        wait_path(page, "/org/users/edit/102")
        expect(form_item(form, t("en", "Nickname")).locator("input")).to_have_value("Dirty Alice")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Cancel"), exact=True).click()
        box = confirm_message_box(page, message=t("en", "UnsavedChanges"))
        box.locator(".el-message-box__btns .el-button").last.click()
        wait_path(page, "/org/users")
        expect(row_with(page.locator(".org-users"), "Alice Updated")).to_be_visible()

        # Dialog focus wrap and restore to the row action trigger.
        row = row_with(page.locator(".org-users"), "alice")
        trigger = row.locator(".row-actions__trigger")
        trigger.click()
        menu = page.locator(".row-actions-menu:visible")
        expect(menu).to_be_visible()
        menu.locator(".el-dropdown-menu__item:not(.el-dropdown-menu__item--divided)").filter(
            has_text=t("en", "ResetPassword")).click()
        dialog = dialog_locator(page, t("en", "ResetPassword"))
        close = dialog.locator(".el-dialog__headerbtn")
        footer_buttons = dialog.locator(".app-dialog__footer .el-button")
        expect(footer_buttons).to_have_count(2)
        close.focus()
        expect(close).to_be_focused()
        page.keyboard.press("Shift+Tab")
        expect(footer_buttons.last).to_be_focused()
        page.keyboard.press("Tab")
        expect(close).to_be_focused()
        page.keyboard.press("Escape")
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        expect(trigger).to_be_focused()
        state.assert_query_policy()
        require(not errors, f"OrgUsers pageerror: {errors}")
    print("PASS OrgUsers: list/group fallback, filter, create default+passwordless, edit omit unchanged, delete modes, localized errors, guard, focus", flush=True)


def verify_row_action_menu_leave_transition(browser):
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?page=1&page_size=20&sort_by=username&sort_order=desc")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        # Slow only the leave transition so the earlier teleported menu is
        # still visible when the next row's menu opens.
        page.add_style_tag(
            content=".row-actions-menu.el-zoom-in-top-leave-active { transition-duration: 1s !important; }")
        previous_trigger = row_with(users, "org.admin").locator(".row-actions__trigger")
        previous_trigger.click()
        expect(page.locator(".row-actions-menu:visible")).to_be_visible()
        previous_trigger.click()
        click_row_action(page, row_with(users, "carol"), t("en", "ResetPassword"))
        dialog = dialog_locator(page, t("en", "ResetPassword"))
        expect(dialog).to_contain_text(t("en", "OrgUserResetPasswordTarget", {"id": 104, "username": "carol"}))
        dialog.locator(".el-dialog__headerbtn").click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(not errors, f"row-action transition pageerror: {errors}")
    print("PASS row-action menu transition: leaving menu does not capture the next action", flush=True)


def verify_org_users_directory_fallback(browser):
    state = OrgMockAPI("org_admin")
    state.fail["org/group/list"] = (402, "feature not included in the current license")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        expect(users.locator(".el-alert--warning")).to_contain_text(t("en", "OrgErrorFeatureNotIncluded"))
        expect(users.locator(".el-alert--warning")).to_contain_text(t("en", "OrgUsersGroupDirectoryFallback"))

        users.locator(".page-header").get_by_role("link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        form = user_form(page)
        expect(form.locator(".el-alert--warning")).to_contain_text(t("en", "OrgUsersGroupDirectoryFallback"))
        group_item = form_item(form, t("en", "Group"))
        expect(group_item.locator(".el-select__wrapper")).to_have_class(re.compile(r"is-disabled"))
        expect(group_item).to_contain_text(t("en", "OrgUserGroupDefault"))
        expect(form_item(form, t("en", "OrgUserGroupIdFallback"))).to_be_visible()
        fill_field(form, t("en", "Username"), "fallback.default")
        fill_field(form, t("en", "Nickname"), "Fallback Default")
        form.locator(".el-checkbox").filter(has_text=t("en", "AccountWithoutLocalPassword")).click()
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        require(state.requests_for("org/users/create", "POST")[-1]["body"]["group_id"] == 0,
                "directory failure blocked default-group create or used wrong group")

        page.locator(".org-users .page-header").get_by_role(
            "link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        form = user_form(page)
        fill_field(form, t("en", "Username"), "fallback.explicit")
        fill_field(form, t("en", "Nickname"), "Fallback Explicit")
        form.locator(".el-checkbox").filter(has_text=t("en", "AccountWithoutLocalPassword")).click()
        fill_field(form, t("en", "OrgUserGroupIdFallback"), "12")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        require(state.requests_for("org/users/create", "POST")[-1]["body"]["group_id"] == 12,
                "explicit #id fallback group was not sent on create")

        page.locator(".org-users .page-header").get_by_role(
            "link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        form = user_form(page)
        fill_field(form, t("en", "Username"), "fallback.invalid")
        form.locator(".el-checkbox").filter(has_text=t("en", "AccountWithoutLocalPassword")).click()
        fill_field(form, t("en", "OrgUserGroupIdFallback"), "abc")
        before = len(state.requests_for("org/users/create", "POST"))
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        expect(form_item(form, t("en", "OrgUserGroupIdFallback"))).to_contain_text(t("en", "OrgUserGroupIdInvalid"))
        require(len(state.requests_for("org/users/create", "POST")) == before,
                "invalid fallback group still posted create")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Cancel"), exact=True).click()
        box = confirm_message_box(page, message=t("en", "UnsavedChanges"))
        box.locator(".el-message-box__btns .el-button").last.click()
        wait_path(page, "/org/users")

        # Edit keeps the current group by omitting group_id while the directory fails.
        expect(table_rows(page.locator(".org-users"))).to_have_count(7)
        row_with(page.locator(".org-users"), "Alice").locator(".row-actions > .el-button").filter(
            has_text=t("en", "Edit")).click()
        wait_path(page, "/org/users/edit/102")
        form = user_form(page)
        expect(form.locator(".el-alert--warning")).to_be_visible()
        expect(form_item(form, t("en", "Group")).locator(".el-select__wrapper")).to_have_class(
            re.compile(r"is-disabled"))
        expect(form_item(form, t("en", "Group"))).to_contain_text("#11")
        fill_field(form, t("en", "Nickname"), "Alice Fallback")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        update_req = state.requests_for("org/users/update", "POST")[-1]["body"]
        require(update_req == {"id": 102, "nickname": "Alice Fallback"},
                f"unchanged group_id was sent during directory failure: {update_req}")

        # Explicit fallback ID unlocks changing the group while the directory is failed.
        row_with(page.locator(".org-users"), "Alice Fallback").locator(".row-actions > .el-button").filter(
            has_text=t("en", "Edit")).click()
        wait_path(page, "/org/users/edit/102")
        form = user_form(page)
        fill_field(form, t("en", "Nickname"), "Alice Fallback 2")
        fill_field(form, t("en", "OrgUserGroupIdFallback"), "12")
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        update_req = state.requests_for("org/users/update", "POST")[-1]["body"]
        require(update_req == {"id": 102, "nickname": "Alice Fallback 2", "group_id": 12},
                f"explicit fallback group update changed: {update_req}")
        state.assert_query_policy()
        require(not errors, f"OrgUsers directory fallback pageerror: {errors}")

    # Generic directory error follows the same fallback policy.
    state = OrgMockAPI("org_admin")
    state.fail["org/group/list"] = (500, "directory failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        expect(users.locator(".el-alert--warning")).to_contain_text(
            t("en", "OrgUsersGroupDirectoryUnavailable"))
        expect(users.locator(".el-alert--warning")).to_contain_text(t("en", "OrgUsersGroupDirectoryFallback"))
        users.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgUsersAddMember"), exact=True).click()
        wait_path(page, "/org/users/add")
        form = user_form(page)
        expect(form.locator(".el-alert--warning")).to_contain_text(
            t("en", "OrgUsersGroupDirectoryFallback"))
        fill_field(form, t("en", "Username"), "fallback.server")
        form.locator(".el-checkbox").filter(has_text=t("en", "AccountWithoutLocalPassword")).click()
        form.locator(".org-user-form__footer").get_by_role("button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        require(state.requests_for("org/users/create", "POST")[-1]["body"]["group_id"] == 0,
                "generic directory error blocked default-group create")
        state.assert_query_policy()
        require(not errors, f"OrgUsers generic directory fallback pageerror: {errors}")
    print("PASS OrgUsers group-directory 402/500 fallback: default create, unchanged edit omitted, explicit #id fallback, invalid blocked", flush=True)


def verify_org_license_states(browser):
    def assert_read_only(page):
        license_view = page.locator(".org-license")
        expect(license_view).to_be_visible()
        expect(license_view).to_contain_text(t("en", "OrgLicenseReadOnlyNotice"))
        buttons = license_view.locator("button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())")
        for label in buttons:
            require(not re.search(r"import|revoke|reset|activate|upload|remove|delete|save|apply", label, re.I),
                    f"license view exposed mutation control {label!r}")
        require(license_view.locator("input, select, textarea").count() == 0,
                "license view rendered editable controls")
        return license_view

    # Valid state plus forbidden projection fields that must never render.
    state = OrgMockAPI("org_admin", license_state="valid")
    state.licenses[ORG_DEFAULT_ID].update({
        "license_id": "LIC-SECRET-123", "scope_type": "self_hosted",
        "scope_identifier": "scope-secret", "artifact_hash": "hash-secret",
        "public_keys_configured": 2, "imported_at": 11, "last_seen_at": 12,
        "source": "offline_file", "issued_at": 13, "not_before": 14,
        "policy_version": "1", "relay_caps": {"free_channels": 1},
    })
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/license")
        view = assert_read_only(page)
        expect(view.locator(".page-header h1")).to_have_text(t("en", "OrgLicense"))
        expect(view).to_contain_text(t("en", "LicenseStateValid"))
        expect(view).to_contain_text(t("en", "LicenseStateReasonValid"))
        expect(view).to_contain_text(t("en", "LicenseProfileSelfHosted"))
        expect(view).to_contain_text(t("en", "OrgLicenseEnforced"))
        expect(view).to_contain_text(t("en", "LicenseWarningExpiring", {"count": 10}))
        expect(view).to_contain_text(t("en", "LicenseDaysLeft", {"count": 10}))
        expect(view).to_contain_text(t("en", "LicenseFeatureAudit"))
        expect(view).to_contain_text(t("en", "LicenseFeatureDeviceGroups"))
        expect(view).to_contain_text(t("en", "LicenseFeatureSSO"))
        expect(view).to_contain_text("4 / 5")
        rows = view.locator(".org-quota-table tbody tr")
        expect(rows).to_have_count(4)
        users_row = rows.filter(has_text=t("en", "LicenseQuotaUsers"))
        expect(users_row).to_contain_text("10")
        expect(users_row).to_contain_text("5")
        expect(users_row).to_contain_text(t("en", "OrgQuotaWithin"))
        expect(rows.filter(has_text=t("en", "LicenseQuotaManagedDevices"))).to_contain_text("3")
        expect(rows.filter(has_text=t("en", "LicenseQuotaAssignments"))).to_contain_text("5")
        expect(rows.filter(has_text=t("en", "LicenseQuotaAddressBookEntries"))).to_contain_text("20")
        body_text = view.inner_text()
        for secret in ("LIC-SECRET-123", "scope-secret", "hash-secret", "relay_caps", "free_channels"):
            require(secret not in body_text, f"forbidden license projection field leaked: {secret}")
        save_shot(page, "org-license-valid-1280x900-en-light")
        require(not errors, f"license valid pageerror: {errors}")

    # Grace period.
    state = OrgMockAPI("org_admin", license_state="grace")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/license")
        view = assert_read_only(page)
        expect(view).to_contain_text(t("en", "LicenseStateGrace"))
        expect(view).to_contain_text(t("en", "LicenseStateReasonGrace"))
        expect(view).to_contain_text(t("en", "LicenseWarningGrace", {"count": 3}))
        expect(view).to_contain_text(t("en", "LicenseGracePeriod", {"days": 14}))
        expect(view).to_contain_text(t("en", "LicenseGraceUntil"))
        expect(view).to_contain_text(t("en", "LicenseDaysLeft", {"count": 3}))
        save_shot(page, "org-license-grace-1280x900-en-light")
        require(not errors, f"license grace pageerror: {errors}")

    # Over-quota warning and seat over-limit state.
    state = OrgMockAPI("org_admin", license_state="over_quota")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/license")
        view = assert_read_only(page)
        expect(view).to_contain_text(t("en", "LicenseStateValid"))
        expect(view).to_contain_text(t("en", "LicenseOverQuotaTitle"))
        expect(view).to_contain_text(t("en", "LicenseOverQuotaHelp"))
        expect(view).to_contain_text(t("en", "LicenseOverQuotaEntry", {
            "name": t("en", "LicenseQuotaUsers"), "used": 5, "limit": 4}))
        expect(view).to_contain_text(t("en", "LicenseOverQuotaEntry", {
            "name": t("en", "LicenseQuotaManagedDevices"), "used": 3, "limit": 2}))
        expect(view).to_contain_text("4 / 3")
        expect(view.locator(".org-seat-row")).to_contain_text(t("en", "OrgQuotaOver"))
        expect(view).to_contain_text(t("en", "OrgSeatLimitExceeded"))
        over_rows = view.locator(".org-quota-row--over")
        expect(over_rows).to_have_count(2)
        save_shot(page, "org-license-over-quota-1280x900-en-light")
        require(not errors, f"license over-quota pageerror: {errors}")

    # Expired license: read-only view plus persistent direct-load banners.
    state = OrgMockAPI("org_admin", license_state="expired")
    with org_page(browser, state) as (page, errors):
        direct_count = 0

        def direct(route):
            nonlocal direct_count
            direct_count += 1
            page.goto(f"{BASE}/admin/?direct={direct_count}#{route}", wait_until="domcontentloaded")

        # Direct load of /org/users hydrates the license cache and shows the
        # layout-owned expired banner (no duplicate local alert in the view).
        goto(page, "/org/users")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        banner = page.locator(".org-license-banner")
        expect(banner).to_be_visible()
        expect(banner).to_have_attribute("role", "alert")
        expect(banner).to_contain_text(t("en", "OrgHomeLicenseExpiredAlert"))
        expect(users.locator(".el-alert--error")).to_have_count(0)
        license_req = state.requests_for("org/license", "GET")[-1]
        require("org_id" not in license_req["query"], "org_admin license request sent org_id")

        # Reloading the deep link keeps the banner.
        page.reload(wait_until="domcontentloaded")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        expect(page.locator(".org-license-banner")).to_contain_text(
            t("en", "OrgHomeLicenseExpiredAlert"))

        # Direct add/edit loads show the layout expired banner without visiting home/license first.
        direct("/org/users/add")
        expect(user_form(page)).to_be_visible()
        expect(page.locator(".org-license-banner")).to_contain_text(
            t("en", "OrgHomeLicenseExpiredAlert"))
        expect(page.locator(".org-user-form-page .el-alert--error")).to_have_count(0)
        direct("/org/users/edit/102")
        form = user_form(page)
        expect(form_item(form, t("en", "Group"))).to_contain_text("Clinical Ops")
        expect(page.locator(".org-license-banner")).to_contain_text(
            t("en", "OrgHomeLicenseExpiredAlert"))
        expect(page.locator(".org-user-form-page .el-alert--error")).to_have_count(0)

        direct("/org")
        home = wait_org_home(page, "Acme Health")
        expect(home.locator(".el-alert--error")).to_contain_text(t("en", "OrgHomeLicenseExpiredAlert"))
        expect(home).to_contain_text("4 / 5")
        expect(page.locator(".org-license-banner")).to_have_count(0)
        direct("/org/license")
        view = assert_read_only(page)
        expect(view).to_contain_text(t("en", "LicenseStateExpired"))
        expect(view).to_contain_text(t("en", "LicenseWarningExpired"))
        expect(view).to_contain_text(t("en", "LicenseFeatureSSO"))
        expect(page.locator(".org-license-banner")).to_have_count(0)
        state.assert_query_policy()
        save_shot(page, "org-license-expired-1280x900-en-light")
        require(not errors, f"license expired pageerror: {errors}")

    # A failed license hydration never blocks the org context gate or member list.
    state = OrgMockAPI("org_admin", license_state="expired")
    state.fail["org/license"] = (500, "license failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        expect(page.locator(".org-context-state")).to_have_count(0)
        expect(users.locator(".el-alert--error")).to_have_count(0)
        expect(page.locator(".org-license-banner")).to_have_count(0)
        require(state.requests_for("org/license", "GET"), "license hydration was not attempted")
        state.assert_query_policy()
        require(not errors, f"license failure pageerror: {errors}")

    # Switching organizations drops the previous org's expired license cache.
    state = OrgMockAPI("global_admin", license_state="expired")
    state.set_license("valid", ORG_SECONDARY_ID)
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?org_id=2")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        expect(page.locator(".org-license-banner")).to_contain_text(
            t("en", "OrgHomeLicenseExpiredAlert"))
        choose_org(page, "Beta Operations")
        wait_path(page, "/org", {"org_id": "3"})
        home3 = wait_org_home(page, "Beta Operations")
        expect(home3.locator(".el-alert--error")).to_have_count(0)
        expect(home3).to_contain_text(t("en", "LicenseStateValid"))
        expect(page.locator(".org-license-banner")).to_have_count(0)
        spa(page, "/org/users?org_id=3")
        expect(table_rows(page.locator(".org-users"))).to_have_count(2)
        expect(page.locator(".org-users .el-alert--error")).to_have_count(0)
        expect(page.locator(".org-license-banner")).to_have_count(0)
        choose_org(page, "Acme Health #2")
        wait_path(page, "/org", {"org_id": "2"})
        home2 = wait_org_home(page, "Acme Health")
        expect(home2.locator(".el-alert--error")).to_contain_text(
            t("en", "OrgHomeLicenseExpiredAlert"))
        expect(page.locator(".org-license-banner")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"license switch pageerror: {errors}")
    print("PASS OrgLicense: valid/grace/expired/over-quota, direct-load/reload expired banners, read-only controls, forbidden fields, failed hydration, org-switch cache reset", flush=True)


def verify_org_audit(browser):
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/audit?tab=files&org_id=2")
        audit = page.locator(".org-audit")
        expect(audit).to_be_visible()
        expect(audit).to_contain_text(t("en", "OrgAuditReadOnlyNotice"))
        tablist = audit.locator("[role='tablist']")
        expect(tablist).to_have_attribute("aria-label", t("en", "OrgAuditTabsLabel"))
        tabs = audit.get_by_role("tab")
        expect(tabs).to_have_text([
            t("en", "OrgAuditTabLogin"), t("en", "OrgAuditTabConnections"),
            t("en", "OrgAuditTabFiles"), t("en", "OrgAuditTabServer"),
        ])
        expect(audit.get_by_role("tab", name=t("en", "OrgAuditTabFiles"), exact=True)).to_have_attribute(
            "aria-selected", "true")
        wait_path(page, "/org/audit", {"tab": "files", "org_id": "2"})

        # Files tab: transfer direction, file list formatting, no mutation/selection controls.
        files_pane = audit.locator(".el-tab-pane:visible")
        expect(files_pane).to_contain_text("report.pdf")
        expect(files_pane).to_contain_text("scan.png")
        expect(files_pane).to_contain_text("2.00KB")
        expect(files_pane).to_contain_text(t("en", "ToRemote"))
        expect(files_pane).to_contain_text("123456780")
        expect(files_pane).to_contain_text("4.00KB")
        expect(files_pane).to_contain_text(t("en", "ToLocal"))
        expect(files_pane).to_contain_text("01/10/2026")
        files_req = state.requests_for("org/audit_file/list", "GET")[-1]
        require(files_req["query"].get("org_id") == "2", "file audit request missing org_id")

        # Connections tab: formatted timestamps and type tags.
        audit.get_by_role("tab", name=t("en", "OrgAuditTabConnections"), exact=True).click()
        wait_path(page, "/org/audit", {"tab": "connections", "org_id": "2"})
        conn_pane = audit.locator(".el-tab-pane:visible")
        expect(conn_pane).to_contain_text("01/10/2026, 09:00:00 (UTC)")
        expect(conn_pane).to_contain_text("01/10/2026, 09:30:00 (UTC)")
        expect(conn_pane).to_contain_text("01/09/2026, 09:00:00 (UTC)")
        expect(conn_pane).to_contain_text("peer-a")
        expect(conn_pane).to_contain_text("clinic-laptop-01")
        conn_rows = table_rows(conn_pane)
        expect(conn_rows).to_have_count(2)
        expect(conn_rows.nth(0)).to_contain_text(t("en", "Common"))
        expect(conn_rows.nth(1)).to_contain_text(t("en", "File"))
        require(state.requests_for("org/audit_conn/list", "GET")[-1]["query"].get("org_id") == "2",
                "connection audit request missing org_id")

        # Login tab: user directory username ordering and #id fallback.
        audit.get_by_role("tab", name=t("en", "OrgAuditTabLogin"), exact=True).click()
        wait_path(page, "/org/audit", {"tab": "login", "org_id": "2"})
        login_pane = audit.locator(".el-tab-pane:visible")
        expect(login_pane).to_contain_text("webadmin")
        expect(login_pane).to_contain_text("alice")
        expect(login_pane).to_contain_text("#999")
        expect(login_pane).to_contain_text("123456780")
        expect(login_pane).to_contain_text("oauth")
        directory_req = state.requests_for("org/users", "GET")[-1]
        require(directory_req["query"].get("sort_by") == "username" and
                directory_req["query"].get("page_size") == "1000" and
                directory_req["query"].get("org_id") == "2",
                f"login user directory query changed: {directory_req['query']}")
        require(state.requests_for("org/login_log/list", "GET")[-1]["query"].get("org_id") == "2",
                "login audit request missing org_id")

        # Server audit tab: localized known labels, raw fallback, operators and context.
        audit.get_by_role("tab", name=t("en", "OrgAuditTabServer"), exact=True).click()
        wait_path(page, "/org/audit", {"tab": "server", "org_id": "2"})
        server_pane = audit.locator(".el-tab-pane:visible")
        rows = table_rows(server_pane)
        expect(rows).to_have_count(5)
        row_delete = rows.filter(has_text=t("en", "OrgAuditActionPeerDelete")).first
        expect(row_delete).to_contain_text("global.admin")
        expect(row_delete).to_contain_text("123456780")
        expect(row_delete).to_contain_text(t("en", "OrgAuditResultSuccess"))
        expect(row_delete).to_contain_text("reason=ok count=1")
        expect(row_delete).to_contain_text("0123456789abcdef0123456789abcdef")
        expect(rows.filter(has_text=t("en", "OrgAuditActionOrganizationSelect")).first).to_contain_text(
            t("en", "OrgAuditOperatorSystem"))
        row_failure = rows.filter(has_text=t("en", "OrgAuditActionOrganizationUserCreate")).first
        expect(row_failure).to_contain_text("#101")
        expect(row_failure).to_contain_text(t("en", "OrgAuditResultFailure"))
        row_raw = rows.filter(has_text="future_action").first
        expect(row_raw).to_contain_text("alice")
        expect(row_raw).to_contain_text("future_result")
        expect(row_raw).to_contain_text("custom=value boundary")
        row_partial = rows.filter(has_text=t("en", "OrgAuditActionPeerAssign")).first
        expect(row_partial).to_contain_text(t("en", "OrgAuditResultPartial"))
        expect(row_partial).to_contain_text("—")
        require(state.requests_for("org/server_audit/list", "GET")[-1]["query"].get("org_id") == "2",
                "server audit request missing org_id")
        # Read-only surface: no selection, delete, batch or export controls.
        require(audit.locator("input[type='checkbox']").count() == 0,
                "audit rendered selection checkboxes")
        require(audit.locator(".actions-toolbar").count() == 0,
                "audit rendered bulk action toolbar")
        text = audit.inner_text()
        for forbidden in ("Delete selected", "Delete Selected", "Export CSV", "Export"):
            require(forbidden not in text, f"audit exposed forbidden control text: {forbidden}")
        save_shot(page, "org-audit-server-1280x900-en-light")

        # All audit requests followed the global-admin selected org policy.
        org_id_policy = [req for req in state.requests if req["path"].startswith("org/")]
        require(all(req["query"].get("org_id") == "2" for req in org_id_policy),
                "an org audit request lost org_id=2")
        state.assert_query_policy()
        require(not errors, f"OrgAudit pageerror: {errors}")

    # Login tab directory failure keeps the list usable through the #ID fallback field.
    state = OrgMockAPI("org_admin")
    state.fail["org/users"] = (500, "directory failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/audit")
        audit = page.locator(".org-audit")
        expect(audit).to_be_visible()
        pane = audit.locator(".el-tab-pane:visible")
        expect(pane.locator(".el-alert--warning")).to_contain_text(
            t("en", "OrgAuditUserDirectoryUnavailable"))
        expect(pane).to_contain_text(t("en", "OrgAuditUserDirectoryFallback"))
        expect(table_rows(pane)).to_have_count(2)
        expect(table_rows(pane).first).to_contain_text("#102")
        filter_bar = pane.locator(".filter-bar")
        fallback_input = fill_field(filter_bar, t("en", "OrgAuditUserIdFallback"), "abc")
        error = pane.locator(".org-audit__field-error")
        expect(error).to_have_text(t("en", "OrgAuditUserIdInvalid"))
        expect(error).to_have_attribute("role", "alert")
        expect(error).to_have_attribute("id", "org-audit-user-id-fallback-error")
        require(fallback_input.get_attribute("aria-invalid") == "true",
                "invalid fallback input was not marked aria-invalid")
        require(fallback_input.get_attribute("aria-describedby") == "org-audit-user-id-fallback-error",
                "invalid fallback input was not described by the error")
        before_logins = len(state.requests_for("org/login_log/list", "GET"))
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        page.wait_for_timeout(200)
        require(len(state.requests_for("org/login_log/list", "GET")) == before_logins,
                "invalid fallback posted a login log request")
        expect(table_rows(pane)).to_have_count(2)

        fallback_input = fill_field(filter_bar, t("en", "OrgAuditUserIdFallback"), "102")
        expect(pane.locator(".org-audit__field-error")).to_have_count(0)
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(pane)).to_have_count(1)
        expect(table_rows(pane).first).to_contain_text("#102")
        require(state.requests_for("org/login_log/list", "GET")[-1]["query"].get("user_id") == "102",
                "login ID fallback did not filter the list")

        # Clearing the fallback returns to the normal unfiltered list.
        fill_field(filter_bar, t("en", "OrgAuditUserIdFallback"), "")
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(pane)).to_have_count(2)
        require("user_id" not in state.requests_for("org/login_log/list", "GET")[-1]["query"],
                "cleared fallback left a user filter in the query")
        state.assert_query_policy()
        require(not errors, f"OrgAudit directory fallback pageerror: {errors}")
    print("PASS OrgAudit: read-only tabs, deep link/query with org_id, file/connection formatting, server labels/operator/context, directory fallback", flush=True)


def verify_org_devices_flows(browser):
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(devices).to_be_visible()
        expect(devices.locator(".page-header h1")).to_have_text(t("en", "OrgDevices"))
        expect(table_rows(devices)).to_have_count(3)
        expect(devices.locator(".org-devices__snapshot")).to_contain_text("Presence snapshot:")
        default_query = state.requests_for("org/peer/list", "GET")[-1]["query"]
        require("match_state" not in default_query,
                f"default device catalog sent explicit match_state: {default_query}")
        user_dir = state.requests_for("org/users", "GET")[-1]["query"]
        require(user_dir.get("sort_by") == "username" and user_dir.get("page_size") == "1000",
                f"device owner directory query changed: {user_dir}")
        group_dir = state.requests_for("org/device_group/list", "GET")[-1]["query"]
        require(group_dir.get("sort_by") == "name" and group_dir.get("page_size") == "1000",
                f"device group directory query changed: {group_dir}")

        row1 = row_with(devices, "clinic-laptop-01")
        expect(row1).to_contain_text("alice")
        expect(row1).to_contain_text("Field Laptops")
        expect(row1).to_contain_text(t("en", "DeviceOnline"))
        expect(row1).to_contain_text(t("en", "PeerMatchStateMatched"))
        expect(row1).to_contain_text(t("en", "PeerStatusEnabled"))
        expect(row1).to_contain_text(t("en", "PeerAssignmentVerified"))
        row2 = row_with(devices, "field-tablet-02")
        expect(row2).to_contain_text("carol")
        expect(row2).to_contain_text("Clinic Desktops")
        expect(row2).to_contain_text(t("en", "DeviceOffline"))
        expect(row2).to_contain_text(t("en", "PeerStatusDisabled"))
        expect(row2).to_contain_text(t("en", "PeerAssignmentUnverified"))
        require(table_rows(devices).filter(has_text="quarantined-03").count() == 0,
                "default device catalog exposed a quarantined row")
        require(table_rows(devices).filter(has_text="gone-04").count() == 0,
                "default device catalog exposed a registration-gone row")
        row5 = row_with(devices, "unknown-owner-05")
        expect(row5).to_contain_text("#999")
        expect(row5).to_contain_text("#99")
        save_shot(page, "org-devices-list-1280x900-en-light")

        # Filters and reset control server query.
        filter_bar = devices.locator(".filter-bar")
        fill_field(filter_bar, t("en", "Hostname"), "clinic")
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(devices)).to_have_count(1)
        expect(table_rows(devices).first).to_contain_text("clinic-laptop-01")
        require(state.requests_for("org/peer/list", "GET")[-1]["query"].get("hostname") == "clinic",
                "hostname filter was not sent")
        filter_bar.get_by_role("button", name=t("en", "Reset"), exact=True).click()
        expect(table_rows(devices)).to_have_count(3)
        filter_snapshot = state.requests_for("org/peer/list", "GET")[-1]["query"]
        require("hostname" not in filter_snapshot, "reset kept hostname filter")
        choose_select(page, filter_bar, t("en", "Status"), t("en", "DeviceOffline"))
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(devices)).to_have_count(1)
        expect(table_rows(devices).first).to_contain_text("field-tablet-02")
        require(state.requests_for("org/peer/list", "GET")[-1]["query"].get("presence") == "offline",
                "presence filter was not sent")
        filter_bar.get_by_role("button", name=t("en", "Reset"), exact=True).click()
        expect(table_rows(devices)).to_have_count(3)

        # Catalog exclusion matches production: non-catalog rows need an explicit match_state filter.
        choose_select(page, filter_bar, t("en", "DeviceRegistrationState"),
                      t("en", "PeerMatchStateQuarantined"))
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        quarantined = row_with(devices, "quarantined-03")
        expect(table_rows(devices)).to_have_count(1)
        expect(quarantined).to_contain_text(t("en", "PeerMatchStateQuarantined"))
        expect(quarantined).to_contain_text("duplicate_guid")
        expect(quarantined).to_contain_text(t("en", "DashboardUnknown"))
        require(quarantined.locator(".row-actions__trigger").count() == 0,
                "quarantined device should not expose mutation actions")
        require(state.requests_for("org/peer/list", "GET")[-1]["query"].get("match_state") == "2",
                "quarantined filter did not request match_state=2")
        choose_select(page, filter_bar, t("en", "DeviceRegistrationState"),
                      t("en", "PeerMatchStateRegistrationGone"))
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        gone = row_with(devices, "gone-04")
        expect(table_rows(devices)).to_have_count(1)
        expect(gone).to_contain_text(t("en", "PeerMatchStateRegistrationGone"))
        require(gone.locator(".row-actions__trigger").count() == 0,
                "registration-gone device should not expose mutation actions")
        require(state.requests_for("org/peer/list", "GET")[-1]["query"].get("match_state") == "3",
                "registration-gone filter did not request match_state=3")
        filter_bar.get_by_role("button", name=t("en", "Reset"), exact=True).click()
        expect(table_rows(devices)).to_have_count(3)
        require("match_state" not in state.requests_for("org/peer/list", "GET")[-1]["query"],
                "reset kept match_state filter")

        # Detail drawer loading state (held request), fields, read-only content.
        detail_pattern = re.compile(r"/api/admin/org/peer/detail/1(?:\?.*)?$")
        held = []
        page.route(detail_pattern, lambda route: held.append(route))
        row_with(devices, "clinic-laptop-01").locator(".row-actions > .el-button").filter(
            has_text=t("en", "OrgDeviceDetails")).click()
        for _ in range(100):
            if held:
                break
            page.wait_for_timeout(10)
        require(held, "detail drawer request was not issued")
        drawer = page.locator(".el-drawer:visible")
        expect(drawer).to_be_visible()
        expect(drawer.locator(".el-drawer__title")).to_have_text(t("en", "OrgDeviceDetailTitle"))
        expect(drawer.locator(".org-device-detail")).to_have_attribute("aria-busy", "true")
        expect(drawer.locator(".org-device-detail [role='status']")).to_contain_text(t("en", "OrgDeviceLoading"))
        detail = copy.deepcopy(state.peers[ORG_DEFAULT_ID][0])
        detail["presence_snapshot_at"] = 1768035600
        held[0].fulfill(json={"code": 0, "data": detail})
        page.unroute(detail_pattern)
        detail_body = drawer.locator(".org-device-detail__list")
        expect(detail_body).to_be_visible()
        for value in ("123456780", "clinic-laptop-01", "Reception laptop", "alice",
                      "d2f1c0de-1111-2222-3333-444455556666", "192.0.2.10",
                      t("en", "PeerMatchStateMatched"), t("en", "PeerStatusEnabled"),
                      "Field Laptops", t("en", "PeerAssignmentVerified"),
                      "Primary reception workstation"):
            expect(detail_body).to_contain_text(value)
        expect(detail_body).to_contain_text("Presence snapshot:")
        require(drawer.locator("input, select, textarea").count() == 0,
                "device detail drawer rendered form controls")
        save_shot(page, "org-device-detail-1280x900-en-light")
        drawer.locator(".app-drawer__footer .el-button").click()
        expect(page.locator(".el-drawer:visible")).to_have_count(0)

        state.fail["org/peer/detail/1"] = (101, "Item not found.")
        row_with(devices, "clinic-laptop-01").locator(".row-actions > .el-button").filter(
            has_text=t("en", "OrgDeviceDetails")).click()
        drawer = page.locator(".el-drawer:visible")
        expect(drawer).to_be_visible()
        expect(drawer).to_contain_text(t("en", "OrgDeviceNotFound"))
        drawer.locator(".app-drawer__footer .el-button").click()
        expect(page.locator(".el-drawer:visible")).to_have_count(0)
        state.clear_fail("org/peer/detail/1")

        state.fail["org/peer/detail/1"] = (500, "detail failed")
        row_with(devices, "clinic-laptop-01").locator(".row-actions > .el-button").filter(
            has_text=t("en", "OrgDeviceDetails")).click()
        drawer = page.locator(".el-drawer:visible")
        expect(drawer).to_contain_text(t("en", "OrgDeviceDetailLoadFailed"))
        state.clear_fail("org/peer/detail/1")
        drawer.get_by_role("button", name=t("en", "Retry"), exact=True).click()
        expect(drawer.locator(".org-device-detail__list")).to_be_visible()
        drawer.locator(".app-drawer__footer .el-button").click()
        expect(page.locator(".el-drawer:visible")).to_have_count(0)

        # Assign owner + group; verify disabled owner option is disabled.
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        owner_item = form_item(dialog, t("en", "PeerAssignUser"))
        owner_item.locator(".el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        dropdown = page.locator(".el-select-dropdown:visible")
        disabled_option = dropdown.locator(".el-select-dropdown__item").filter(
            has_text=t("en", "OrgDeviceOwnerBlockedOption", {"username": "bob"}))
        expect(disabled_option).to_have_class(re.compile(r"is-disabled"))
        page.keyboard.press("Escape")
        choose_select(page, dialog, t("en", "PeerAssignUser"), "carol")
        choose_select(page, dialog, t("en", "PeerAssignGroup"), "Clinic Desktops")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        assign_req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(assign_req == {"row_id": 1, "user_id": 104, "group_id": 22},
                f"owner+group assign payload changed: {assign_req}")
        updated_row1 = row_with(page.locator(".org-devices"), "clinic-laptop-01")
        expect(updated_row1).to_contain_text("carol")
        expect(updated_row1).to_contain_text("Clinic Desktops")

        # Verify-owner workflow on an unverified row names the current owner only.
        click_row_action(page, row_with(page.locator(".org-devices"), "field-tablet-02"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        verify_checkbox = dialog.locator(".el-checkbox").filter(has_text=t("en", "PeerAssignVerifyOwner"))
        expect(verify_checkbox).to_be_visible()
        expect(dialog).to_contain_text(t("en", "PeerAssignVerifyOwnerHint"))
        verify_checkbox.click()
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        verify_req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(verify_req == {"row_id": 2, "user_id": 104},
                f"verify-owner payload changed: {verify_req}")
        expect(row_with(page.locator(".org-devices"), "field-tablet-02")).to_contain_text(
            t("en", "PeerAssignmentVerified"))

        # No-change assign reports info and keeps the dialog open.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        before_assign = len(state.requests_for("org/peer/assign", "POST"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        toast(page, "info", t("en", "PeerAssignNoChanges"))
        require(len(state.requests_for("org/peer/assign", "POST")) == before_assign,
                "no-change assign posted a request")
        expect(dialog).to_be_visible()
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        # Status disable/enable confirmations and payloads.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"),
                         t("en", "DisableDevice"))
        box = confirm_message_box(page, message="123456780",
                                  confirm=t("en", "Confirm"), cancel=t("en", "Cancel"))
        expect(box).to_contain_text(t("en", "PeerStatusEnabled"))
        box.locator(".el-message-box__btns .el-button").first.click()
        require(len(state.requests_for("org/peer/status", "POST")) == 0, "cancelled status change posted")
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"),
                         t("en", "DisableDevice"))
        box = confirm_message_box(page, confirm=t("en", "Confirm"))
        box.locator(".el-message-box__btns .el-button").last.click()
        toast(page, "success", t("en", "PeerDisabled"))
        require(state.requests_for("org/peer/status", "POST")[-1]["body"] == {"row_id": 1, "status": 1},
                "disable status payload changed")
        expect(row_with(page.locator(".org-devices"), "clinic-laptop-01")).to_contain_text(
            t("en", "PeerStatusDisabled"))
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"),
                         t("en", "EnableDevice"))
        box = confirm_message_box(page, confirm=t("en", "Confirm"))
        box.locator(".el-message-box__btns .el-button").last.click()
        toast(page, "success", t("en", "PeerEnabled"))
        require(state.requests_for("org/peer/status", "POST")[-1]["body"] == {"row_id": 1, "status": 0},
                "enable status payload changed")
        expect(row_with(page.locator(".org-devices"), "clinic-laptop-01")).to_contain_text(
            t("en", "PeerStatusEnabled"))

        # Delete success removes the matched row from the default catalog;
        # its history row remains reachable through the registration-gone filter.
        click_row_action(page, row_with(page.locator(".org-devices"), "field-tablet-02"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgDeviceDeleteTitle"))
        expect(dialog).to_contain_text(t("en", "PeerDeleteConfirm", {"id": "123456781"}))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "PeerDeleteDone"))
        require(state.requests_for("org/peer/delete", "POST")[-1]["body"] == {"row_id": 2},
                "device delete payload changed")
        expect(table_rows(page.locator(".org-devices"))).to_have_count(2)
        require(table_rows(page.locator(".org-devices")).filter(has_text="field-tablet-02").count() == 0,
                "deleted device remained in the default catalog")
        filter_bar = page.locator(".org-devices .filter-bar")
        choose_select(page, filter_bar, t("en", "DeviceRegistrationState"),
                      t("en", "PeerMatchStateRegistrationGone"))
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(page.locator(".org-devices"))).to_have_count(2)
        deleted_row = row_with(page.locator(".org-devices"), "field-tablet-02")
        expect(deleted_row).to_contain_text(t("en", "PeerMatchStateRegistrationGone"))
        expect(deleted_row.locator(".row-actions__trigger")).to_have_count(0)
        expect(row_with(page.locator(".org-devices"), "gone-04")).to_be_visible()
        require(state.requests_for("org/peer/list", "GET")[-1]["query"].get("match_state") == "3",
                "deleted row history filter did not request match_state=3")
        filter_bar.get_by_role("button", name=t("en", "Reset"), exact=True).click()
        expect(table_rows(page.locator(".org-devices"))).to_have_count(2)

        state.peer_delete_result = "unknown"
        state.peer_delete_reason = "hbbs_unavailable"
        click_row_action(page, row_with(page.locator(".org-devices"), "unknown-owner-05"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgDeviceDeleteTitle"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        toast(page, "warning", t("en", "PeerDeleteUnknown"))
        expect(row_with(page.locator(".org-devices"), "unknown-owner-05")).to_contain_text("#999")
        state.peer_delete_result = "deleted"
        state.peer_delete_reason = ""

        # No create/import/export/connect/edit-metadata/bulk controls.
        header_buttons = devices.locator(".page-header button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())")
        require(header_buttons == [t("en", "Refresh")], f"unexpected device header controls: {header_buttons}")
        require(devices.locator("input[type='checkbox']").count() == 0, "device list has selection checkboxes")
        require(devices.locator(".actions-toolbar").count() == 0, "device list has bulk toolbar")
        text = devices.inner_text()
        for forbidden in ("Import", "Export", "Batch assign", "Batch Delete", "Connect", "Edit metadata"):
            require(forbidden not in text, f"device list exposed {forbidden!r}")
        save_shot(page, "org-devices-assign-actions-1280x900-en-light")
        state.assert_query_policy()
        require(not errors, f"OrgDevices pageerror: {errors}")
    print("PASS OrgDevices: list/filter/snapshot/presence, detail drawer loading/fields/errors, assign/verify, status, delete outcomes, no global controls", flush=True)


def verify_org_devices_directory_fallback(browser):
    state = OrgMockAPI("org_admin")
    state.fail["org/device_group/list"] = (402, "feature not included in the current license")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(table_rows(devices)).to_have_count(3)
        expect(devices.locator(".el-alert--warning").filter(
            has_text=t("en", "OrgErrorFeatureNotIncluded"))).to_be_visible()
        expect(devices).to_contain_text(t("en", "OrgDevicesGroupDirectoryFallback"))

        # Owner-only assign keeps the unchanged group omitted.
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        group_item = form_item(dialog, t("en", "PeerAssignGroup"))
        group_item.locator(".el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        option_texts = page.locator(".el-select-dropdown__item:visible").evaluate_all(
            "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")
        require(t("en", "PeerAssignClearGroup") in option_texts and "#21" in option_texts,
                f"failed group directory options changed: {option_texts}")
        require(not any(name in " ".join(option_texts) for name in ("Field Laptops", "Clinic Desktops", "Lab Terminals")),
                f"failed group directory still listed directory groups: {option_texts}")
        page.keyboard.press("Escape")
        expect(form_item(dialog, t("en", "OrgDeviceGroupIdFallback"))).to_be_visible()
        choose_select(page, dialog, t("en", "PeerAssignUser"), "carol")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "user_id": 104}, f"owner-only assign sent group_id: {req}")

        # Owner clear keeps unchanged group omitted.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        choose_select(page, dialog, t("en", "PeerAssignUser"), t("en", "PeerAssignUnassignUser"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "user_id": 0}, f"owner-clear assign sent group_id: {req}")

        # Explicit #id group fallback works; invalid fallback is blocked.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        fill_field(dialog, t("en", "OrgDeviceGroupIdFallback"), "22")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "group_id": 22}, f"explicit group fallback payload changed: {req}")

        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        fill_field(dialog, t("en", "OrgDeviceGroupIdFallback"), "bad")
        before = len(state.requests_for("org/peer/assign", "POST"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgDeviceGroupIdInvalid"))
        require(len(state.requests_for("org/peer/assign", "POST")) == before,
                "invalid group fallback still posted assign")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        # Clearing the group remains available without the directory.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        choose_select(page, dialog, t("en", "PeerAssignGroup"), t("en", "PeerAssignClearGroup"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "group_id": 0}, f"group clear payload changed: {req}")
        state.assert_query_policy()
        require(not errors, f"device group directory fallback pageerror: {errors}")

    # A generic 500 directory failure follows the same owner-only fallback path.
    state = OrgMockAPI("org_admin")
    state.fail["org/device_group/list"] = (500, "directory failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(devices.locator(".el-alert--warning").filter(
            has_text=t("en", "OrgDevicesGroupDirectoryUnavailable"))).to_be_visible()
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        choose_select(page, dialog, t("en", "PeerAssignUser"), "carol")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(state.requests_for("org/peer/assign", "POST")[-1]["body"] == {"row_id": 1, "user_id": 104},
                "generic directory failure blocked owner-only assign")
        state.assert_query_policy()
        require(not errors, f"device generic group directory failure pageerror: {errors}")

    # User-directory failure: clear/keep owner and group-only changes remain available.
    state = OrgMockAPI("org_admin")
    state.fail["org/users"] = (500, "directory failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(devices.locator(".el-alert--warning").filter(
            has_text=t("en", "OrgDevicesOwnerDirectoryUnavailable"))).to_be_visible()
        expect(devices).to_contain_text(t("en", "OrgDevicesOwnerDirectoryFallback"))
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        owner_item = form_item(dialog, t("en", "PeerAssignUser"))
        owner_item.locator(".el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        owner_options = page.locator(".el-select-dropdown__item:visible").evaluate_all(
            "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")
        require(t("en", "PeerAssignUnassignUser") in owner_options and "#102" in owner_options,
                f"failed owner directory options changed: {owner_options}")
        require(not any(name in " ".join(owner_options) for name in ("alice", "carol")),
                f"failed owner directory listed owners: {owner_options}")
        page.keyboard.press("Escape")
        expect(form_item(dialog, t("en", "OrgDeviceOwnerIdFallback"))).to_be_visible()
        choose_select(page, dialog, t("en", "PeerAssignGroup"), "Lab Terminals")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "group_id": 23}, f"group-only change sent user_id: {req}")

        # Clearing the owner with the group unchanged omits group_id.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        choose_select(page, dialog, t("en", "PeerAssignUser"), t("en", "PeerAssignUnassignUser"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "user_id": 0}, f"owner clear sent group_id or wrong body: {req}")

        # Explicit owner fallback and invalid-owner guard.
        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        fill_field(dialog, t("en", "OrgDeviceOwnerIdFallback"), "104")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        req = state.requests_for("org/peer/assign", "POST")[-1]["body"]
        require(req == {"row_id": 1, "user_id": 104}, f"explicit owner fallback payload changed: {req}")

        click_row_action(page, row_with(page.locator(".org-devices"), "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        fill_field(dialog, t("en", "OrgDeviceOwnerIdFallback"), "bad")
        before = len(state.requests_for("org/peer/assign", "POST"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgDeviceOwnerIdInvalid"))
        require(len(state.requests_for("org/peer/assign", "POST")) == before,
                "invalid owner fallback posted assign")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"device owner directory fallback pageerror: {errors}")

    # Directory retry keeps an entered #id fallback selectable when absent from the directory.
    state = OrgMockAPI("org_admin")
    state.fail["org/users"] = (500, "directory failed")
    state.fail["org/device_group/list"] = (500, "directory failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(table_rows(devices)).to_have_count(3)
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        fill_field(dialog, t("en", "OrgDeviceOwnerIdFallback"), "888")
        fill_field(dialog, t("en", "OrgDeviceGroupIdFallback"), "77")
        state.clear_fail("org/users")
        state.clear_fail("org/device_group/list")
        owner_item = form_item(dialog, t("en", "PeerAssignUser"))
        owner_item.get_by_role("button", name=t("en", "Refresh"), exact=True).click()
        expect(owner_item).to_contain_text("#888")
        group_item = form_item(dialog, t("en", "PeerAssignGroup"))
        group_item.get_by_role("button", name=t("en", "Refresh"), exact=True).click()
        expect(group_item).to_contain_text("#77")
        expect(dialog.locator(".el-form-item__label").filter(
            has_text=t("en", "OrgDeviceOwnerIdFallback"))).to_have_count(0)
        expect(dialog.locator(".el-form-item__label").filter(
            has_text=t("en", "OrgDeviceGroupIdFallback"))).to_have_count(0)
        owner_item.locator(".el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        owner_options = page.locator(".el-select-dropdown__item:visible").evaluate_all(
            "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")
        require("#888" in owner_options, f"retried owner fallback option missing: {owner_options}")
        page.keyboard.press("Escape")
        expect(page.locator(".el-select-dropdown:visible")).to_have_count(0)
        group_item.locator(".el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        group_options = page.locator(".el-select-dropdown__item:visible").evaluate_all(
            "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")
        require("#77" in group_options, f"retried group fallback option missing: {group_options}")
        page.keyboard.press("Escape")
        expect(page.locator(".el-select-dropdown:visible")).to_have_count(0)
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"device directory retry fallback pageerror: {errors}")
    print("PASS OrgDevices directory fallback: 402/500 group-directory owner-only assign/clear, explicit #id fallback, user-directory group-only/clear/fallback, retry keeps #id option", flush=True)


def verify_org_device_groups(browser):
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/device-groups")
        groups = page.locator(".org-device-groups")
        expect(groups).to_be_visible()
        expect(groups.locator(".page-header h1")).to_have_text(t("en", "OrgDeviceGroups"))
        expect(table_rows(groups)).to_have_count(3)
        expect(row_with(groups, "Field Laptops")).to_be_visible()
        expect(row_with(groups, "Clinic Desktops")).to_be_visible()
        expect(row_with(groups, "Lab Terminals")).to_be_visible()
        initial_query = state.requests_for("org/device_group/list", "GET")[-1]["query"]
        require(initial_query.get("sort_by") == "name" and initial_query.get("sort_order") == "asc",
                f"device group default sort changed: {initial_query}")
        require(not groups.locator("input[type='checkbox']").count() and
                not groups.locator(".actions-toolbar").count(),
                "device groups rendered bulk/global selection controls")
        header_buttons = groups.locator(".page-header button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())")
        require(header_buttons == [t("en", "Refresh"), t("en", "Create")],
                f"device group header actions changed: {header_buttons}")

        # Filter reset restores all rows.
        filter_bar = groups.locator(".filter-bar")
        fill_field(filter_bar, t("en", "Name"), "Lab")
        filter_bar.get_by_role("button", name=t("en", "Filter"), exact=True).click()
        expect(table_rows(groups)).to_have_count(1)
        expect(table_rows(groups).first).to_contain_text("Lab Terminals")
        require(state.requests_for("org/device_group/list", "GET")[-1]["query"].get("name") == "Lab",
                "device group name filter not sent")
        filter_bar.get_by_role("button", name=t("en", "Reset"), exact=True).click()
        expect(table_rows(groups)).to_have_count(3)

        # Server sort toggles order.
        name_header = groups.locator(".el-table__header-wrapper th.is-sortable").filter(
            has_text=t("en", "Name")).first
        name_header.locator(".caret-wrapper").click()
        wait_until(page, lambda: state.requests_for("org/device_group/list", "GET")[-1]["query"].get(
            "sort_order") == "desc", "device group sort did not toggle to descending")
        expect(table_rows(groups).first).to_contain_text("Lab Terminals")

        # Create dialog: client validation trim/duplicate, then trimmed create.
        groups.locator(".page-header").get_by_role("button", name=t("en", "Create"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        create_before = len(state.requests_for("org/device_group/create", "POST"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(form_item(dialog, t("en", "Name"))).to_contain_text(t("en", "OrgDeviceGroupNameRequired"))
        fill_field(dialog, t("en", "Name"), "  Field Laptops  ")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(form_item(dialog, t("en", "Name"))).to_contain_text(t("en", "OrgDeviceGroupNameDuplicate"))
        require(len(state.requests_for("org/device_group/create", "POST")) == create_before,
                "invalid device group name posted a create")
        fill_field(dialog, t("en", "Name"), "  New Lab  ")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        create_req = state.requests_for("org/device_group/create", "POST")[-1]["body"]
        require(create_req == {"name": "New Lab"}, f"device group create body changed: {create_req}")
        expect(table_rows(groups)).to_have_count(4)
        new_row = row_with(groups, "New Lab")

        # Edit loads detail, saves update; missing detail shows not-found state.
        new_row.locator(".row-actions > .el-button").filter(has_text=t("en", "Edit")).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupEditTitle"))
        expect(dialog.locator(".org-device-groups__form")).to_be_visible()
        expect(form_item(dialog, t("en", "Name")).locator("input")).to_have_value("New Lab")
        require(state.requests_for("org/device_group/detail/24", "GET"),
                "edit did not load device group detail")
        fill_field(dialog, t("en", "Name"), "Renamed Lab")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        update_req = state.requests_for("org/device_group/update", "POST")[-1]["body"]
        require(update_req == {"id": 24, "name": "Renamed Lab"},
                f"device group update body changed: {update_req}")
        expect(row_with(groups, "Renamed Lab")).to_be_visible()

        state.fail["org/device_group/detail/21"] = (101, "Item not found.")
        row_with(groups, "Field Laptops").locator(".row-actions > .el-button").filter(
            has_text=t("en", "Edit")).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupEditTitle"))
        expect(dialog).to_contain_text(t("en", "OrgDeviceGroupNotFound"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.clear_fail("org/device_group/detail/21")

        # Delete confirm names group + effect warning; cancel; confirm removes.
        click_row_action(page, row_with(groups, "Renamed Lab"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupDeleteTitle"))
        expect(dialog).to_contain_text(t("en", "OrgDeviceGroupDeleteConfirm", {"name": "Renamed Lab"}))
        expect(dialog).to_contain_text(t("en", "OrgDeviceGroupDeleteHelp"))
        delete_before = len(state.requests_for("org/device_group/delete", "POST"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(len(state.requests_for("org/device_group/delete", "POST")) == delete_before,
                "cancelled group delete posted")
        click_row_action(page, row_with(groups, "Renamed Lab"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupDeleteTitle"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        delete_req = state.requests_for("org/device_group/delete", "POST")[-1]["body"]
        require(delete_req == {"id": 24, "name": "Renamed Lab"},
                f"device group delete body changed: {delete_req}")
        expect(table_rows(groups)).to_have_count(3)
        expect(table_rows(groups).filter(has_text="Renamed Lab")).to_have_count(0)

        # Expired license 402 on create is localized and keeps the dialog open.
        state.fail["org/device_group/create"] = (402, "license expired")
        groups.locator(".page-header").get_by_role("button", name=t("en", "Create"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        fill_field(dialog, t("en", "Name"), "Blocked by license")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgErrorLicenseExpired"))
        expect(table_rows(groups)).to_have_count(3)
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.clear_fail("org/device_group/create")

        # No global user-group calls or bulk controls.
        require(not [req for req in state.requests if req["path"].startswith("group/")],
                "org device group view called global group endpoint")
        save_shot(page, "org-device-groups-1280x900-en-light")
        state.assert_query_policy()
        require(not errors, f"OrgDeviceGroups pageerror: {errors}")

    # Pagination fetches page 2 from the server.
    state = OrgMockAPI("org_admin")
    state.device_groups[ORG_DEFAULT_ID] = [
        {"id": 100 + index, "organization_id": ORG_DEFAULT_ID,
         "name": f"Group {index:02d}", "created_at": "2026-01-03T09:00:00Z",
         "updated_at": "2026-01-10T09:00:00Z"}
        for index in range(1, 13)
    ]
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/device-groups")
        groups = page.locator(".org-device-groups")
        expect(table_rows(groups)).to_have_count(10)
        expect(groups.locator(".list-footer__count")).to_contain_text("12")
        groups.locator(".el-pagination .btn-next").click()
        wait_until(page, lambda: state.requests_for("org/device_group/list", "GET")[-1]["query"].get("page") == "2",
                   "device group pagination did not request page 2")
        expect(table_rows(groups)).to_have_count(2)
        expect(table_rows(groups).filter(has_text="Group 11")).to_have_count(1)
        expect(table_rows(groups).filter(has_text="Group 12")).to_have_count(1)
        require(not errors, f"OrgDeviceGroups pagination pageerror: {errors}")

    # Empty state offers Create and opens the dialog.
    state = OrgMockAPI("org_admin")
    state.device_groups[ORG_DEFAULT_ID] = []
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/device-groups")
        groups = page.locator(".org-device-groups")
        empty = groups.locator(".empty-state")
        expect(empty).to_be_visible()
        expect(empty).to_contain_text(t("en", "OrgDeviceGroupsEmptyTitle"))
        expect(empty).to_contain_text(t("en", "OrgDeviceGroupsEmptyHelp"))
        empty.get_by_role("button", name=t("en", "Create"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(not errors, f"OrgDeviceGroups empty pageerror: {errors}")
    print("PASS OrgDeviceGroups: list/filter/sort/pagination, create/edit/delete, validation, expired 402, empty state, no global/bulk controls", flush=True)


def verify_responsive_keyboard_localization(browser):
    # Narrow viewport overflow sweep across all org views.
    for viewport in ((390, 844), (768, 900), (640, 400)):
        state = OrgMockAPI("org_admin")
        with org_page(browser, state, viewport=viewport) as (page, errors):
            goto(page, "/org")
            expect(page.locator(".org-home .org-stat-value").first).to_be_visible()
            checks = [
                ("/org", lambda: expect(page.locator(".org-home .org-stat-value").first).to_be_visible()),
                ("/org/users", lambda: expect(table_rows(page.locator(".org-users"))).to_have_count(5)),
                ("/org/users/add", lambda: expect(page.locator(".org-user-form")).to_be_visible()),
                ("/org/license", lambda: expect(page.locator(".org-license .org-quota-table")).to_be_visible()),
                ("/org/audit", lambda: expect(table_rows(page.locator(".org-audit"))).to_have_count(2)),
                ("/org/devices", lambda: expect(table_rows(page.locator(".org-devices"))).to_have_count(3)),
                ("/org/device-groups", lambda: expect(table_rows(page.locator(".org-device-groups"))).to_have_count(3)),
            ]
            for index, (route, ready) in enumerate(checks):
                if index > 0:
                    spa(page, route)
                ready()
                overflow = check_no_overflow(page)
                require(overflow["page"] <= 1 and overflow["main"] <= 1,
                        f"{viewport}: {route} horizontal overflow {overflow}")
                header = page.locator(".page-header h1").first
                expect(header).to_be_visible()
                header_box = header.bounding_box()
                require(header_box is not None and header_box["x"] >= 0 and
                        header_box["x"] + header_box["width"] <= viewport[0] + 1,
                        f"{viewport}: {route} header clipped {header_box}")
            if viewport == (390, 844):
                groups = page.locator(".org-device-groups")
                groups.locator(".page-header").get_by_role(
                    "button", name=t("en", "Create"), exact=True).click()
                dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
                box = dialog.bounding_box()
                require(box is not None and box["x"] >= 0 and box["y"] >= 0 and
                        box["x"] + box["width"] <= viewport[0] + 1 and
                        box["y"] + box["height"] <= viewport[1] + 1,
                        f"{viewport}: device group dialog outside viewport {box}")
                dialog.locator(".app-dialog__footer .el-button").first.click()
                expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
                save_shot(page, "org-device-groups-390x844-en-light")
            require(not errors, f"{viewport} responsive pageerror: {errors}")

    # Keyboard activation, focus wrap and restore for dialog and drawer.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/device-groups")
        groups = page.locator(".org-device-groups")
        expect(table_rows(groups)).to_have_count(3)
        create = groups.locator(".page-header").get_by_role(
            "button", name=t("en", "Create"), exact=True)
        create.focus()
        expect(create).to_be_focused()
        page.keyboard.press("Enter")
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        require(dialog.evaluate("el => el.contains(document.activeElement)"),
                "dialog did not receive focus after keyboard open")
        close = dialog.locator(".el-dialog__headerbtn")
        footer_buttons = dialog.locator(".app-dialog__footer .el-button")
        expect(footer_buttons).to_have_count(2)
        close.focus()
        page.keyboard.press("Shift+Tab")
        expect(footer_buttons.last).to_be_focused()
        page.keyboard.press("Tab")
        expect(close).to_be_focused()
        input_el = form_item(dialog, t("en", "Name")).locator("input")
        input_el.focus()
        page.keyboard.type("Keyboard Group")
        for _ in range(6):
            if page.evaluate("() => (document.activeElement?.innerText || '').trim()") == t("en", "Create"):
                break
            page.keyboard.press("Tab")
        require(page.evaluate("() => (document.activeElement?.innerText || '').trim()") == t("en", "Create"),
                "keyboard tab did not reach dialog Create action")
        page.keyboard.press("Enter")
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        require(state.requests_for("org/device_group/create", "POST")[-1]["body"] == {
            "name": "Keyboard Group"}, "keyboard create payload changed")
        expect(row_with(groups, "Keyboard Group")).to_be_visible()
        expect(create).to_be_focused()

        # Escape closes and restores the trigger.
        page.keyboard.press("Enter")
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        page.keyboard.press("Escape")
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        expect(create).to_be_focused()

        # Drawer read-only focus containment and trigger restoration.
        spa(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(table_rows(devices)).to_have_count(3)
        details = row_with(devices, "clinic-laptop-01").locator(".row-actions > .el-button").first
        expect(details).to_have_text(t("en", "OrgDeviceDetails"))
        details.focus()
        expect(details).to_be_focused()
        page.keyboard.press("Enter")
        drawer = page.locator(".el-drawer:visible")
        expect(drawer.locator(".el-drawer__title")).to_have_text(t("en", "OrgDeviceDetailTitle"))
        expect(drawer.locator(".org-device-detail__list")).to_be_visible()
        wait_until(page, lambda: drawer.evaluate("el => el.contains(document.activeElement)"),
                   "drawer did not receive focus")
        close_btn = drawer.locator(".el-drawer__close-btn")
        close_btn.focus()
        page.keyboard.press("Shift+Tab")
        require(drawer.evaluate("el => el.contains(document.activeElement)"),
                "drawer focus escaped on reverse tab wrap")
        page.keyboard.press("Tab")
        require(drawer.evaluate("el => el.contains(document.activeElement)"),
                "drawer focus escaped on tab")
        page.keyboard.press("Escape")
        expect(page.locator(".el-drawer:visible")).to_have_count(0)
        expect(row_with(devices, "clinic-laptop-01").locator(
            ".row-actions > .el-button").first).to_be_focused()
        require(not errors, f"keyboard/drawer pageerror: {errors}")

    # Russian and Chinese key flows use localized labels and messages.
    for lang in ("ru", "zh-CN"):
        state = OrgMockAPI("org_admin")
        with org_page(browser, state, lang=lang) as (page, errors):
            goto(page, "/org/users")
            users = page.locator(".org-users")
            expect(table_rows(users)).to_have_count(5)
            expect(users.locator(".page-header h1")).to_have_text(t(lang, "OrgUsers"))
            expect(users.locator(".page-header").get_by_role(
                "link", name=t(lang, "OrgUsersAddMember"), exact=True)).to_be_visible()
            expect(page.locator(".app-left [data-menu-group='MenuOrganization']").first).to_contain_text(
                t(lang, "Organization"))
            click_row_action(page, row_with(users, "carol"), t(lang, "Delete"))
            dialog = dialog_locator(page, t(lang, "OrgUserDeleteTitle"))
            expect(dialog).to_contain_text(t(lang, "OrgUserDeleteDisable"))
            expect(dialog).to_contain_text(t(lang, "OrgUserDeletePermanent"))
            expect(dialog).to_contain_text(t(lang, "OrgUserDeleteDisableHelp"))
            expect(dialog.locator(".app-dialog__footer .el-button").last).to_have_text(
                t(lang, "OrgUserDeleteDisable"))
            expect(dialog.locator(".app-dialog__footer .el-button").first).to_have_text(t(lang, "Cancel"))
            dialog.locator(".app-dialog__footer .el-button").first.click()
            expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

            spa(page, "/org/audit")
            audit = page.locator(".org-audit")
            expect(audit).to_be_visible()
            expect(audit.locator("[role='tablist']")).to_have_attribute(
                "aria-label", t(lang, "OrgAuditTabsLabel"))
            expect(audit.get_by_role("tab")).to_have_text([
                t(lang, "OrgAuditTabLogin"), t(lang, "OrgAuditTabConnections"),
                t(lang, "OrgAuditTabFiles"), t(lang, "OrgAuditTabServer"),
            ])
            expect(audit).to_contain_text(t(lang, "OrgAuditReadOnlyNotice"))

            spa(page, "/org/device-groups")
            groups = page.locator(".org-device-groups")
            expect(table_rows(groups)).to_have_count(3)
            groups.locator(".page-header").get_by_role(
                "button", name=t(lang, "Create"), exact=True).click()
            dialog = dialog_locator(page, t(lang, "OrgDeviceGroupCreateTitle"))
            dialog.locator(".app-dialog__footer .el-button").last.click()
            expect(form_item(dialog, t(lang, "Name"))).to_contain_text(
                t(lang, "OrgDeviceGroupNameRequired"))
            expect(dialog.locator(".app-dialog__footer .el-button").first).to_have_text(t(lang, "Cancel"))
            dialog.locator(".app-dialog__footer .el-button").first.click()
            expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

            spa(page, "/org/license")
            license_view = page.locator(".org-license")
            expect(license_view.locator(".org-quota-table")).to_be_visible()
            expect(license_view.locator(".page-header h1")).to_have_text(t(lang, "OrgLicense"))
            expect(license_view).to_contain_text(t(lang, "OrgLicenseReadOnlyNotice"))
            expect(license_view).to_contain_text(t(lang, "LicenseStateValid"))
            save_shot(page, f"org-license-{lang}-1280x900-light")

            if lang == "zh-CN":
                spa(page, "/org/devices")
                devices = page.locator(".org-devices")
                expect(table_rows(devices)).to_have_count(3)
                row_with(devices, "clinic-laptop-01").locator(".row-actions > .el-button").first.click()
                drawer = page.locator(".el-drawer:visible")
                expect(drawer.locator(".el-drawer__title")).to_have_text(t(lang, "OrgDeviceDetailTitle"))
                expect(drawer.locator(".app-drawer__footer .el-button")).to_have_text(t(lang, "Close"))
                drawer.locator(".app-drawer__footer .el-button").click()
                expect(page.locator(".el-drawer:visible")).to_have_count(0)
            require(not errors, f"{lang} localization pageerror: {errors}")
    print("PASS responsive/keyboard/localization: 390/768/640 views, dialog/drawer focus, keyboard dialog, ru/zh-CN labels", flush=True)


def verify_organizations_management_lifecycle(browser):
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/organizations")
        view = page.locator(".organizations")
        expect(view).to_be_visible()
        expect(view.locator(".page-header h1")).to_have_text(t("en", "OrganizationManagement"))
        expect(view.locator(".page-header")).to_contain_text(t("en", "OrganizationsHelp"))

        # Global Organizations section sits between Users and groups and Address Book.
        entries = menu_top_entries(page)
        org_index = next(index for index, entry in enumerate(entries)
                         if entry["route"] == "OrganizationList" or entry["group"] == "AdminOrganizations")
        users_index = next(index for index, entry in enumerate(entries)
                           if entry["group"] == "MenuUsersAndGroups")
        address_index = next(index for index, entry in enumerate(entries)
                             if entry["group"] == "MenuAddressBook")
        require(users_index < org_index < address_index,
                f"Organizations menu placement changed: {entries}")
        require(entries[org_index]["text"] == t("en", "Organizations"),
                f"Organizations menu label changed: {entries[org_index]}")

        # Management menu navigation and deep link keep /admin/organization/* org_id-free.
        page.locator(".app-left [data-menu-route='OrganizationList']").click()
        wait_path(page, "/admin/organizations")
        spa(page, "/admin/organizations?org_id=2")
        wait_until(page, lambda: "org_id" not in current_query(page),
                   "management route kept org_id in the URL")
        wait_path(page, "/admin/organizations")

        rows = view.locator(".el-table__body-wrapper tbody tr")
        expect(rows).to_have_count(5)
        expect(view.locator(".list-footer__count")).to_contain_text("5")
        row2 = row_with(view, "#2")
        expect(row2).to_contain_text("Acme Health")
        expect(row2).to_contain_text(t("en", "OrganizationsStatusEnabled"))
        expect(row2).to_contain_text("5")
        row2_actions = all_row_action_labels(page, row2)
        require(row2_actions == [
            t("en", "Edit"), t("en", "OrganizationsDisableAction")],
            f"enabled organization actions changed: {row2_actions}")
        require("Delete" not in row2_actions, "enabled organization exposed Delete")
        row3 = row_with(view, "#3")
        expect(row3).to_contain_text("Beta Operations")
        expect(row3).to_contain_text(t("en", "OrganizationsUnlimited"))
        row5 = row_with(view, "#5")
        expect(row5).to_contain_text("Disabled Clinic")
        expect(row5).to_contain_text(t("en", "OrganizationsStatusDisabled"))
        row5_actions = all_row_action_labels(page, row5)
        require(row5_actions == [
            t("en", "Edit"), t("en", "OrganizationsEnableAction"), t("en", "Delete")],
            f"disabled organization actions changed: {row5_actions}")

        # Create validation, duplicate-submit guard and success refresh.
        view.locator(".page-header").get_by_role(
            "button", name=t("en", "OrganizationsCreate"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrganizationsCreateTitle"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(form_item(dialog, t("en", "OrganizationsName")).locator(
            ".el-form-item__error")).to_contain_text(t("en", "OrganizationsNameRequired"))
        fill_field(dialog, t("en", "OrganizationsName"), "   ")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(form_item(dialog, t("en", "OrganizationsName")).locator(
            ".el-form-item__error")).to_contain_text(t("en", "OrganizationsNameRequired"))
        fill_field(dialog, t("en", "OrganizationsName"), "North Clinic")
        fill_field(dialog, t("en", "OrganizationsSeatLimit"), "-1")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(form_item(dialog, t("en", "OrganizationsSeatLimit")).locator(
            ".el-form-item__error")).to_contain_text(t("en", "OrganizationsSeatLimitInvalid"))
        fill_field(dialog, t("en", "OrganizationsSeatLimit"), "1.5")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(form_item(dialog, t("en", "OrganizationsSeatLimit")).locator(
            ".el-form-item__error")).to_contain_text(t("en", "OrganizationsSeatLimitInvalid"))
        fill_field(dialog, t("en", "OrganizationsSeatLimit"), "12")
        create_pattern = re.compile(r"/api/admin/organization/create(?:\?.*)?$")
        held = []
        page.route(create_pattern, lambda route: held.append(route))
        create_button = dialog.locator(".app-dialog__footer .el-button").last
        create_button.click()
        wait_until(page, lambda: bool(held), "organization create request was not issued")
        expect(create_button).to_be_disabled()
        dialog.locator("form").evaluate("el => el.requestSubmit()")
        page.wait_for_timeout(100)
        require(len(held) == 1, f"duplicate submit issued extra create requests: {len(held)}")
        route = held[0]
        state(route)
        page.unroute(create_pattern)
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "OrganizationsCreateSuccess"))
        create_req = state.requests_for("organization/create", "POST")[-1]["body"]
        require(create_req == {"name": "North Clinic", "seat_limit": 12},
                f"organization create payload changed: {create_req}")
        expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(6)
        row7 = row_with(view, "#7")
        expect(row7).to_contain_text("North Clinic")
        expect(row7).to_contain_text(t("en", "OrganizationsStatusEnabled"))
        require(any(event["action"] == "organization_create" and event["object_id"] == "7"
                    for event in state.audit_events), "organization create audit missing")

        # Edit loads fresh detail, omits unchanged values, saves, and maps errors inline.
        org3 = next(org for org in state.organizations if int(org["id"]) == 3)
        org3["name"] = "Beta Operations Fresh"
        org3["seat_limit"] = 9
        click_row_action(page, row_with(view, "#3"), t("en", "Edit"))
        dialog = dialog_locator(page, t("en", "OrganizationsEditTitle"))
        expect(dialog.locator(".organizations__form")).to_be_visible()
        name_input = form_item(dialog, t("en", "OrganizationsName")).locator("input")
        seat_input = form_item(dialog, t("en", "OrganizationsSeatLimit")).locator("input")
        expect(name_input).to_have_value("Beta Operations Fresh")
        expect(seat_input).to_have_value("9")
        require(state.requests_for("organization/detail/3", "GET"),
                "edit dialog did not load fresh detail")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        toast(page, "info", t("en", "OrganizationsNoChanges"))
        expect(dialog).to_be_visible()
        fill_field(dialog, t("en", "OrganizationsName"), "Beta Ops Renamed")
        fill_field(dialog, t("en", "OrganizationsSeatLimit"), "12")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "OrganizationsSaveSuccess"))
        update_req = state.requests_for("organization/update", "POST")[-1]["body"]
        require(update_req == {"id": 3, "name": "Beta Ops Renamed", "seat_limit": 12},
                f"organization update payload changed: {update_req}")
        expect(row_with(view, "#3")).to_contain_text("Beta Ops Renamed")
        expect(row_with(view, "#3")).to_contain_text("12")
        require(any(event["action"] == "organization_update" and event["object_id"] == "3"
                    for event in state.audit_events), "organization update audit missing")

        state.fail["organization/detail/2"] = (500, "detail failed")
        click_row_action(page, row_with(view, "#2"), t("en", "Edit"))
        dialog = dialog_locator(page, t("en", "OrganizationsEditTitle"))
        expect(dialog.locator(".el-alert--error")).to_contain_text(
            t("en", "OrganizationsDetailLoadFailed"))
        state.clear_fail("organization/detail/2")
        dialog.get_by_role("button", name=t("en", "Retry"), exact=True).click()
        expect(dialog.locator(".organizations__form")).to_be_visible()
        expect(form_item(dialog, t("en", "OrganizationsName")).locator("input")).to_have_value(
            "Acme Health")
        fill_field(dialog, t("en", "OrganizationsName"), "Acme Health Updated")
        state.fail["organization/update"] = (101, "organization name must be at most 128 characters")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrganizationsNameTooLong"))
        expect(form_item(dialog, t("en", "OrganizationsName")).locator("input")).to_have_value(
            "Acme Health Updated")
        state.clear_fail("organization/update")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        state.fail["organization/detail/6"] = (101, "Item not found.")
        click_row_action(page, row_with(view, "#6"), t("en", "Edit"))
        dialog = dialog_locator(page, t("en", "OrganizationsEditTitle"))
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrganizationsNotFound"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.clear_fail("organization/detail/6")

        # Disable keeps the target confirmation content, clears selection and
        # refreshes the switcher; then enable re-adds it.
        spa(page, "/org/users?org_id=2")
        expect(page.locator(".org-users")).to_be_visible()
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        spa(page, "/admin/organizations")
        expect(view).to_be_visible()
        expect(page.locator(".app-header .org-switcher")).to_contain_text("Acme Health #2")
        click_row_action(page, row_with(view, "#2"), t("en", "OrganizationsDisableAction"))
        dialog = dialog_locator(page, t("en", "OrganizationsDisableTitle"))
        expect(dialog).to_contain_text(
            t("en", "OrganizationsDisableConfirm", {"name": "Acme Health", "id": 2}))
        expect(dialog).to_contain_text(t("en", "OrganizationsDefaultOrgWarning"))
        expect(dialog.locator(".app-dialog__footer .el-button").last).to_have_text(
            t("en", "OrganizationsDisableAction"))
        expect(dialog.locator(".app-dialog__footer .el-button").first).to_have_text(t("en", "Cancel"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "OrganizationsDisableSuccess"))
        toast(page, "info", t("en", "OrganizationsSelectionCleared"))
        require(state.requests_for("organization/disable", "POST")[-1]["body"] == {"id": 2},
                "organization disable payload changed")
        row2 = row_with(view, "#2")
        expect(row2).to_contain_text(t("en", "OrganizationsStatusDisabled"))
        require(any(event["action"] == "organization_disable" and event["object_id"] == "2"
                    for event in state.audit_events), "organization disable audit missing")
        page.locator(".app-header .org-switcher .el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        option_texts = page.locator(".el-select-dropdown__item:visible").evaluate_all(
            "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")
        require(not any("Acme Health" in text and "#2" in text for text in option_texts),
                f"disabled organization stayed in switcher: {option_texts}")
        page.keyboard.press("Escape")
        require(any(req["query"].get("page_size") == "10000"
                    for req in state.requests_for("organization/list", "GET")),
                "management mutation did not refresh the all-pages switcher cache")

        # Lowest-id disabled organization maps the default-org delete rejection.
        click_row_action(page, row_with(view, "#2"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrganizationsDeleteTitle"))
        expect(dialog).to_contain_text(
            t("en", "OrganizationsDeleteConfirm", {"name": "Acme Health", "id": 2}))
        delete_input = form_item(
            dialog, t("en", "OrganizationsDeleteTypeName", {"name": "Acme Health"})).locator("input")
        delete_button = dialog.locator(".app-dialog__footer .el-button").last
        expect(delete_button).to_be_disabled()
        delete_input.fill("Acme")
        expect(delete_button).to_be_disabled()
        delete_input.fill("Acme Health")
        expect(delete_button).to_be_enabled()
        delete_button.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgErrorOrganizationDefault"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        click_row_action(page, row_with(view, "#2"), t("en", "OrganizationsEnableAction"))
        dialog = dialog_locator(page, t("en", "OrganizationsEnableTitle"))
        expect(dialog).to_contain_text(
            t("en", "OrganizationsEnableConfirm", {"name": "Acme Health", "id": 2}))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "OrganizationsEnableSuccess"))
        require(state.requests_for("organization/update", "POST")[-1]["body"] == {
            "id": 2, "status": 1}, "organization enable payload changed")
        expect(row_with(view, "#2")).to_contain_text(t("en", "OrganizationsStatusEnabled"))
        page.locator(".app-header .org-switcher .el-select__wrapper").click()
        expect(page.locator(".el-select-dropdown:visible")).to_be_visible()
        enabled_texts = page.locator(".el-select-dropdown__item:visible").evaluate_all(
            "els => els.map(el => (el.innerText || '').replace(/\\s+/g, ' ').trim())")
        require(any("Acme Health" in text and "#2" in text for text in enabled_texts),
                f"re-enabled organization missing from switcher: {enabled_texts}")
        page.keyboard.press("Escape")

        # Delete preconditions on a disabled org: extra user group, not empty,
        # enabled rejection, then success.
        contract_groups = state.groups[ORG_DISABLED_ID]
        state.groups[ORG_DISABLED_ID] = contract_groups + [{
            "id": 53, "organization_id": ORG_DISABLED_ID, "name": "Extra Group", "type": 3,
            "created_at": "2026-01-02T09:00:00Z", "updated_at": "2026-01-02T09:00:00Z",
        }]
        click_row_action(page, row_with(view, "#5"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrganizationsDeleteTitle"))
        expect(dialog).to_contain_text(
            t("en", "OrganizationsDeleteConfirm", {"name": "Disabled Clinic", "id": 5}))
        delete_input = form_item(
            dialog, t("en", "OrganizationsDeleteTypeName", {"name": "Disabled Clinic"})).locator("input")
        delete_button = dialog.locator(".app-dialog__footer .el-button").last
        delete_input.fill("Disabled Clinic")
        expect(delete_button).to_be_enabled()
        with page.expect_response(
                lambda response: response.request.method == "POST" and
                response.url.split("?")[0].endswith("/organization/delete")):
            delete_button.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(
            t("en", "OrgErrorOrganizationNotEmpty"))
        state.groups[ORG_DISABLED_ID] = contract_groups
        state.device_groups[ORG_DISABLED_ID] = [{
            "id": 501, "organization_id": ORG_DISABLED_ID, "name": "Blocking Group",
            "created_at": "2026-01-03T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z",
        }]
        with page.expect_response(
                lambda response: response.request.method == "POST" and
                response.url.split("?")[0].endswith("/organization/delete")):
            delete_button.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(
            t("en", "OrgErrorOrganizationNotEmpty"))
        state.device_groups[ORG_DISABLED_ID] = []
        state.fail["organization/delete"] = (101, "organization must be disabled before deletion")
        delete_button.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(
            t("en", "OrgErrorOrganizationDisabledFirst"))
        state.clear_fail("organization/delete")
        delete_button.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "OrganizationsDeleteSuccess"))
        require(state.requests_for("organization/delete", "POST")[-1]["body"] == {"id": 5},
                "organization delete payload changed")
        expect(view.locator(".el-table__body-wrapper tbody tr").filter(has_text="#5")).to_have_count(0)
        require(any(row["action"] == "organization_delete" and row["organization_id"] == 0
                    and row["object_id"] == "5" for row in state.server_audits),
                "organization delete audit output missing")

        # Deleting a selected disabled org clears the selection with a notice.
        spa(page, "/org/users?org_id=7")
        expect(page.locator(".org-users")).to_be_visible()
        spa(page, "/admin/organizations")
        expect(view).to_be_visible()
        for org in state.organizations:
            if int(org["id"]) == 7:
                org["status"] = 0
        view.locator(".page-header").get_by_role("button", name=t("en", "Refresh"), exact=True).click()
        row7 = view.locator(".el-table__body-wrapper tbody tr").filter(has_text="#7")
        expect(row7).to_contain_text(t("en", "OrganizationsStatusDisabled"))
        click_row_action(page, row7, t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrganizationsDeleteTitle"))
        form_item(
            dialog, t("en", "OrganizationsDeleteTypeName", {"name": "North Clinic"})).locator(
            "input").fill("North Clinic")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        toast(page, "success", t("en", "OrganizationsDeleteSuccess"))
        toast(page, "info", t("en", "OrganizationsSelectionCleared"))
        expect(view.locator(".el-table__body-wrapper tbody tr").filter(has_text="#7")).to_have_count(0)

        require(not errors, f"organizations management lifecycle pageerror: {errors}")
        state.assert_query_policy()
    print("PASS organizations management lifecycle: menu/list/create/edit/disable/enable/delete, guards, audit output", flush=True)


def verify_organizations_management_pagination_states(browser):
    state = OrgMockAPI("global_admin", organizations=org_management_organizations_fixture())
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/organizations")
        view = page.locator(".organizations")
        expect(view).to_be_visible()
        rows = view.locator(".el-table__body-wrapper tbody tr")
        expect(rows).to_have_count(10)
        expect(view.locator(".list-footer__count")).to_contain_text("12")
        expect(row_with(view, "#5")).to_contain_text(t("en", "OrganizationsStatusDisabled"))
        expect(row_with(view, "#3")).to_contain_text(t("en", "OrganizationsUnlimited"))
        first_query = state.requests_for("organization/list", "GET")[-1]["query"]
        require(first_query.get("page") == "1" and first_query.get("page_size") == "10",
                f"management list default query changed: {first_query}")
        view.locator(".el-pagination .btn-next").click()
        wait_until(page, lambda: state.requests_for("organization/list", "GET")[-1]["query"].get(
            "page") == "2", "management pagination did not request page 2")
        wait_path(page, "/admin/organizations", {"page": "2", "page_size": "10"})
        expect(rows).to_have_count(2)
        expect(row_with(view, "#12")).to_be_visible()
        expect(row_with(view, "#13")).to_be_visible()
        expect(row_with(view, "#13")).to_contain_text(t("en", "OrganizationsStatusDisabled"))
        state.assert_query_policy()
        require(not errors, f"organizations pagination pageerror: {errors}")

    # Initial error + retry, stale refresh warning, and empty state.
    state = OrgMockAPI("global_admin")
    state.fail["organization/list"] = (500, "list failed")
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/organizations")
        view = page.locator(".organizations")
        alert = view.locator(".organizations__error .el-alert")
        expect(alert).to_be_visible()
        expect(alert).to_have_attribute("role", "alert")
        expect(alert).to_contain_text(t("en", "OrganizationsLoadFailed"))
        expect(alert).to_contain_text(t("en", "OrganizationsRequestFailed"))
        state.clear_fail("organization/list")
        view.locator(".organizations__error").get_by_role(
            "button", name=t("en", "Retry"), exact=True).click()
        expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(5)
        state.fail["organization/list"] = (500, "refresh failed")
        view.locator(".page-header").get_by_role("button", name=t("en", "Refresh"), exact=True).click()
        stale = view.locator(".organizations__error .el-alert--warning")
        expect(stale).to_be_visible()
        expect(stale).to_contain_text(t("en", "OrganizationsRefreshFailed"))
        expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(5)
        state.clear_fail("organization/list")
        state.assert_query_policy()
        require(not errors, f"organizations error states pageerror: {errors}")

    state = OrgMockAPI("global_admin", organizations=[])
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/organizations")
        view = page.locator(".organizations")
        empty = view.locator(".empty-state")
        expect(empty).to_be_visible()
        expect(empty).to_contain_text(t("en", "OrganizationsEmptyTitle"))
        expect(empty).to_contain_text(t("en", "OrganizationsEmptyHelp"))
        empty.get_by_role("button", name=t("en", "OrganizationsCreate"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrganizationsCreateTitle"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"organizations empty state pageerror: {errors}")
    print("PASS organizations management pagination/states: 12-org pagination, disabled/unlimited, error/retry/stale, empty", flush=True)


def verify_organizations_management_permission_denied(browser):
    state = OrgMockAPI("global_admin")
    permission = t("en", "OrganizationsPermissionDenied")
    require(permission != t("en", "OrganizationsRequestFailed"),
            "permission-denied copy must differ from the generic request failure")
    with org_page(browser, state) as (page, errors):
        state.fail["organization/list"] = (403, "NoAccess")
        goto(page, "/admin/organizations")
        view = page.locator(".organizations")
        alert = view.locator(".organizations__error .el-alert")
        expect(alert).to_be_visible()
        expect(alert).to_contain_text(permission)
        state.clear_fail("organization/list")
        view.locator(".organizations__error").get_by_role(
            "button", name=t("en", "Retry"), exact=True).click()
        expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(5)

        state.fail["organization/detail/2"] = (403, "NoAccess")
        click_row_action(page, row_with(view, "#2"), t("en", "Edit"))
        dialog = dialog_locator(page, t("en", "OrganizationsEditTitle"))
        expect(dialog.locator(".el-alert--error")).to_contain_text(permission)
        state.clear_fail("organization/detail/2")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        view.locator(".page-header").get_by_role(
            "button", name=t("en", "OrganizationsCreate"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrganizationsCreateTitle"))
        fill_field(dialog, t("en", "OrganizationsName"), "Permission Test")
        state.fail["organization/create"] = (403, "NoAccess")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(permission)
        state.clear_fail("organization/create")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        click_row_action(page, row_with(view, "#2"), t("en", "Edit"))
        dialog = dialog_locator(page, t("en", "OrganizationsEditTitle"))
        expect(dialog.locator(".organizations__form")).to_be_visible()
        fill_field(dialog, t("en", "OrganizationsName"), "Permission Update")
        state.fail["organization/update"] = (403, "NoAccess")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(permission)
        state.clear_fail("organization/update")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        state.fail["organization/disable"] = (403, "NoAccess")
        click_row_action(page, row_with(view, "#2"), t("en", "OrganizationsDisableAction"))
        dialog = dialog_locator(page, t("en", "OrganizationsDisableTitle"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(permission)
        state.clear_fail("organization/disable")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        state.fail["organization/update"] = (403, "NoAccess")
        click_row_action(page, row_with(view, "#5"), t("en", "OrganizationsEnableAction"))
        dialog = dialog_locator(page, t("en", "OrganizationsEnableTitle"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(permission)
        state.clear_fail("organization/update")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        state.fail["organization/delete"] = (403, "NoAccess")
        click_row_action(page, row_with(view, "#5"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrganizationsDeleteTitle"))
        fill_field(dialog, t("en", "OrganizationsDeleteTypeName", {"name": "Disabled Clinic"}),
                   "Disabled Clinic")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(permission)
        state.clear_fail("organization/delete")
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        require(not errors, f"organizations permission denied pageerror: {errors}")
        state.assert_query_policy()
    print("PASS organizations management permission denied: list/detail/create/update/disable/enable/delete", flush=True)


def verify_organizations_management_access(browser):
    actors = [
        ("org_admin", "/org"), ("org_operator", "/org"), ("org_auditor", "/org"),
        ("org_member", "/my/info"), ("operator", "/dashboard"), ("auditor", "/dashboard"),
        ("flag_off_admin", "/dashboard"),
    ]
    for actor, landing in actors:
        state = OrgMockAPI(actor)
        with org_page(browser, state) as (page, errors):
            goto(page, "/" if landing == "/org" else "/dashboard")
            wait_path(page, landing)
            if landing == "/org":
                wait_org_home(page, "Acme Health")
            elif landing == "/my/info":
                expect(page.locator(".profile-page")).to_be_visible()
            else:
                expect(page.locator(".dashboard")).to_be_visible()
            entries = menu_top_entries(page)
            require(not any(entry["route"] == "OrganizationList" or
                            entry["group"] == "AdminOrganizations" or
                            entry["text"] == t("en", "Organizations") for entry in entries),
                    f"{actor} received global Organizations menu: {entries}")
            expect(page.locator(".app-left [data-menu-route='OrganizationList']")).to_have_count(0)
            goto(page, "/admin/organizations")
            expect(page.locator(".not-found-page")).to_be_visible()
            expect(page.locator(".organizations")).to_have_count(0)
            require(not [req for req in state.requests
                         if req["path"].startswith("organization/")],
                    f"{actor} called organization management APIs")
            if landing == "/org":
                assert_org_principal_requests(state, actor)
            state.assert_query_policy()
            require(not errors, f"{actor} management access pageerror: {errors}")
    print("PASS organizations management access: non-global roles and flag-off have no menu/route/API", flush=True)


def verify_org_roles_permissions(browser):
    # org_operator: OrgHome landing, limited menu, read-only users, device and device-group actions.
    state = OrgMockAPI("org_operator")
    with org_page(browser, state) as (page, errors):
        goto(page, "/")
        wait_path(page, "/org")
        home = wait_org_home(page, "Acme Health")
        menu_routes = page.locator(".app-left [data-menu-route]").evaluate_all(
            "els => els.map(el => el.dataset.menuRoute)")
        require([name for name in menu_routes if name.startswith("Org")] == [
            "OrgHome", "OrgUsers", "OrgDevices", "OrgDeviceGroups", "OrgLicense"],
            f"org_operator org menu changed: {menu_routes}")
        require(not page.locator(".app-header .org-switcher").count(),
                "org_operator rendered global switcher")
        expect(page.locator(".org-badge")).to_contain_text("Acme Health")
        expect(home.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgHomeAddMember"), exact=True)).to_have_count(0)
        expect(home.locator(".org-quick-link")).to_have_count(2)
        expect(home.locator(".org-quick-links")).to_contain_text(t("en", "OrgHomeLinkUsers"))
        expect(home.locator(".org-quick-links")).to_contain_text(t("en", "OrgHomeLinkDevices"))
        require(t("en", "OrgHomeLinkAudit") not in home.locator(".org-quick-links").inner_text(),
                "org_operator home exposed audit quick link")

        page.locator(".app-left [data-menu-route='OrgUsers']").click()
        wait_path(page, "/org/users")
        users = page.locator(".org-users")
        expect(users).to_be_visible()
        expect(table_rows(users)).to_have_count(5)
        notice = users.locator(".el-alert--info")
        expect(notice).to_be_visible()
        expect(notice).to_have_attribute("role", "status")
        expect(notice).to_contain_text(t("en", "OrgUsersReadOnlyNotice"))
        expect(users.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgUsersAddMember"), exact=True)).to_have_count(0)
        require(users.locator(".row-actions").count() == 0 and
                users.locator(".row-actions__trigger").count() == 0,
                "org_operator users list rendered row actions")
        require(users.locator(".el-table__header-wrapper th").filter(
            has_text=t("en", "Actions")).count() == 0,
            "org_operator users list rendered Actions column")
        spa(page, "/org/users/add")
        expect(page.locator(".not-found-page")).to_be_visible()
        spa(page, "/org/users/edit/102")
        expect(page.locator(".not-found-page")).to_be_visible()
        spa(page, "/org/audit")
        expect(page.locator(".not-found-page")).to_be_visible()

        spa(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(devices).to_be_visible()
        expect(table_rows(devices)).to_have_count(3)
        row1 = row_with(devices, "clinic-laptop-01")
        device_actions = all_row_action_labels(page, row1)
        for label in (t("en", "OrgDeviceDetails"), t("en", "DisableDevice"),
                      t("en", "Assign"), t("en", "Delete")):
            require(label in device_actions,
                    f"org_operator device action {label!r} missing: {device_actions}")
        click_row_action(page, row1, t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "DisableDevice"))
        box = confirm_message_box(page, confirm=t("en", "Confirm"))
        box.locator(".el-message-box__btns .el-button").first.click()
        expect(page.locator(".el-message-box:visible")).to_have_count(0)
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgDeviceDeleteTitle"))
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        spa(page, "/org/device-groups")
        groups = page.locator(".org-device-groups")
        expect(groups).to_be_visible()
        expect(table_rows(groups)).to_have_count(3)
        groups.locator(".page-header").get_by_role(
            "button", name=t("en", "Create"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        fill_field(dialog, t("en", "Name"), "Operator Lab")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        created = row_with(groups, "Operator Lab")
        click_row_action(page, created, t("en", "Edit"))
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupEditTitle"))
        expect(dialog.locator(".org-device-groups__form")).to_be_visible()
        expect(form_item(dialog, t("en", "Name")).locator("input")).to_have_value("Operator Lab")
        fill_field(dialog, t("en", "Name"), "Operator Lab 2")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        expect(row_with(groups, "Operator Lab 2")).to_be_visible()
        click_row_action(page, row_with(groups, "Operator Lab 2"), t("en", "Delete"))
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupDeleteTitle"))
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        expect(table_rows(groups)).to_have_count(3)
        spa(page, "/org/license")
        expect(page.locator(".org-license")).to_be_visible()
        assert_org_principal_requests(state, "org_operator")
        state.assert_query_policy()
        require(not errors, f"org_operator pageerror: {errors}")

    # org_auditor: read-only across users, devices, device groups; audit tabs work.
    state = OrgMockAPI("org_auditor")
    with org_page(browser, state) as (page, errors):
        goto(page, "/")
        wait_path(page, "/org")
        home = wait_org_home(page, "Acme Health")
        menu_routes = page.locator(".app-left [data-menu-route]").evaluate_all(
            "els => els.map(el => el.dataset.menuRoute)")
        require([name for name in menu_routes if name.startswith("Org")] == [
            "OrgHome", "OrgUsers", "OrgDevices", "OrgDeviceGroups", "OrgAudit", "OrgLicense"],
            f"org_auditor org menu changed: {menu_routes}")
        expect(home.locator(".org-quick-link")).to_have_count(3)
        expect(home.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgHomeAddMember"), exact=True)).to_have_count(0)

        spa(page, "/org/users")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        expect(users.locator(".el-alert--info")).to_contain_text(t("en", "OrgUsersReadOnlyNotice"))
        require(users.locator(".row-actions").count() == 0 and
                users.locator(".row-actions__trigger").count() == 0,
                "org_auditor users list rendered row actions")
        spa(page, "/org/users/edit/102")
        expect(page.locator(".not-found-page")).to_be_visible()

        spa(page, "/org/devices")
        devices = page.locator(".org-devices")
        expect(table_rows(devices)).to_have_count(3)
        row_actions = all_row_action_labels(page, row_with(devices, "clinic-laptop-01"))
        require(row_actions == [t("en", "OrgDeviceDetails")],
                f"org_auditor device actions changed: {row_actions}")
        require(devices.locator(".page-header button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())") == [t("en", "Refresh")],
            "org_auditor device view exposed header actions")

        spa(page, "/org/device-groups")
        groups = page.locator(".org-device-groups")
        expect(table_rows(groups)).to_have_count(3)
        require(groups.locator(".page-header button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())") == [t("en", "Refresh")],
            "org_auditor device groups exposed Create action")
        require(groups.locator(".row-actions > .el-button").count() == 0 and
                groups.locator(".row-actions__trigger").count() == 0,
                "org_auditor device groups rendered mutation actions")

        spa(page, "/org/audit")
        audit = page.locator(".org-audit")
        expect(audit).to_be_visible()
        expect(table_rows(audit)).to_have_count(2)
        for tab_key, expected_text in (
            ("OrgAuditTabConnections", "peer-a"),
            ("OrgAuditTabFiles", "report.pdf"),
            ("OrgAuditTabServer", t("en", "OrgAuditActionPeerDelete")),
        ):
            audit.get_by_role("tab", name=t("en", tab_key), exact=True).click()
            pane = audit.locator(".el-tab-pane:visible")
            expect(pane).to_contain_text(expected_text)
        require(audit.locator("input[type='checkbox']").count() == 0,
                "org_auditor audit view rendered selection controls")
        spa(page, "/org/license")
        expect(page.locator(".org-license")).to_be_visible()
        assert_org_principal_requests(state, "org_auditor")
        state.assert_query_policy()
        require(not errors, f"org_auditor pageerror: {errors}")

    # Global-admin selected org keeps every user/device/device-group action.
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users?org_id=2")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        add_link = users.locator(".page-header").get_by_role(
            "link", name=t("en", "OrgUsersAddMember"), exact=True)
        expect(add_link).to_be_visible()
        require("org_id=2" in (add_link.get_attribute("href") or ""),
                "global admin Add member lost selected org_id")
        user_actions = all_row_action_labels(page, row_with(users, "carol"))
        for label in (t("en", "Edit"), t("en", "ResetPassword"),
                      t("en", "OrgUserDisable"), t("en", "Delete")):
            require(label in user_actions,
                    f"global admin user action {label!r} missing: {user_actions}")
        spa(page, "/org/devices?org_id=2")
        devices = page.locator(".org-devices")
        expect(table_rows(devices)).to_have_count(3)
        admin_device_actions = all_row_action_labels(page, row_with(devices, "clinic-laptop-01"))
        for label in (t("en", "OrgDeviceDetails"), t("en", "Assign"), t("en", "Delete")):
            require(label in admin_device_actions,
                    f"global admin device action {label!r} missing: {admin_device_actions}")
        spa(page, "/org/device-groups?org_id=2")
        groups = page.locator(".org-device-groups")
        expect(table_rows(groups)).to_have_count(3)
        expect(groups.locator(".page-header").get_by_role(
            "button", name=t("en", "Create"), exact=True)).to_be_visible()
        admin_group_actions = all_row_action_labels(page, row_with(groups, "Field Laptops"))
        require(t("en", "Edit") in admin_group_actions and t("en", "Delete") in admin_group_actions,
                f"global admin device group actions missing: {admin_group_actions}")
        spa(page, "/org/users/add?org_id=2")
        form = user_form(page)
        role_item = form_item(form, t("en", "OrgUserRoleColumn"))
        labels = select_option_labels(page, role_item.locator(".el-select__wrapper"))
        require(labels == [
            t("en", "OrgRoleAdmin"), t("en", "OrgRoleOperator"),
            t("en", "OrgRoleAuditor"), t("en", "OrgRoleMember"),
        ], f"global admin assignable role options changed: {labels}")
        state.assert_query_policy()
        require(not errors, f"global admin selected org pageerror: {errors}")

    # Assignable role select options for org_admin add/edit; hidden without org.roles.assign.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users/add")
        form = user_form(page)
        role_item = form_item(form, t("en", "OrgUserRoleColumn"))
        add_labels = select_option_labels(page, role_item.locator(".el-select__wrapper"))
        expected_roles = [
            t("en", "OrgRoleAdmin"), t("en", "OrgRoleOperator"),
            t("en", "OrgRoleAuditor"), t("en", "OrgRoleMember"),
        ]
        require(add_labels == expected_roles,
                f"org_admin add role options changed: {add_labels}")
        spa(page, "/org/users/edit/102")
        wait_path(page, "/org/users/edit/102")
        expect(page.locator(".org-user-form-page .page-header h1")).to_have_text(t("en", "OrgUserEdit"))
        form = user_form(page)
        role_item = form_item(form, t("en", "OrgUserRoleColumn"))
        edit_labels = select_option_labels(page, role_item.locator(".el-select__wrapper"))
        require(edit_labels == expected_roles,
                f"org_admin edit role options changed: {edit_labels}")
        state.assert_query_policy()
        require(not errors, f"org_admin role select pageerror: {errors}")

    state = OrgMockAPI("org_admin")
    state.principal["org_permissions"] = [
        name for name in state.principal["org_permissions"] if name != "org.roles.assign"]
    state.principal.pop("org_assignable_roles", None)
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/users/edit/102")
        form = user_form(page)
        role_item = form_item(form, t("en", "OrgUserRoleColumn"))
        expect(role_item.locator(".org-user-form__role-value")).to_have_text(
            t("en", "OrgRoleMember"))
        expect(role_item.locator(".el-select__wrapper")).to_have_count(0)
        fill_field(form, t("en", "Nickname"), "Alice Roleless")
        form.locator(".org-user-form__footer").get_by_role(
            "button", name=t("en", "Save"), exact=True).click()
        wait_path(page, "/org/users")
        update_req = state.requests_for("org/users/update", "POST")[-1]["body"]
        require(update_req == {"id": 102, "nickname": "Alice Roleless"},
                f"roleless update sent role fields: {update_req}")
        assert_org_principal_requests(state, "org_admin without roles.assign")
        state.assert_query_policy()
        require(not errors, f"roleless edit pageerror: {errors}")
    print("PASS org roles/permissions: operator/auditor menus+read-only+actions, global admin selected org actions, assignable role select", flush=True)


def verify_stage6_mfa(browser):
    # org_admin policy-off warning uses org-admin wording once on portal pages.
    state = OrgMockAPI("org_admin")
    state.set_mfa_status({"required": False, "enabled": True, "configured": True})
    with org_page(browser, state) as (page, errors):
        goto(page, "/org")
        wait_org_home(page, "Acme Health")
        warning = page.locator(".mfa-warning")
        expect(warning).to_be_visible()
        expect(warning).to_contain_text(t("en", "MFASecurityWarning"))
        expect(warning).to_contain_text(t("en", "MFAOrgAdminPolicyOff"))
        require(t("en", "MFAAdminPolicyOff") not in warning.inner_text(),
                "org_admin warning used administrator policy wording")
        require(state.requests_for("user/2fa", "GET"),
                "org_admin warning did not fetch two-factor status")
        spa(page, "/org/users")
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        expect(page.locator(".mfa-warning")).to_have_count(1)
        expect(page.locator(".mfa-warning")).to_contain_text(t("en", "MFAOrgAdminPolicyOff"))
        assert_org_principal_requests(state, "org_admin MFA warning")
        state.assert_query_policy()
        require(not errors, f"org_admin policy-off warning pageerror: {errors}")

    # Not-enrolled org_admin is warned and linked to MyInfo.
    state = OrgMockAPI("org_admin")
    state.set_mfa_status({"required": True, "enabled": False, "configured": True})
    with org_page(browser, state) as (page, errors):
        goto(page, "/org")
        wait_org_home(page, "Acme Health")
        warning = page.locator(".mfa-warning")
        expect(warning).to_be_visible()
        expect(warning).to_contain_text(t("en", "MFAAccountNotEnabled"))
        account_link = warning.get_by_role("link", name=t("en", "AccountInfo"), exact=True)
        expect(account_link).to_be_visible()
        require("#/my/info" in (account_link.get_attribute("href") or ""),
                f"warning AccountInfo link target changed: {account_link.get_attribute('href')}")
        state.assert_query_policy()
        require(not errors, f"org_admin not-enrolled warning pageerror: {errors}")

    # MyInfo MfaSettings shows the org-admin required alert and hides disable.
    state = OrgMockAPI("org_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        settings = page.locator(".mfa-settings")
        expect(settings).to_be_visible()
        expect(settings).to_contain_text(t("en", "MFAEnabled"))
        expect(settings.locator(".el-alert--info")).to_contain_text(t("en", "MFAOrgAdminRequired"))
        require(settings.get_by_role("button", name=t("en", "MFADisable"), exact=True).count() == 0,
                "required org_admin MFA settings exposed disable control")
        expect(page.locator(".mfa-warning")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"org_admin MFA settings pageerror: {errors}")

    # Non-subject roles never show the administrative warning.
    for actor in ("org_operator", "org_auditor"):
        state = OrgMockAPI(actor)
        with org_page(browser, state) as (page, errors):
            goto(page, "/org")
            wait_org_home(page, "Acme Health")
            expect(page.locator(".mfa-warning")).to_have_count(0)
            require(not state.requests_for("user/2fa"),
                    f"{actor} fetched MFA status for warning")
            assert_org_principal_requests(state, actor)
            state.assert_query_policy()
            require(not errors, f"{actor} MFA warning pageerror: {errors}")
    state = OrgMockAPI("org_member")
    with org_page(browser, state) as (page, errors):
        goto(page, "/dashboard")
        wait_path(page, "/my/info")
        expect(page.locator(".profile-page")).to_be_visible()
        expect(page.locator(".mfa-warning")).to_have_count(0)
        expect(page.locator(".mfa-settings")).to_be_visible()
        require(page.get_by_text(t("en", "MFASecurityWarning"), exact=True).count() == 0,
                "org_member displayed administrative MFA warning")
        state.assert_query_policy()
        require(not errors, f"org_member MFA warning pageerror: {errors}")

    # Global admin warning wording remains unchanged flag-on and flag-off.
    for actor in ("global_admin", "flag_off_admin"):
        state = OrgMockAPI(actor)
        state.set_mfa_status({"required": False, "enabled": True, "configured": True},
                             subject="admin")
        with org_page(browser, state) as (page, errors):
            goto(page, "/dashboard")
            expect(page.locator(".dashboard")).to_be_visible()
            warning = page.locator(".mfa-warning")
            expect(warning).to_be_visible()
            expect(warning).to_contain_text(t("en", "MFASecurityWarning"))
            expect(warning).to_contain_text(t("en", "MFAAdminPolicyOff"))
            require(t("en", "MFAOrgAdminPolicyOff") not in warning.inner_text(),
                    f"{actor} warning used org-admin wording")
            state.assert_query_policy()
            require(not errors, f"{actor} admin warning pageerror: {errors}")

    # Required enrollment login flow: enrollment -> recovery codes -> re-login -> OrgHome.
    state = OrgMockAPI("org_admin", login_enrollment_required=True)
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        submit_password_login(page, "org.admin")
        card = login_card(page)
        expect(card).to_contain_text(t("en", "MFATitle"))
        enroll_alert = card.locator(".el-alert")
        expect(enroll_alert).to_be_visible()
        expect(enroll_alert).to_contain_text(t("en", "MFAEnrollmentRequired"))
        require("administrator" not in enroll_alert.inner_text().lower(),
                f"enrollment alert is not role-neutral: {enroll_alert.inner_text()}")
        expect(card.locator("img[alt='TOTP QR']")).to_be_visible()
        secret_input = form_item(card, t("en", "MFAManualSecret")).locator("input")
        expect(secret_input).to_have_value("JBSWY3DPEHPK3PXP")
        code_input = card.locator('input[autocomplete="one-time-code"]')
        expect(code_input).to_be_visible()
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                "enrollment challenge created a session token")
        code_input.fill("123456")
        card.get_by_role("button", name=t("en", "Confirm"), exact=True).click()
        expect(card).to_contain_text(t("en", "MFARecoveryNotice"))
        textarea = card.locator("textarea")
        expect(textarea).to_be_visible()
        codes = [line for line in textarea.input_value().splitlines() if line.strip()]
        require(len(codes) == 10, f"recovery code count changed: {len(codes)}")
        enroll_req = state.requests_for("login/2fa", "POST")[-1]["body"]
        require(enroll_req == {
            "challenge": "org-mfa-enrollment", "code": "123456", "proof": "org-enrollment-proof",
        }, f"enrollment payload changed: {enroll_req}")
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                "enrollment recovery screen created a session token")
        card.get_by_role("button", name=t("en", "MFASaved"), exact=True).click()
        card = login_card(page)
        expect(card.locator('input[autocomplete="username"]')).to_be_visible()
        submit_password_login(page, "org.admin")
        card = login_card(page)
        expect(card).to_contain_text(t("en", "MFATitle"))
        require(card.locator("img[alt='TOTP QR']").count() == 0,
                "second login repeated enrollment after completion")
        card.locator('input[autocomplete="one-time-code"]').fill("123456")
        card.get_by_role("button", name=t("en", "Confirm"), exact=True).click()
        wait_path(page, "/org")
        wait_org_home(page, "Acme Health")
        normal_req = state.requests_for("login/2fa", "POST")[-1]["body"]
        require(normal_req == {"challenge": "org-mfa-challenge", "code": "123456"},
                f"second-factor login payload changed: {normal_req}")
        require("proof" not in normal_req, "normal second-factor login sent enrollment proof")
        require(page.evaluate("localStorage.getItem('access_token')") == ORG_TEST_TOKEN,
                "login did not persist the session token")
        assert_org_principal_requests(state, "org_admin enrollment login")
        state.assert_query_policy()
        require(not errors, f"org_admin enrollment login pageerror: {errors}")
    print("PASS stage6 MFA: org_admin warnings/MyInfo, non-subjects, admin wording, enrollment recovery+relogin landing", flush=True)


def verify_stage6_login_disabled_org(browser):
    # Valid credentials on a disabled organization show the inline localized alert.
    state = OrgMockAPI("org_admin")
    state.organizations[0]["status"] = 0
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        submit_password_login(page, "org.admin")
        alert = card.locator(".login-alert")
        expect(alert).to_be_visible()
        expect(alert).to_have_attribute("role", "alert")
        expect(alert).to_contain_text(t("en", "LoginOrganizationDisabled"))
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                "disabled organization login created a token")
        card.locator('input[autocomplete="current-password"]').fill("changed")
        expect(card.locator(".login-alert")).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"disabled organization login pageerror: {errors}")

    # Invalid credentials, disabled user and CAPTCHA paths keep existing behavior and no alert.
    for name, configure in (
        ("invalid credentials", lambda s: None),
        ("disabled user", lambda s: s.disabled_login_users.add("org.admin")),
        ("captcha path", lambda s: s.fail.__setitem__("login", (110, "UsernameOrPasswordError"))),
    ):
        state = OrgMockAPI("org_admin")
        configure(state)
        with org_page(browser, state, token=None) as (page, errors):
            goto(page, "/login")
            card = login_card(page)
            password = "wrong-password" if name == "invalid credentials" else "fixture-password"
            submit_password_login(page, "org.admin", password)
            if name == "captcha path":
                captcha_item = form_item(card, t("en", "Captcha"))
                expect(captcha_item.locator("input")).to_be_visible()
            else:
                expect(page.locator(".el-message--error:visible")).to_be_visible()
            expect(card.locator(".login-alert")).to_have_count(0)
            require(page.evaluate("localStorage.getItem('access_token')") is None,
                    f"{name} created a token")
            state.assert_query_policy()
            require(not errors, f"{name} pageerror: {errors}")

    # Login options report registration closed while organizations are enabled.
    state = OrgMockAPI("org_admin", allow_register=True)
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        expect(card.locator('input[autocomplete="username"]')).to_be_visible()
        expect(card.get_by_role("button", name=t("en", "Register"), exact=True)).to_have_count(0)
        state.assert_query_policy()
        require(not errors, f"flag-on login options pageerror: {errors}")
    state = OrgMockAPI("flag_off_admin", allow_register=True)
    with org_page(browser, state, token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        expect(card.get_by_role("button", name=t("en", "Register"), exact=True)).to_be_visible()
        state.assert_query_policy()
        require(not errors, f"flag-off login options pageerror: {errors}")
    print("PASS stage6 login: disabled-org inline alert clears on edit; invalid/user-disabled/captcha unchanged; flag-on register hidden", flush=True)


def verify_stage6_product_settings(browser):
    # Org-enabled catalog exposes the org-admin MFA row and org-closed registration help.
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/server/config")
        editor = page.locator(".product-settings")
        expect(editor).to_be_visible()
        editor.get_by_role("tab", name=t("en", "ProductSecurity"), exact=False).click()
        panel = editor.get_by_role("tabpanel")
        mfa_row = panel.locator(".setting-row").filter(
            has=page.locator("label.setting-label", has_text=t("en", "ProductOrgAdminMFA")))
        expect(mfa_row).to_be_visible()
        expect(mfa_row).to_contain_text(t("en", "ProductOrgAdminMFAHelp"))
        expect(mfa_row.get_by_role("switch", name=t("en", "ProductOrgAdminMFA"))).to_have_count(1)
        registration_row = panel.locator(".setting-row").filter(
            has=page.locator("label.setting-label", has_text=t("en", "ProductRegistration")))
        expect(registration_row).to_be_visible()
        expect(registration_row).to_contain_text(t("en", "ProductRegistrationOrgClosed"))
        require(t("en", "ProductRegistrationHelp") not in registration_row.inner_text(),
                "org-enabled registration row still showed flag-off help")
        state.assert_query_policy()
        require(not errors, f"org-enabled product settings pageerror: {errors}")

    # Flag-off catalog omits app.require-org-admin-mfa and keeps normal registration help.
    base = product_fixture(organizations_enabled=True)
    flag_off_settings = copy.deepcopy(base)
    flag_off_settings["settings"] = [
        row for row in flag_off_settings["settings"] if row["name"] != "app.require-org-admin-mfa"
    ]
    state = OrgMockAPI("flag_off_admin", override={"config/product_settings": flag_off_settings})
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/server/config")
        editor = page.locator(".product-settings")
        expect(editor).to_be_visible()
        editor.get_by_role("tab", name=t("en", "ProductSecurity"), exact=False).click()
        panel = editor.get_by_role("tabpanel")
        expect(panel.get_by_role("switch", name=t("en", "ProductOrgAdminMFA"))).to_have_count(0)
        expect(panel.get_by_text(t("en", "ProductOrgAdminMFA"), exact=True)).to_have_count(0)
        registration_row = panel.locator(".setting-row").filter(
            has=page.locator("label.setting-label", has_text=t("en", "ProductRegistration")))
        expect(registration_row).to_be_visible()
        expect(registration_row).to_contain_text(t("en", "ProductRegistrationHelp"))
        require(t("en", "ProductRegistrationOrgClosed") not in registration_row.inner_text(),
                "flag-off registration row showed org-closed help")
        state.assert_query_policy()
        require(not errors, f"flag-off product settings pageerror: {errors}")

    # Shared flag-off fixture remains byte-unchanged (13 historical rows).
    require(len(product_fixture()["settings"]) == 13,
            "flag-off product fixture gained rows")
    print("PASS stage6 product settings: org-enabled MFA row+org-closed help, flag-off row absent/unchanged", flush=True)


def verify_stage6_disabled_org_gate(browser):
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, f"/org/users?org_id={ORG_DISABLED_ID}")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t("en", "OrgContextDisabledHelp"))
        manage = gate.get_by_role("button", name=t("en", "OrgContextManageOrganizations"), exact=True)
        expect(manage).to_be_visible()
        require(not state.requests_for("org/current"),
                "known-disabled organization gate called org/current")
        manage.click()
        wait_path(page, "/admin/organizations")
        require("org_id" not in current_query(page),
                f"management link kept org_id: {current_query(page)}")
        view = page.locator(".organizations")
        expect(view).to_be_visible()
        expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(5)
        require(not state.requests_for("org/current"),
                "management link triggered org context data")
        state.assert_query_policy()

        spa(page, "/org/users?org_id=99")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t("en", "OrgContextInvalidHelp"))
        expect(gate.get_by_role(
            "button", name=t("en", "OrgContextManageOrganizations"), exact=True)).to_have_count(0)
        spa(page, "/org/users?org_id=abc")
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t("en", "OrgContextInvalidHelp"))
        expect(gate.get_by_role(
            "button", name=t("en", "OrgContextManageOrganizations"), exact=True)).to_have_count(0)
        require(not errors, f"disabled org gate pageerror: {errors}")

    state = OrgMockAPI("org_admin")
    state.organizations[0]["status"] = 0
    with org_page(browser, state) as (page, errors):
        goto(page, "/org")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenHelp"))
        expect(gate.get_by_role(
            "button", name=t("en", "OrgContextManageOrganizations"), exact=True)).to_have_count(0)
        assert_org_principal_requests(state, "disabled org_admin")
        state.assert_query_policy()
        require(not errors, f"disabled org_admin gate pageerror: {errors}")
    print("PASS stage6 disabled-org gate: global admin help+management link, unknown/malformed invalid, org_admin no link", flush=True)


def verify_stage6_expired_license(browser):
    state = OrgMockAPI("global_admin", license_state="expired")
    with org_page(browser, state) as (page, errors):
        # Devices: layout banner, link keeps org_id, reads visible, assign 402 localized.
        goto(page, "/org/devices?org_id=2")
        devices = page.locator(".org-devices")
        expect(devices).to_be_visible()
        expect(table_rows(devices)).to_have_count(3)
        banner = page.locator(".org-license-banner")
        expect(banner).to_be_visible()
        expect(banner).to_have_attribute("role", "alert")
        expect(banner).to_contain_text(t("en", "OrgHomeLicenseExpiredAlert"))
        link = banner.locator(".org-license-banner__link")
        href = link.get_attribute("href") or ""
        require("/org/license" in href and "org_id=2" in href,
                f"expired banner link lost org_id: {href}")
        click_row_action(page, row_with(devices, "clinic-laptop-01"), t("en", "Assign"))
        dialog = dialog_locator(page, t("en", "PeerAssignTitle"))
        choose_select(page, dialog, t("en", "PeerAssignUser"), "carol")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgErrorLicenseExpired"))
        expect(table_rows(devices)).to_have_count(3)
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        # Device groups: reads visible, create 402 localized, banner + org_id.
        spa(page, "/org/device-groups?org_id=2")
        groups = page.locator(".org-device-groups")
        expect(table_rows(groups)).to_have_count(3)
        banner = page.locator(".org-license-banner")
        expect(banner).to_be_visible()
        href = banner.locator(".org-license-banner__link").get_attribute("href") or ""
        require("org_id=2" in href, f"device groups banner link lost org_id: {href}")
        groups.locator(".page-header").get_by_role(
            "button", name=t("en", "Create"), exact=True).click()
        dialog = dialog_locator(page, t("en", "OrgDeviceGroupCreateTitle"))
        fill_field(dialog, t("en", "Name"), "Expired Lab")
        dialog.locator(".app-dialog__footer .el-button").last.click()
        expect(dialog.locator(".el-alert--error")).to_contain_text(t("en", "OrgErrorLicenseExpired"))
        expect(table_rows(groups)).to_have_count(3)
        dialog.locator(".app-dialog__footer .el-button").first.click()
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)

        # Audit: reads stay visible with the banner.
        spa(page, "/org/audit?org_id=2&tab=server")
        audit = page.locator(".org-audit")
        expect(audit).to_be_visible()
        expect(table_rows(audit.locator(".el-tab-pane:visible"))).to_have_count(5)
        expect(page.locator(".org-license-banner")).to_be_visible()

        # Users: reads visible, status mutation 402 localized, banner visible.
        spa(page, "/org/users?org_id=2")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        expect(page.locator(".org-license-banner")).to_be_visible()
        click_row_action(page, row_with(users, "carol"), t("en", "OrgUserDisable"))
        box = confirm_message_box(page, confirm=t("en", "OrgUserDisable"))
        box.locator(".el-message-box__btns .el-button").last.click()
        toast(page, "error", t("en", "OrgErrorLicenseExpired"))
        expect(table_rows(users).filter(has_text="carol")).to_contain_text(t("en", "AccountActive"))

        # User edit: banner visible outside the form; save 402 localized inline.
        spa(page, "/org/users/edit/102?org_id=2")
        form = user_form(page)
        expect(page.locator(".org-license-banner")).to_be_visible()
        expect(page.locator(".org-user-form-page .el-alert--error")).to_have_count(0)
        fill_field(form, t("en", "Nickname"), "Expired Alice")
        form.locator(".org-user-form__footer").get_by_role(
            "button", name=t("en", "Save"), exact=True).click()
        expect(page.locator(".org-user-form-page .el-alert--error")).to_contain_text(
            t("en", "OrgErrorLicenseExpired"))
        form.locator(".org-user-form__footer").get_by_role(
            "button", name=t("en", "Cancel"), exact=True).click()
        box = confirm_message_box(page, message=t("en", "UnsavedChanges"))
        box.locator(".el-message-box__btns .el-button").last.click()
        expect(page.locator(".org-users")).to_be_visible()

        # Home and license keep their own presentation; layout banner is hidden there.
        spa(page, "/org?org_id=2")
        home = wait_org_home(page, "Acme Health")
        expect(home.locator(".el-alert--error")).to_contain_text(
            t("en", "OrgHomeLicenseExpiredAlert"))
        expect(page.locator(".org-license-banner")).to_have_count(0)
        spa(page, "/org/license?org_id=2")
        expect(page.locator(".org-license")).to_contain_text(t("en", "LicenseStateExpired"))
        expect(page.locator(".org-license-banner")).to_have_count(0)

        # Banner link navigates to license while preserving the selected org.
        spa(page, "/org/devices?org_id=2")
        expect(page.locator(".org-license-banner")).to_be_visible()
        page.locator(".org-license-banner__link").click()
        wait_path(page, "/org/license", {"org_id": "2"})
        expect(page.locator(".org-license")).to_contain_text(t("en", "LicenseStateExpired"))
        state.assert_query_policy()
        require(not errors, f"expired license views pageerror: {errors}")

    # org_admin banner link omits org_id and a mutation still maps 402.
    state = OrgMockAPI("org_admin", license_state="expired")
    with org_page(browser, state) as (page, errors):
        goto(page, "/org/devices")
        expect(table_rows(page.locator(".org-devices"))).to_have_count(3)
        banner = page.locator(".org-license-banner")
        expect(banner).to_be_visible()
        href = banner.locator(".org-license-banner__link").get_attribute("href") or ""
        require("/org/license" in href and "org_id" not in href,
                f"org_admin expired banner link carried org_id: {href}")
        banner.locator(".org-license-banner__link").click()
        wait_path(page, "/org/license")
        expect(page.locator(".org-license")).to_contain_text(t("en", "LicenseStateExpired"))
        spa(page, "/org/users")
        users = page.locator(".org-users")
        expect(table_rows(users)).to_have_count(5)
        click_row_action(page, row_with(users, "carol"), t("en", "OrgUserDisable"))
        box = confirm_message_box(page, confirm=t("en", "OrgUserDisable"))
        box.locator(".el-message-box__btns .el-button").last.click()
        toast(page, "error", t("en", "OrgErrorLicenseExpired"))
        assert_org_principal_requests(state, "expired org_admin")
        state.assert_query_policy()
        require(not errors, f"expired org_admin pageerror: {errors}")
    print("PASS stage6 expired license: layout banner on devices/groups/audit/users/edit, hidden home/license, org_id link, localized 402", flush=True)


def verify_stage6_responsive_keyboard_localization(browser):
    # Organizations management at 390/768: no overflow and dialogs stay in viewport.
    for viewport in ((390, 844), (768, 900)):
        state = OrgMockAPI("global_admin", organizations=org_management_organizations_fixture())
        with org_page(browser, state, viewport=viewport) as (page, errors):
            goto(page, "/admin/organizations")
            view = page.locator(".organizations")
            expect(view).to_be_visible()
            expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(10)
            overflow = check_no_overflow(page)
            require(overflow["page"] <= 1 and overflow["main"] <= 1,
                    f"{viewport}: organizations horizontal overflow {overflow}")
            header = view.locator(".page-header h1")
            expect(header).to_be_visible()
            header_box = header.bounding_box()
            require(header_box is not None and header_box["x"] >= 0 and
                    header_box["x"] + header_box["width"] <= viewport[0] + 1,
                    f"{viewport}: organizations header clipped {header_box}")
            view.locator(".page-header").get_by_role(
                "button", name=t("en", "OrganizationsCreate"), exact=True).click()
            dialog = dialog_locator(page, t("en", "OrganizationsCreateTitle"))
            box = dialog.bounding_box()
            require(box is not None and box["x"] >= 0 and box["y"] >= 0 and
                    box["x"] + box["width"] <= viewport[0] + 1 and
                    box["y"] + box["height"] <= viewport[1] + 1,
                    f"{viewport}: create dialog outside viewport {box}")
            if viewport == (390, 844):
                dialog.locator(".app-dialog__footer .el-button").last.click()
                expect(form_item(dialog, t("en", "OrganizationsName")).locator(
                    ".el-form-item__error")).to_contain_text(t("en", "OrganizationsNameRequired"))
                dialog.locator(".app-dialog__footer .el-button").first.click()
                expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
                click_row_action(page, row_with(view, "#2"), t("en", "OrganizationsDisableAction"))
                dialog = dialog_locator(page, t("en", "OrganizationsDisableTitle"))
                box = dialog.bounding_box()
                require(box is not None and box["x"] >= 0 and box["y"] >= 0 and
                        box["x"] + box["width"] <= viewport[0] + 1 and
                        box["y"] + box["height"] <= viewport[1] + 1,
                        f"{viewport}: disable dialog outside viewport {box}")
                dialog.locator(".app-dialog__footer .el-button").first.click()
                expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
                save_shot(page, "organizations-management-390x844-en-light")
            else:
                dialog.locator(".app-dialog__footer .el-button").first.click()
                expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
            state.assert_query_policy()
            require(not errors, f"{viewport} organizations management pageerror: {errors}")

    # Keyboard open, dialog focus containment and focus restoration.
    state = OrgMockAPI("global_admin")
    with org_page(browser, state) as (page, errors):
        goto(page, "/admin/organizations")
        view = page.locator(".organizations")
        expect(view.locator(".el-table__body-wrapper tbody tr")).to_have_count(5)
        create = view.locator(".page-header").get_by_role(
            "button", name=t("en", "OrganizationsCreate"), exact=True)
        create.focus()
        expect(create).to_be_focused()
        page.keyboard.press("Enter")
        dialog = dialog_locator(page, t("en", "OrganizationsCreateTitle"))
        require(dialog.evaluate("el => el.contains(document.activeElement)"),
                "management dialog did not receive keyboard focus")
        close = dialog.locator(".el-dialog__headerbtn")
        footer_buttons = dialog.locator(".app-dialog__footer .el-button")
        expect(footer_buttons).to_have_count(2)
        close.focus()
        expect(close).to_be_focused()
        page.keyboard.press("Shift+Tab")
        expect(footer_buttons.last).to_be_focused()
        page.keyboard.press("Tab")
        expect(close).to_be_focused()
        page.keyboard.press("Escape")
        expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
        expect(create).to_be_focused()
        state.assert_query_policy()
        require(not errors, f"organizations keyboard pageerror: {errors}")

    # Key delegated-role views at narrow widths.
    state = OrgMockAPI("org_operator")
    with org_page(browser, state, viewport=(390, 844)) as (page, errors):
        goto(page, "/org")
        expect(page.locator(".org-home .org-stat-value").first).to_be_visible()
        checks = [
            ("/org", lambda: expect(page.locator(".org-home .org-stat-value").first).to_be_visible()),
            ("/org/users", lambda: expect(table_rows(page.locator(".org-users"))).to_have_count(5)),
            ("/org/devices", lambda: expect(table_rows(page.locator(".org-devices"))).to_have_count(3)),
            ("/org/device-groups", lambda: expect(table_rows(page.locator(".org-device-groups"))).to_have_count(3)),
            ("/org/license", lambda: expect(page.locator(".org-license .org-quota-table")).to_be_visible()),
        ]
        for index, (route, ready) in enumerate(checks):
            if index > 0:
                spa(page, route)
            ready()
            overflow = check_no_overflow(page)
            require(overflow["page"] <= 1 and overflow["main"] <= 1,
                    f"390 org_operator {route} horizontal overflow {overflow}")
            header = page.locator(".page-header h1").first
            expect(header).to_be_visible()
            header_box = header.bounding_box()
            require(header_box is not None and header_box["x"] >= 0 and
                    header_box["x"] + header_box["width"] <= 391,
                    f"390 org_operator {route} header clipped {header_box}")
        assert_org_principal_requests(state, "390 org_operator")
        state.assert_query_policy()
        require(not errors, f"390 org_operator pageerror: {errors}")

    state = OrgMockAPI("org_auditor")
    with org_page(browser, state, viewport=(768, 900)) as (page, errors):
        goto(page, "/org")
        expect(page.locator(".org-home .org-stat-value").first).to_be_visible()
        checks = [
            ("/org/users", lambda: expect(table_rows(page.locator(".org-users"))).to_have_count(5)),
            ("/org/devices", lambda: expect(table_rows(page.locator(".org-devices"))).to_have_count(3)),
            ("/org/device-groups", lambda: expect(table_rows(page.locator(".org-device-groups"))).to_have_count(3)),
            ("/org/audit", lambda: expect(page.locator(".org-audit [role='tablist']")).to_be_visible()),
        ]
        for route, ready in checks:
            spa(page, route)
            ready()
            overflow = check_no_overflow(page)
            require(overflow["page"] <= 1 and overflow["main"] <= 1,
                    f"768 org_auditor {route} horizontal overflow {overflow}")
        assert_org_principal_requests(state, "768 org_auditor")
        state.assert_query_policy()
        require(not errors, f"768 org_auditor pageerror: {errors}")

    # Localized smoke for every new stage-6 view in en/ru/zh-CN.
    for lang in ("en", "ru", "zh-CN"):
        state = OrgMockAPI("global_admin")
        with org_page(browser, state, lang=lang) as (page, errors):
            goto(page, "/admin/organizations")
            view = page.locator(".organizations")
            expect(view.locator(".page-header h1")).to_have_text(t(lang, "OrganizationManagement"))
            expect(view.locator(".page-header").get_by_role(
                "button", name=t(lang, "OrganizationsCreate"), exact=True)).to_be_visible()
            entries = menu_top_entries(page)
            require(any(entry["route"] == "OrganizationList" and
                        entry["text"] == t(lang, "Organizations") for entry in entries),
                    f"{lang}: Organizations menu label not localized: {entries}")
            view.locator(".page-header").get_by_role(
                "button", name=t(lang, "OrganizationsCreate"), exact=True).click()
            dialog = dialog_locator(page, t(lang, "OrganizationsCreateTitle"))
            dialog.locator(".app-dialog__footer .el-button").last.click()
            expect(form_item(dialog, t(lang, "OrganizationsName")).locator(
                ".el-form-item__error")).to_contain_text(t(lang, "OrganizationsNameRequired"))
            dialog.locator(".app-dialog__footer .el-button").first.click()
            expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
            click_row_action(page, row_with(view, "#2"), t(lang, "OrganizationsDisableAction"))
            dialog = dialog_locator(page, t(lang, "OrganizationsDisableTitle"))
            expect(dialog).to_contain_text(
                t(lang, "OrganizationsDisableConfirm", {"name": "Acme Health", "id": 2}))
            expect(dialog).to_contain_text(t(lang, "OrganizationsDefaultOrgWarning"))
            dialog.locator(".app-dialog__footer .el-button").first.click()
            expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)
            spa(page, f"/org/users?org_id={ORG_DISABLED_ID}")
            gate = page.locator(".org-context-state")
            expect(gate).to_contain_text(t(lang, "OrgContextDisabledHelp"))
            expect(gate.get_by_role(
                "button", name=t(lang, "OrgContextManageOrganizations"), exact=True)).to_be_visible()
            goto(page, "/admin/server/config")
            editor = page.locator(".product-settings")
            expect(editor).to_be_visible()
            editor.get_by_role("tab", name=t(lang, "ProductSecurity"), exact=False).click()
            panel = editor.get_by_role("tabpanel")
            expect(panel).to_contain_text(t(lang, "ProductOrgAdminMFA"))
            expect(panel).to_contain_text(t(lang, "ProductOrgAdminMFAHelp"))
            expect(panel).to_contain_text(t(lang, "ProductRegistrationOrgClosed"))
            state.assert_query_policy()
            require(not errors, f"{lang} global management pageerror: {errors}")

        state = OrgMockAPI("org_admin", license_state="expired")
        state.set_mfa_status({"required": False, "enabled": True, "configured": True})
        with org_page(browser, state, lang=lang) as (page, errors):
            goto(page, "/org")
            wait_org_home(page)
            warning = page.locator(".mfa-warning")
            expect(warning).to_contain_text(t(lang, "MFAOrgAdminPolicyOff"))
            spa(page, "/org/devices")
            expect(table_rows(page.locator(".org-devices"))).to_have_count(3)
            expect(page.locator(".org-license-banner")).to_contain_text(
                t(lang, "OrgHomeLicenseExpiredAlert"))
            state.set_mfa_status({"required": True, "enabled": True, "configured": True})
            goto(page, "/my/info")
            expect(page.locator(".profile-page")).to_be_visible()
            settings = page.locator(".mfa-settings")
            expect(settings).to_be_visible()
            expect(settings.locator(".el-alert--info")).to_contain_text(
                t(lang, "MFAOrgAdminRequired"))
            assert_org_principal_requests(state, f"{lang} org_admin")
            state.assert_query_policy()
            require(not errors, f"{lang} org_admin MFA pageerror: {errors}")

        state = OrgMockAPI("org_auditor")
        with org_page(browser, state, lang=lang) as (page, errors):
            goto(page, "/org/users")
            users = page.locator(".org-users")
            expect(users.locator(".el-alert--info")).to_contain_text(
                t(lang, "OrgUsersReadOnlyNotice"))
            expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_contain_text(
                t(lang, "Organization"))
            spa(page, "/org/audit")
            audit = page.locator(".org-audit")
            expect(audit.get_by_role(
                "tab", name=t(lang, "OrgAuditTabServer"), exact=True)).to_be_visible()
            expect(audit.locator(".el-tab-pane:visible")).to_be_visible()
            assert_org_principal_requests(state, f"{lang} org_auditor")
            state.assert_query_policy()
            require(not errors, f"{lang} org_auditor pageerror: {errors}")

        state = OrgMockAPI("org_admin")
        state.organizations[0]["status"] = 0
        with org_page(browser, state, lang=lang, token=None) as (page, errors):
            goto(page, "/login")
            login_card(page)
            submit_password_login(page, "org.admin")
            alert = page.locator(".login-card .login-alert")
            expect(alert).to_be_visible()
            expect(alert).to_contain_text(t(lang, "LoginOrganizationDisabled"))
            state.assert_query_policy()
            require(not errors, f"{lang} login disabled alert pageerror: {errors}")
    print("PASS stage6 responsive/keyboard/localization: 390/768 management+roles, dialog focus, en/ru/zh-CN new views", flush=True)


def main():
    channel = os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL") or None
    with sync_playwright() as playwright, playwright.chromium.launch(channel=channel) as browser:
        verify_org_admin_actor(browser)
        verify_org_member_actor(browser)
        verify_operator_auditor_and_flag_off(browser)
        verify_flag_off_self_service_tag_close(browser)
        verify_tag_close_current_route(browser)
        verify_global_admin_switcher_and_gates(browser)
        verify_org_switcher_retry_recovers_gate(browser)
        verify_auth_landing(browser)
        verify_tags_and_logout(browser)
        verify_org_users_flows(browser)
        verify_row_action_menu_leave_transition(browser)
        verify_org_users_directory_fallback(browser)
        verify_org_license_states(browser)
        verify_org_audit(browser)
        verify_org_devices_flows(browser)
        verify_org_devices_directory_fallback(browser)
        verify_org_device_groups(browser)
        verify_responsive_keyboard_localization(browser)
        verify_organizations_management_lifecycle(browser)
        verify_organizations_management_pagination_states(browser)
        verify_organizations_management_permission_denied(browser)
        verify_organizations_management_access(browser)
        verify_org_roles_permissions(browser)
        verify_stage6_mfa(browser)
        verify_stage6_login_disabled_org(browser)
        verify_stage6_product_settings(browser)
        verify_stage6_disabled_org_gate(browser)
        verify_stage6_expired_license(browser)
        verify_stage6_responsive_keyboard_localization(browser)


if __name__ == "__main__":
    main()
