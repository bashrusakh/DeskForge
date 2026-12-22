"""Focused All Devices / shared table layer / server-time acceptance matrix.

Run tests/admin_ui_browser.sh after building admin-ui as usual (mock API only).
Optional DESKFORGE_VISUAL_OUTPUT=<directory> saves full-page PNGs and
report.json under <directory>/table. DESKFORGE_VISUAL_BASE_DIST=<built base
admin-ui/dist> also captures base /base/admin/ pages with identical fixtures as
legacy records; all head assertions run only against /admin/. The base bundle
is not required: without it the script runs the head matrix alone.
"""
import datetime
import json
import os
import re
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright
from admin_ui_browser import BASE, require
from admin_ui_fixtures import (RICH_DEVICE_GROUPS, RICH_PEER_USERS, metrics_fixture,
                               mock_table_api, rich_peer_fixture, server_time_fields)
from admin_ui_server_visual import CATALOG, LOCALES, NARROW, VIEWPORTS


DEFAULT_TIMEOUT_MS = 15000
# Playwright expect() assertions default to 5000ms independently of
# context.set_default_timeout(), so align them with the context timeout.
expect.set_options(timeout=DEFAULT_TIMEOUT_MS)

ALL_COLUMNS = (
    "id", "hostname", "os", "username", "owner_group", "last_online_time",
    "cpu", "memory", "last_online_ip", "group_id", "uuid", "version", "alias",
    "created_at", "updated_at", "match_state", "hbbs_status", "guid",
    "last_hbbs_seen", "last_sysinfo_at", "note",
)
COLUMN_INDEX = {"status": 1, **{name: 2 + index for index, name in enumerate(ALL_COLUMNS)},
                "actions": 2 + len(ALL_COLUMNS)}
HEADER_LABELS = (
    ("literal", ""), ("key", "Status"), ("literal", "ID"), ("key", "Hostname"),
    ("key", "Os"), ("key", "Username"), ("key", "OwnerGroup"), ("key", "LastOnlineTime"),
    ("literal", "CPU"), ("key", "Memory"), ("key", "LastOnlineIp"), ("key", "Group"),
    ("key", "Uuid"), ("key", "Version"), ("key", "Alias"), ("key", "CreatedAt"),
    ("key", "UpdatedAt"), ("key", "DeviceRegistrationState"), ("key", "DeviceStatus"),
    ("key", "DeviceGuid"), ("key", "DeviceHbbsSeen"), ("key", "DeviceInventoryUpdated"),
    ("key", "Note"), ("key", "Actions"),
)
MOSCOW = server_time_fields(zone="Europe/Moscow", name="MSK", offset_seconds=10800, state="ready")
NEW_YORK = server_time_fields(zone="America/New_York", name="EST", offset_seconds=-18000, state="ready")
MATRIX = [(width, height, lang, theme) for width, height in VIEWPORTS
          for lang in LOCALES for theme in ("light", "dark")]
# NARROW plus three contexts so every narrow locale covers light and dark.
NARROW_MATRIX = list(NARROW) + [
    (390, 844, "en", "dark"),
    (640, 400, "ru", "dark"),
    (640, 400, "zh-CN", "light"),
]
ASSIGNMENT_KEYS = {0: "PeerAssignmentNone", 1: "PeerAssignmentUnverified", 2: "PeerAssignmentVerified"}
MATCH_KEYS = {0: "PeerMatchStateUnreconciled", 1: "PeerMatchStateMatched",
              2: "PeerMatchStateQuarantined", 3: "PeerMatchStateRegistrationGone"}
TIME_STATE_KEYS = {
    "unset": "ServerTimeZoneUnset",
    "invalid": "ServerTimeZoneInvalid",
    "unsupported": "ServerTimeZoneUnsupported",
    "error": "ServerTimeLoadError",
    "unavailable": "ServerTimeUnavailable",
}
CLOCK_ROUTES = (
    ("All Devices", "/admin/devices", ".devices-page"),
    ("My Devices", "/my/devices", ".workspace-page"),
    ("Dashboard", "/dashboard", ".dashboard"),
    ("Device Tokens", "/admin/device-tokens", ".device-token-page"),
    ("Shares", "/admin/monitoring/shares", ".monitoring-page"),
    ("My Shares", "/my/shares", ".workspace-page"),
    ("User Tokens", "/admin/security/tokens", ".security-page"),
)
CATALOGS = {lang: json.loads((CATALOG / filename).read_text(encoding="utf-8"))
            for lang, (_, filename) in LOCALES.items()}


def translator(lang):
    catalog = CATALOGS[lang]

    def translate(key, **values):
        text = catalog[key]["One"]
        for name, value in values.items():
            text = text.replace("{" + name + "}", str(value))
        return text
    return translate


def columns_init_script(lang, theme):
    columns = json.dumps([{"name": name, "visible": True} for name in ALL_COLUMNS],
                         separators=(",", ":"))
    return (
        "localStorage.setItem('access_token', 'sidebar-test-token');"
        f"localStorage.setItem('lang', {json.dumps(lang)});"
        f"localStorage.setItem('theme-mode', {json.dumps(theme)});"
        f"localStorage.setItem('peer_visible_columns', {json.dumps(columns)});"
    )


def new_context(browser, width, height, lang, theme, *, touch=False,
                server_time=MOSCOW, override=None, fail=None, all_columns=True,
                handler=None):
    locale = LOCALES[lang][0]
    context = browser.new_context(locale=locale, viewport={"width": width, "height": height},
                                  color_scheme=theme, has_touch=touch)
    context.set_default_timeout(DEFAULT_TIMEOUT_MS)
    route_handler = handler or (lambda route: mock_table_api(
        route, server_time=server_time, override=override, fail=fail))
    context.route("**/api/admin/**", route_handler)
    script = (columns_init_script(lang, theme) if all_columns else
              "localStorage.setItem('access_token', 'sidebar-test-token');"
              f"localStorage.setItem('lang', {json.dumps(lang)});"
              f"localStorage.setItem('theme-mode', {json.dumps(theme)});")
    context.add_init_script(script)
    return context


def open_page(context, route, selector):
    page = context.new_page()
    pageerrors = []
    console_errors = []
    page.on("pageerror", lambda error: pageerrors.append(str(error)))
    page.on("console", lambda message: console_errors.append(message.text)
            if message.type == "error" else None)
    page.goto(BASE + "/admin/#" + route, wait_until="domcontentloaded")
    expect(page.locator(selector).first).to_be_visible()
    return page, pageerrors, console_errors


def wait_for_devices(page, translate, *, time_text=None, state_label=None):
    page.locator(".devices-page").wait_for()
    rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
    expect(rows).to_have_count(8)
    expect(page.locator(".devices-page .el-table")).to_have_attribute("aria-busy", "false")
    owner_group = rows.first.locator("td").nth(COLUMN_INDEX["owner_group"])
    expect(owner_group).to_contain_text("avery.long.operator.username.for.layout")
    expect(owner_group).to_contain_text("Field Engineering - EMEA Workstations and Test Laptops")
    snapshot = page.locator(".devices-page .peer-snapshot")
    if time_text is not None:
        expect(snapshot).to_contain_text(translate("DeviceSnapshotAt", time=time_text))
    if state_label is not None:
        expect(snapshot).to_contain_text(translate("DeviceSnapshotAt", time=state_label))
    # Element Plus tags mount with a zoom-in transition; geometry must be read
    # after it settles (screenshots disable animations, assertions must not race).
    page.wait_for_function("""() => ![...document.getAnimations()].some(animation =>
        animation.playState === 'running' &&
        animation.effect?.target instanceof Element &&
        animation.effect.target.closest('.devices-page'))""")
    page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")


GEOMETRY_JS = r"""() => {
  const q = (selector, root = document) => root.querySelector(selector);
  const box = el => {
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
  };
  const alignOf = el => {
    const name = ['is-left', 'is-center', 'is-right'].find(value => el.classList.contains(value));
    return name ? name.slice(3) : null;
  };
  const root = document.documentElement;
  const main = q('.app-main');
  const page = q('.devices-page');
  const mainStyle = getComputedStyle(main);
  const contentLeft = main.getBoundingClientRect().left + main.clientLeft + parseFloat(mainStyle.paddingLeft);
  const contentWidth = main.clientWidth - parseFloat(mainStyle.paddingLeft) - parseFloat(mainStyle.paddingRight);
  const table = q('.el-table', page);
  const scroller = q('.data-table__scroller', page);
  const bodyTable = q('.el-table__body', page);
  const scrollWrap = Array.from(page.querySelectorAll('.el-scrollbar__wrap'))
    .find(el => el.scrollWidth > el.clientWidth + 1) || q('.el-table__body-wrapper .el-scrollbar__wrap', page);
  const ths = Array.from(page.querySelectorAll('.el-table__header-wrapper thead th'));
  const headers = ths.map(th => {
    const cell = q('.cell', th);
    const label = q('.data-table__header-label', th);
    const caret = q('.caret-wrapper', th);
    const style = cell ? getComputedStyle(cell) : null;
    return {
      text: cell ? cell.innerText.trim() : '',
      align: alignOf(th),
      cellRect: box(cell),
      paddingLeft: style ? parseFloat(style.paddingLeft) : null,
      paddingRight: style ? parseFloat(style.paddingRight) : null,
      label: label ? { text: label.innerText.trim(), rect: box(label), height: label.getBoundingClientRect().height } : null,
      caret: box(caret),
      sortable: th.classList.contains('is-sortable'),
      titles: th.querySelectorAll('[title]').length,
    };
  });
  const rows = Array.from(page.querySelectorAll('.el-table__body-wrapper tbody tr')).map(tr => ({
    height: tr.getBoundingClientRect().height,
    cells: Array.from(tr.querySelectorAll('td')).map(td => {
      const cell = q('.cell', td);
      const style = cell ? getComputedStyle(cell) : null;
      const cellRect = cell ? cell.getBoundingClientRect() : null;
      const padL = style ? parseFloat(style.paddingLeft) : 0;
      const padR = style ? parseFloat(style.paddingRight) : 0;
      const contentLeftPx = cellRect ? cellRect.left + padL : 0;
      const contentRightPx = cellRect ? cellRect.right - padR : 0;
      const tags = Array.from(td.querySelectorAll('.el-tag')).map(tag => {
        const content = q('.el-tag__content', tag);
        const textEl = q('.cell-text', tag);
        const contentStyle = content ? getComputedStyle(content) : null;
        const textStyle = textEl ? getComputedStyle(textEl) : null;
        const r = tag.getBoundingClientRect();
        return {
          text: tag.innerText.trim(),
          rect: box(tag),
          height: r.height,
          width: r.width,
          contentWidth: contentRightPx - contentLeftPx,
          leftInset: r.left - contentLeftPx,
          withinContent: r.left >= contentLeftPx - 1 && r.right <= contentRightPx + 1,
          contentOverflow: contentStyle ? contentStyle.overflow : null,
          contentEllipsis: contentStyle ? contentStyle.textOverflow : null,
          contentWhiteSpace: contentStyle ? contentStyle.whiteSpace : null,
          contentClientWidth: content ? content.clientWidth : null,
          contentScrollWidth: content ? content.scrollWidth : null,
          textOverflow: textStyle ? textStyle.overflow : null,
          textEllipsis: textStyle ? textStyle.textOverflow : null,
          textWhiteSpace: textStyle ? textStyle.whiteSpace : null,
          titles: tag.querySelectorAll('[title]').length + (tag.hasAttribute('title') ? 1 : 0),
        };
      });
      const stacks = Array.from(td.querySelectorAll('.data-table__cell-stack')).map(stack => ({
        rect: box(stack), scrollHeight: stack.scrollHeight, clientHeight: stack.clientHeight,
      }));
      const texts = Array.from(td.querySelectorAll('.cell-text')).map(el => {
        const r = el.getBoundingClientRect();
        const textStyle = getComputedStyle(el);
        return {
          text: el.innerText.trim(),
          rect: box(el),
          ellipsis: textStyle.textOverflow,
          whiteSpace: textStyle.whiteSpace,
          overflow: textStyle.overflow,
          clientWidth: el.clientWidth,
          scrollWidth: el.scrollWidth,
          inside: r.left >= contentLeftPx - 1 && r.right <= contentRightPx + 1,
        };
      });
      return {
        align: alignOf(td),
        position: getComputedStyle(td).position,
        rect: box(td),
        cellRect: box(cell),
        paddingLeft: padL,
        paddingRight: padR,
        cellScrollHeight: cell ? cell.scrollHeight : 0,
        cellClientHeight: cell ? cell.clientHeight : 0,
        cellScrollWidth: cell ? cell.scrollWidth : 0,
        cellClientWidth: cell ? cell.clientWidth : 0,
        text: td.innerText.trim(),
        tags, stacks, texts,
        triggerCount: td.querySelectorAll('.cell-text__trigger').length,
        nestedTriggers: td.querySelectorAll('.cell-text__trigger .cell-text__trigger').length,
        titles: Array.from(td.querySelectorAll('[title]'))
          .filter(el => !el.closest('.row-actions'))
          .map(el => el.getAttribute('title')),
      };
    }),
  }));
  const firstRow = rows[0] || null;
  const actionIndex = firstRow ? firstRow.cells.length - 1 : -1;
  const actionCell = actionIndex >= 0 ? firstRow.cells[actionIndex] : null;
  const previousCell = actionIndex > 0 ? firstRow.cells[actionIndex - 1] : null;
  return {
    pageOverflow: root.scrollWidth - root.clientWidth,
    mainOverflow: main.scrollWidth - main.clientWidth,
    pageLeft: page.getBoundingClientRect().left,
    pageWidth: page.getBoundingClientRect().width,
    contentLeft, contentWidth,
    scrollableX: table.classList.contains('el-table--scrollable-x'),
    tableWidth: bodyTable ? bodyTable.getBoundingClientRect().width : null,
    scrollerWidth: scroller ? scroller.getBoundingClientRect().width : null,
    scrollerLeft: scroller ? scroller.getBoundingClientRect().left : null,
    scrollerRight: scroller ? scroller.getBoundingClientRect().right : null,
    scrollContainerClientWidth: scrollWrap ? scrollWrap.clientWidth : null,
    scrollContainerScrollWidth: scrollWrap ? scrollWrap.scrollWidth : null,
    headerHeight: q('.el-table__header-wrapper', page).getBoundingClientRect().height,
    headers, rows,
    actionPosition: actionCell ? actionCell.position : null,
    actionRect: actionCell ? actionCell.rect : null,
    previousCellRight: previousCell ? previousCell.rect.right : null,
    snapshotShort: q('.peer-snapshot__time .cell-text', page)?.innerText.trim() ?? null,
    snapshotText: q('.peer-snapshot', page)?.innerText.trim() ?? '',
    headerTitles: page.querySelectorAll('.el-table__header-wrapper [title]').length,
    overflowTooltipCells: page.querySelectorAll('.el-table__body-wrapper .el-tooltip').length,
  };
}"""


def summarize_geometry(geometry):
    return {
        "pageOverflow": geometry["pageOverflow"],
        "mainOverflow": geometry["mainOverflow"],
        "scrollableX": geometry["scrollableX"],
        "tableWidth": geometry["tableWidth"],
        "scrollerWidth": geometry["scrollerWidth"],
        "scrollContainerClientWidth": geometry["scrollContainerClientWidth"],
        "scrollContainerScrollWidth": geometry["scrollContainerScrollWidth"],
        "actionPosition": geometry["actionPosition"],
        "headerHeight": geometry["headerHeight"],
        "rowHeights": [round(row["height"], 2) for row in geometry["rows"]],
        "tagCount": sum(len(cell["tags"]) for row in geometry["rows"] for cell in row["cells"]),
    }


def server_short(seconds):
    if seconds in (None, 0, ""):
        return "—"
    moment = datetime.datetime.fromtimestamp(seconds, tz=datetime.timezone.utc) + datetime.timedelta(hours=3)
    return moment.strftime("%Y-%m-%d %H:%M")


def server_full(seconds):
    if seconds in (None, 0, ""):
        return "—"
    moment = datetime.datetime.fromtimestamp(seconds, tz=datetime.timezone.utc) + datetime.timedelta(hours=3)
    return moment.strftime("%Y-%m-%d %H:%M:%S") + " (Europe/Moscow, UTC+03:00)"


def date_short_value(row, field):
    if field in ("created_at", "updated_at"):
        return server_short(row.get(field + "_unix"))
    return server_short(row.get(field))


def owner_label(row):
    user_id = row.get("user_id") or 0
    if not user_id:
        return None
    names = {user["id"]: user["username"] for user in RICH_PEER_USERS}
    return names.get(user_id, "#" + str(user_id))


def group_label(row):
    group_id = row.get("group_id") or 0
    if not group_id:
        return None
    names = {group["id"]: group["name"] for group in RICH_DEVICE_GROUPS}
    return names.get(group_id, "#" + str(group_id))


def hbbs_status_key(row):
    status = row.get("hbbs_status")
    confirmed_at = row.get("hbbs_status_at") or 0
    if confirmed_at > 0 and status == 0:
        return "PeerStatusEnabled"
    if confirmed_at > 0 and status == 1:
        return "PeerStatusDisabled"
    return "DashboardUnknown"


def check_head_devices(page, translate, lang, width, theme, output, report, label):
    rows_fixture = rich_peer_fixture()["list"]
    geometry = page.evaluate(GEOMETRY_JS)
    record = dict(kind="devices", label=label, revision="head", width=width,
                  lang=lang, theme=theme, legacy=False, **summarize_geometry(geometry))
    report.append(record)
    if output:
        page.screenshot(path=str(output / f"head-{label}-devices.png"),
                        full_page=True, animations="disabled")

    require(geometry["pageOverflow"] <= 1 and geometry["mainOverflow"] <= 1,
            f"{label}: page/main horizontal overflow {geometry['pageOverflow']}/{geometry['mainOverflow']}")
    require(abs(geometry["pageWidth"] - geometry["contentWidth"]) <= 2 and
            abs(geometry["pageLeft"] - geometry["contentLeft"]) <= 2,
            f"{label}: devices page does not fill the shared workspace")
    if width == 1280:
        require(geometry["scrollableX"],
                f"{label}: extended columns must use internal table scrolling at 1280")
    if geometry["scrollableX"]:
        require(geometry["scrollContainerScrollWidth"] is not None and
                geometry["scrollContainerScrollWidth"] > geometry["scrollContainerClientWidth"] + 1,
                f"{label}: scrollable-x table has no internal horizontal overflow")
        if width >= 1280:
            require(geometry["actionPosition"] == "static",
                    f"{label}: Actions cell is {geometry['actionPosition']!r}, expected static (R1) with internal table scroll")
            scrolled = page.evaluate("""() => {
                const page = document.querySelector('.devices-page');
                const wrap = [...page.querySelectorAll('.el-scrollbar__wrap')]
                  .find(el => el.scrollWidth > el.clientWidth + 1);
                if (!wrap) return null;
                wrap.scrollLeft = 200;
                const result = { left: wrap.scrollLeft, windowX: window.scrollX };
                wrap.scrollLeft = 0;
                return result;
            }""")
            require(scrolled and scrolled["left"] > 0 and scrolled["windowX"] == 0,
                    f"{label}: internal table scroll did not move without scrolling the page: {scrolled}")
        else:
            require(geometry["actionPosition"] in ("static", "relative"),
                    f"{label}: narrow Actions cell has unexpected fixed positioning {geometry['actionPosition']!r}")
    else:
        require(geometry["actionPosition"] in ("sticky", "fixed"),
                f"{label}: non-overflowing table lost fixed/sticky Actions: {geometry['actionPosition']!r}")
    require(geometry["actionRect"]["left"] >= geometry["previousCellRight"] - 0.5,
            f"{label}: Actions cell overlaps data at scrollLeft=0 "
            f"({geometry['actionRect']['left']} < {geometry['previousCellRight']})")

    headers = geometry["headers"]
    expected_headers = [value if style == "literal" else translate(value)
                        for style, value in HEADER_LABELS]
    require([header["text"] for header in headers] == expected_headers,
            f"{label}: header labels changed: {[header['text'] for header in headers]} != {expected_headers}")
    require(headers[0]["align"] == "center" and headers[-1]["align"] == "right" and
            headers[COLUMN_INDEX["memory"]]["align"] == "right" and
            headers[COLUMN_INDEX["hbbs_status"]]["align"] == "left",
            f"{label}: selection/actions/size/status header alignment changed")
    require(geometry["headerTitles"] == 0, f"{label}: native title attribute on table header")
    require(geometry["overflowTooltipCells"] == 0,
            f"{label}: table cells use native/overflow tooltip wrappers")
    if lang == "en":
        require(abs(geometry["headerHeight"] - 40) <= 1,
                f"{label}: header row height {geometry['headerHeight']} expected ~40px")
    else:
        require(geometry["headerHeight"] <= 50,
                f"{label}: header row grew past two lines: {geometry['headerHeight']}")

    hostname_header = next(header for header in headers if header["text"] == translate("Hostname"))
    require(hostname_header["sortable"] and hostname_header["caret"] and hostname_header["label"],
            f"{label}: Hostname header lost its sort caret")
    label_rect = hostname_header["label"]["rect"]
    caret_rect = hostname_header["caret"]
    overlap = min(label_rect["bottom"], caret_rect["bottom"]) - max(label_rect["top"], caret_rect["top"])
    require(overlap > 0, f"{label}: Hostname caret is not on the label's line block")
    if lang == "en":
        require(hostname_header["label"]["height"] <= 18 and
                abs((label_rect["top"] + label_rect["bottom"]) / 2 -
                    (caret_rect["top"] + caret_rect["bottom"]) / 2) <= 2,
                f"{label}: English Hostname label and caret are not on one line")

    for column, header in enumerate(headers):
        require(header["titles"] == 0, f"{label}: header {column} has native title")
        require(header["align"] is not None, f"{label}: header {column} lacks align class")
        for row_index, row in enumerate(geometry["rows"]):
            cell = row["cells"][column]
            require(cell["align"] == header["align"],
                    f"{label}: th/td align mismatch column {column} row {row_index}: "
                    f"{header['align']} != {cell['align']}")
            require(abs(cell["paddingLeft"] - header["paddingLeft"]) <= 0.1 and
                    abs(cell["paddingRight"] - header["paddingRight"]) <= 0.1,
                    f"{label}: header/body padding mismatch column {column} row {row_index}")
            require(cell["nestedTriggers"] == 0,
                    f"{label}: nested disclosure triggers column {column} row {row_index}")
            require(not cell["titles"],
                    f"{label}: native title in cell column {column} row {row_index}: {cell['titles']}")
            require(cell["cellRect"] is not None and
                    cell["cellRect"]["left"] >= cell["rect"]["left"] - 1 and
                    cell["cellRect"]["right"] <= cell["rect"]["right"] + 1,
                    f"{label}: cell content escapes its td column {column} row {row_index}")
            require(cell["cellScrollHeight"] <= cell["cellClientHeight"] + 1,
                    f"{label}: vertical clipping in cell column {column} row {row_index}")
            for stack in cell["stacks"]:
                require(stack["scrollHeight"] <= stack["clientHeight"] + 1,
                        f"{label}: vertical clipping in cell stack column {column} row {row_index}")
            for text in cell["texts"]:
                require(text["inside"],
                        f"{label}: cell text escapes content box column {column} row {row_index}: {text['text']!r}")
                require(text["ellipsis"] == "ellipsis" and text["whiteSpace"] == "nowrap" and
                        text["overflow"] == "hidden",
                        f"{label}: cell text is not ellipsized column {column} row {row_index}: {text}")
            for tag in cell["tags"]:
                require(abs(tag["height"] - 20) <= 0.5,
                        f"{label}: tag height {tag['height']} != 20px column {column} row {row_index}")
                require(tag["withinContent"],
                        f"{label}: tag escapes cell content box column {column} row {row_index}")
                require(tag["text"], f"{label}: empty tag text column {column} row {row_index}")
                require(tag["contentOverflow"] == "hidden" and
                        tag["contentEllipsis"] == "ellipsis" and
                        tag["contentWhiteSpace"] == "nowrap" and
                        (tag["textEllipsis"] is None or
                         (tag["textEllipsis"] == "ellipsis" and tag["textWhiteSpace"] == "nowrap")),
                        f"{label}: tag text does not ellipsize column {column} row {row_index}: {tag}")
                require(tag["titles"] == 0,
                        f"{label}: tag has native title column {column} row {row_index}")

    fixture_columns = ("last_online_time", "last_hbbs_seen", "last_sysinfo_at", "created_at", "updated_at")
    for row_index, fixture in enumerate(rows_fixture):
        row = geometry["rows"][row_index]
        require(abs(row["height"] - 45) <= 1,
                f"{label}: row {row_index + 1} height {row['height']} expected ~45px")
        if fixture.get("user_id") and fixture.get("group_id"):
            require(abs(row["height"] - 45) <= 1,
                    f"{label}: owner+group row {row_index + 1} height {row['height']} expected ~45px")

        owner_cell = row["cells"][COLUMN_INDEX["owner_group"]]
        group_cell = row["cells"][COLUMN_INDEX["group_id"]]
        registration_cell = row["cells"][COLUMN_INDEX["match_state"]]
        hbbs_cell = row["cells"][COLUMN_INDEX["hbbs_status"]]
        expected_owner = owner_label(fixture)
        expected_group = group_label(fixture)
        expected_assignment = ASSIGNMENT_KEYS.get((fixture.get("assignment_state") or 0) % 4, "DashboardUnknown")
        expected_match = MATCH_KEYS.get(fixture.get("match_state"), "DashboardUnknown")
        expected_hbbs = hbbs_status_key(fixture)

        if expected_owner:
            require(expected_owner in owner_cell["text"],
                    f"{label}: owner {expected_owner!r} missing row {row_index + 1}: {owner_cell['text']!r}")
        else:
            require("—" in owner_cell["text"],
                    f"{label}: empty owner is not an em dash row {row_index + 1}")
        if fixture.get("user_id") or fixture.get("assignment_state"):
            require(translate(expected_assignment) in owner_cell["text"],
                    f"{label}: assignment state {expected_assignment} invisible row {row_index + 1}")
        else:
            require(owner_cell["text"].splitlines()[0] == "—",
                    f"{label}: empty owner/state convention changed row {row_index + 1}: {owner_cell['text']!r}")
        if expected_group:
            require(expected_group in owner_cell["text"],
                    f"{label}: owner/group row {row_index + 1} lost group {expected_group!r}")
            require(group_cell["text"] == expected_group,
                    f"{label}: group cell row {row_index + 1} {group_cell['text']!r} != {expected_group!r}")
        else:
            require(group_cell["text"] == "—",
                    f"{label}: empty group is not em dash row {row_index + 1}: {group_cell['text']!r}")

        tags = owner_cell["tags"]
        expected_owner_tags = (1 if expected_owner else 0) + (1 if expected_group else 0)
        require(len(tags) == expected_owner_tags,
                f"{label}: owner/group tag count row {row_index + 1}: {len(tags)} != {expected_owner_tags}")
        if expected_owner:
            require(any(tag["text"] == expected_owner for tag in tags),
                    f"{label}: owner tag text missing row {row_index + 1}")
        if expected_group:
            require(any(tag["text"] == expected_group for tag in tags),
                    f"{label}: group tag text missing row {row_index + 1}")
        if fixture.get("assignment_state") == 2:
            require(translate("PeerAssignmentVerified") in owner_cell["text"],
                    f"{label}: verified state is not visible text row {row_index + 1}")

        registration_tags = registration_cell["tags"]
        require(len(registration_tags) == 1 and registration_tags[0]["text"] == translate(expected_match),
                f"{label}: registration tag row {row_index + 1}: {registration_tags} != {translate(expected_match)!r}")
        registration_tag = registration_tags[0]
        require(abs(registration_tag["leftInset"]) <= 1,
                f"{label}: registration tag not left-inset row {row_index + 1}: {registration_tag['leftInset']}")
        require(registration_tag["width"] <= registration_tag["contentWidth"] + 0.5,
                f"{label}: registration tag overflows cell row {row_index + 1}")
        if fixture.get("match_state") == 1:
            require(registration_tag["width"] < registration_tag["contentWidth"] - 5,
                    f"{label}: short registration tag stretched to cell width row {row_index + 1}")

        hbbs_tags = hbbs_cell["tags"]
        require(len(hbbs_tags) == 1 and hbbs_tags[0]["text"] == translate(expected_hbbs),
                f"{label}: device status tag row {row_index + 1}: {hbbs_tags} != {translate(expected_hbbs)!r}")
        hbbs_tag = hbbs_tags[0]
        require(hbbs_tag["contentScrollWidth"] <= hbbs_tag["contentClientWidth"] + 1 and
                hbbs_cell["cellScrollWidth"] <= hbbs_cell["cellClientWidth"] + 1,
                f"{label}: device status tag text overflows cell row {row_index + 1}: "
                f"tag={hbbs_tag['contentClientWidth']}/{hbbs_tag['contentScrollWidth']} "
                f"cell={hbbs_cell['cellClientWidth']}/{hbbs_cell['cellScrollWidth']}")

        if fixture.get("quarantine_reason"):
            require(fixture["quarantine_reason"] in registration_cell["text"],
                    f"{label}: quarantine reason missing row {row_index + 1}")
            truncated = any(text["scrollWidth"] > text["clientWidth"] + 1
                            for text in registration_cell["texts"])
            if truncated:
                require(registration_cell["triggerCount"] == 1,
                        f"{label}: quarantine reason disclosure count row {row_index + 1}: "
                        f"{registration_cell['triggerCount']}")
        else:
            require(registration_cell["triggerCount"] == 0,
                    f"{label}: plain registration row unexpectedly has a disclosure row {row_index + 1}")

        for field in fixture_columns:
            cell = row["cells"][COLUMN_INDEX[field]]
            expected_short = date_short_value(fixture, field)
            require(cell["text"] == expected_short,
                    f"{label}: {field} row {row_index + 1}: {cell['text']!r} != {expected_short!r}")
            require("UTC" not in cell["text"],
                    f"{label}: short date claims UTC row {row_index + 1} {field}: {cell['text']!r}")
            if expected_short != "—":
                require(re.fullmatch(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2}", cell["text"]) is not None,
                        f"{label}: short date format row {row_index + 1} {field}: {cell['text']!r}")
                require(cell["triggerCount"] == 1,
                        f"{label}: date disclosure missing row {row_index + 1} {field}")

        if fixture["id"] == "":
            require(row["cells"][COLUMN_INDEX["id"]]["text"] == "—",
                    f"{label}: empty ID is not an em dash row {row_index + 1}")
        if fixture["guid"] in (None, ""):
            require(row["cells"][COLUMN_INDEX["guid"]]["text"] == "—",
                    f"{label}: empty GUID is not an em dash row {row_index + 1}")

    long_cells = [
        (0, "hostname"), (0, "os"), (0, "username"), (0, "owner_group"), (0, "group_id"),
        (4, "match_state"), (5, "hostname"), (5, "os"), (5, "match_state"),
        (6, "match_state"),
    ]
    for row_index, column in long_cells:
        cell = geometry["rows"][row_index]["cells"][COLUMN_INDEX[column]]
        require(cell["triggerCount"] > 0,
                f"{label}: long value has no disclosure trigger row {row_index + 1} {column}")

    expected_snapshot = translate("DeviceSnapshotAt", time="1970-01-01 03:16")
    require(geometry["snapshotShort"] == expected_snapshot,
            f"{label}: snapshot label {geometry['snapshotShort']!r} != {expected_snapshot!r}")
    require("UTC" not in geometry["snapshotShort"],
            f"{label}: snapshot label claims UTC: {geometry['snapshotShort']!r}")


def check_base_devices(context, translate, lang, width, theme, output, report, label):
    page = context.new_page()
    pageerrors = []
    page.on("pageerror", lambda error: pageerrors.append(str(error)))
    page.goto(BASE + "/base/admin/#/admin/devices", wait_until="domcontentloaded")
    try:
        outcome = page.wait_for_function("""() => {
            if (document.querySelector('.devices-page')) return 'devices';
            if (document.querySelector('.not-found-page')) return 'missing';
            if (document.querySelector('.dashboard')) return 'redirected';
            if (document.querySelector('.login-card')) return 'login';
            if (document.querySelector('.app-main')?.children.length) return 'other';
            return false;
        }""", timeout=10000).json_value()
    except PlaywrightTimeoutError:
        outcome = "other"
    shell = page.locator(".app-main:visible, .login-card:visible, .not-found-page:visible")
    require(shell.count() > 0, f"{label}: base bundle rendered neither app shell nor login form")
    if outcome == "devices":
        try:
            expect(page.locator(".devices-page .el-table__body-wrapper tbody tr").first).to_be_visible(timeout=10000)
        except AssertionError:
            pass
    try:
        page.wait_for_load_state("networkidle", timeout=5000)
    except PlaywrightTimeoutError:
        pass
    page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")
    metrics = page.evaluate("""() => ({
        pageOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        mainOverflow: document.querySelector('.app-main')
            ? document.querySelector('.app-main').scrollWidth - document.querySelector('.app-main').clientWidth
            : null,
    })""")
    record = dict(kind="devices", label=label, revision="base", width=width, lang=lang,
                  theme=theme, legacy=True, rendered=outcome, pageerrors=pageerrors, **metrics)
    report.append(record)
    if output:
        page.screenshot(path=str(output / f"base-{label}-devices.png"),
                        full_page=True, animations="disabled")
    page.close()


def check_head_context(browser, width, height, lang, theme, output, report):
    label = f"{width}x{height}-{lang}-{theme}"
    translate = translator(lang)
    with new_context(browser, width, height, lang, theme) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="1970-01-01 03:16")
            check_head_devices(page, translate, lang, width, theme, output, report, label)
            illegal = [text for text in console_errors if "Illegal invocation" in text]
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not illegal, f"{label}: Illegal invocation console error: {illegal}")
        finally:
            page.close()


def visible_poppers(page):
    return page.locator(".disclosure-tooltip-popper:visible")


def close_poppers(page):
    page.keyboard.press("Escape")
    expect(visible_poppers(page)).to_have_count(0)
    # Keep the pointer from opening a hover-only tooltip after focus scrolls.
    page.mouse.move(0, 0)


def assert_popper(page, trigger, translate, expected_text, label):
    expect(visible_poppers(page)).to_have_count(1)
    popper = visible_poppers(page).first
    expect(popper).to_have_attribute("role", "tooltip")
    expect(popper).to_contain_text(expected_text)
    popper_id = popper.get_attribute("id")
    require(popper_id, f"{label}: popper has no id")
    expect(trigger).to_have_attribute("aria-describedby", popper_id)
    return popper


def check_date_disclosures(page, translate, lang, output, report, label):
    rows_fixture = rich_peer_fixture()["list"]
    cells = page.locator(".devices-page .el-table__body-wrapper tbody tr")
    cases = [
        (0, "last_online_time", "1970-01-01 03:16", server_full(rows_fixture[0]["last_online_time"])),
        (1, "last_online_time", "1970-01-01 03:16", server_full(rows_fixture[1]["last_online_time"])),
        (0, "last_hbbs_seen", "2026-01-10 12:00", server_full(rows_fixture[0]["last_hbbs_seen"])),
        (0, "last_sysinfo_at", "2026-01-10 13:00", server_full(rows_fixture[0]["last_sysinfo_at"])),
        (0, "created_at", "2026-01-10 12:00", server_full(rows_fixture[0]["created_at_unix"])),
        (0, "updated_at", "2026-01-10 12:01", server_full(rows_fixture[0]["updated_at_unix"])),
    ]
    for row_index, column, short, full in cases:
        cell = cells.nth(row_index).locator("td").nth(COLUMN_INDEX[column])
        expect(cell).to_have_text(short)
        trigger = cell.locator(".cell-text__trigger")
        expect(trigger).to_have_count(1)
        trigger.focus()
        assert_popper(page, trigger, translate, full, f"{label} {column}")
        close_poppers(page)

    snapshot_trigger = page.locator(".devices-page .peer-snapshot__time .cell-text__trigger")
    expect(snapshot_trigger).to_have_count(1)
    snapshot_trigger.focus()
    snapshot_full = translate("DeviceSnapshotAt", time=server_full(1000))
    assert_popper(page, snapshot_trigger, translate, snapshot_full, f"{label} snapshot")
    if output:
        page.screenshot(path=str(output / f"head-{label}-snapshot-tooltip.png"),
                        full_page=True, animations="disabled")
    close_poppers(page)
    report.append(dict(kind="date-disclosures", label=label, lang=lang,
                       checked=[f"{row + 1}:{column}:{full}" for row, column, _, full in cases]
                       + [f"snapshot:{snapshot_full}"]))


def exercise_device_status_tooltips(page, translate, output, report, label):
    rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
    known = rows.nth(0).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
    expect(known).to_have_accessible_name(translate("PeerStatusEnabled"))
    expect(known).to_have_attribute("aria-label", translate("PeerStatusEnabled"))

    known.hover()
    expected_known = translate("PeerStatusConfirmedAt", time=server_full(1768035600))
    popper = assert_popper(page, known, translate, expected_known, f"{label} hover status")
    require("Europe/Moscow, UTC+03:00" in popper.inner_text(),
            f"{label}: status tooltip lacks full Moscow zone")
    if output:
        page.screenshot(path=str(output / f"head-{label}-device-status-tooltip.png"),
                        full_page=True, animations="disabled")
    close_poppers(page)

    known.focus()
    assert_popper(page, known, translate, expected_known, f"{label} focus status")
    close_poppers(page)

    page.evaluate("""el => {
        const selector = 'button:not([disabled]), input:not([disabled]), select:not([disabled]), '
          + 'textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])';
        const all = [...document.querySelectorAll(selector)].filter(item => item.getClientRects().length);
        const index = all.indexOf(el);
        if (index > 0) all[index - 1].focus();
    }""", known.element_handle())
    page.keyboard.press("Tab")
    expect(known).to_be_focused()
    expect(visible_poppers(page)).to_have_count(1)
    expect(visible_poppers(page).first).to_contain_text(expected_known)
    close_poppers(page)

    page.locator(".page-header h1").click()
    expect(visible_poppers(page)).to_have_count(0)
    known.hover()
    expect(visible_poppers(page)).to_have_count(1)
    page.locator(".page-header h1").click()
    expect(visible_poppers(page)).to_have_count(0)

    unknown = rows.nth(2).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
    unknown.focus()
    assert_popper(page, unknown, translate, translate("PeerStatusUnknownHint"), f"{label} unknown status")
    close_poppers(page)

    disabled = rows.nth(1).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
    expect(disabled).to_have_attribute("aria-label", translate("PeerStatusDisabled"))
    disabled.focus()
    assert_popper(page, disabled, translate,
                  translate("PeerStatusConfirmedAt", time=server_full(1768035600)),
                  f"{label} disabled status")
    close_poppers(page)
    report.append(dict(kind="device-status-tooltips", label=label, lang="en",
                       checked=["hover", "focus", "tab", "escape", "outside", "unknown", "disabled"]))


def exercise_quarantine_reasons(page, translate, output, report, label):
    rows_fixture = rich_peer_fixture()["list"]
    rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
    short_cell = rows.nth(1).locator("td").nth(COLUMN_INDEX["match_state"])
    expect(short_cell).to_contain_text("duplicate-guid")
    expect(short_cell.locator(".cell-text__trigger")).to_have_count(0)
    long_names = {4: "en", 5: "ru", 6: "zh-CN"}
    for row_index, reason_lang in long_names.items():
        reason = rows_fixture[row_index]["quarantine_reason"]
        registration = rows.nth(row_index).locator("td").nth(COLUMN_INDEX["match_state"])
        expect(registration.locator(".cell-text__trigger")).to_have_count(1)
        trigger = registration.locator(".cell-text__trigger")
        if row_index == 4:
            trigger.hover()
        else:
            trigger.focus()
        popper = assert_popper(page, trigger, translate, reason, f"{label} quarantine {reason_lang}")
        bounds = popper.bounding_box()
        viewport = page.viewport_size
        require(bounds is not None and bounds["x"] >= 0 and
                bounds["x"] + bounds["width"] <= viewport["width"] + 1 and
                bounds["y"] >= 0 and bounds["y"] + bounds["height"] <= viewport["height"] + 1,
                f"{label}: {reason_lang} quarantine popper outside viewport {bounds}")
        wrap = popper.locator(".disclosure-tooltip__content").evaluate(
            "el => getComputedStyle(el).overflowWrap")
        require(wrap == "anywhere", f"{label}: {reason_lang} quarantine reason does not wrap: {wrap}")
        if output and row_index == 4:
            page.screenshot(path=str(output / f"head-{label}-quarantine-tooltip.png"),
                            full_page=True, animations="disabled")
        close_poppers(page)
        if row_index == 4:
            trigger.focus()
            assert_popper(page, trigger, translate, reason, f"{label} quarantine focus")
            close_poppers(page)
            page.locator(".page-header h1").click()
            expect(visible_poppers(page)).to_have_count(0)
            trigger.hover()
            expect(visible_poppers(page)).to_have_count(1)
            page.locator(".page-header h1").click()
            expect(visible_poppers(page)).to_have_count(0)
    report.append(dict(kind="quarantine-tooltip", label=label, lang="en",
                       rows=[5, 6, 7], checked=["empty", "short", "long-en", "long-ru", "long-zh",
                                                "hover", "focus", "escape", "outside", "single-popper"]))


def check_en_interactions(browser, output, report):
    width, height, lang, theme = 1280, 800, "en", "light"
    label = f"{width}x{height}-{lang}-{theme}"
    translate = translator(lang)
    with new_context(browser, width, height, lang, theme) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="1970-01-01 03:16")
            check_date_disclosures(page, translate, lang, output, report, label)
            exercise_device_status_tooltips(page, translate, output, report, label)
            exercise_quarantine_reasons(page, translate, output, report, label)
            require(not pageerrors, f"{label}: interactions pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: interactions Illegal invocation")
        finally:
            page.close()


def check_localized_tooltips(browser, lang, theme, output, report):
    width, height = 1280, 800
    label = f"{width}x{height}-{lang}-{theme}-localized"
    translate = translator(lang)
    rows_fixture = rich_peer_fixture()["list"]
    quarantine_row = {"ru": 5, "zh-CN": 6}[lang]
    reason = rows_fixture[quarantine_row]["quarantine_reason"]
    with new_context(browser, width, height, lang, theme) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="1970-01-01 03:16")
            rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
            known = rows.nth(0).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
            known.hover()
            assert_popper(page, known, translate,
                          translate("PeerStatusConfirmedAt", time=server_full(1768035600)),
                          f"{label} status")
            close_poppers(page)

            snapshot = page.locator(".devices-page .peer-snapshot__time .cell-text__trigger")
            snapshot.focus()
            assert_popper(page, snapshot, translate,
                          translate("DeviceSnapshotAt", time=server_full(1000)),
                          f"{label} snapshot")
            close_poppers(page)

            registration = rows.nth(quarantine_row).locator("td").nth(COLUMN_INDEX["match_state"])
            trigger = registration.locator(".cell-text__trigger")
            expect(trigger).to_have_count(1)
            trigger.focus()
            assert_popper(page, trigger, translate, reason, f"{label} quarantine")
            close_poppers(page)
            require(not pageerrors, f"{label}: localized pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: localized Illegal invocation")
            report.append(dict(kind="localized-tooltips", label=label, lang=lang,
                               checked=["status", "snapshot", "quarantine"]))
        finally:
            page.close()


def check_narrow_quarantine(browser, output, report):
    width, height, lang, theme = 390, 844, "ru", "light"
    label = f"{width}x{height}-{lang}-{theme}-quarantine"
    translate = translator(lang)
    rows_fixture = rich_peer_fixture()["list"]
    reason = rows_fixture[5]["quarantine_reason"]
    with new_context(browser, width, height, lang, theme) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="1970-01-01 03:16")
            require(page.evaluate("document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1"),
                    f"{label}: narrow page overflow before tooltip")
            cell = page.locator(".devices-page .el-table__body-wrapper tbody tr").nth(5).locator(
                "td").nth(COLUMN_INDEX["match_state"])
            trigger = cell.locator(".cell-text__trigger")
            expect(trigger).to_have_count(1)
            trigger.focus()
            popper = assert_popper(page, trigger, translate, reason, label)
            bounds = popper.bounding_box()
            require(bounds is not None and bounds["x"] >= 0 and
                    bounds["x"] + bounds["width"] <= width + 1 and
                    bounds["y"] >= 0 and bounds["y"] + bounds["height"] <= height + 1,
                    f"{label}: narrow quarantine popper outside viewport {bounds}")
            content = popper.locator(".disclosure-tooltip__content")
            sizes = content.evaluate("el => ({ wrap: getComputedStyle(el).overflowWrap, sw: el.scrollWidth, cw: el.clientWidth })")
            require(sizes["wrap"] == "anywhere" and sizes["sw"] <= sizes["cw"] + 1,
                    f"{label}: long reason does not wrap in narrow popper: {sizes}")
            require(page.evaluate("document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1"),
                    f"{label}: narrow page overflow after long reason tooltip")
            if output:
                page.screenshot(path=str(output / f"head-{label}-tooltip.png"),
                                full_page=True, animations="disabled")
            close_poppers(page)
            require(not pageerrors, f"{label}: narrow quarantine pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: narrow quarantine Illegal invocation")
            report.append(dict(kind="quarantine-tooltip-narrow", label=label, lang=lang,
                               checked=["viewport", "wrap", "escape", "page-overflow"]))
        finally:
            page.close()


def check_touch_tooltip(browser, output, report):
    width, height, lang, theme = 1280, 800, "en", "light"
    label = f"{width}x{height}-{lang}-{theme}-touch"
    translate = translator(lang)
    with new_context(browser, width, height, lang, theme, touch=True) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="1970-01-01 03:16")
            trigger = page.locator(".devices-page .el-table__body-wrapper tbody tr").first.locator(
                "td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
            trigger.tap()
            expected = translate("PeerStatusConfirmedAt", time=server_full(1768035600))
            assert_popper(page, trigger, translate, expected, label)
            if output:
                page.screenshot(path=str(output / f"head-{label}-tooltip.png"),
                                full_page=True, animations="disabled")
            page.locator(".page-header h1").tap()
            expect(visible_poppers(page)).to_have_count(0)
            trigger.tap()
            expect(visible_poppers(page)).to_have_count(1)
            page.locator(".page-header h1").tap()
            expect(visible_poppers(page)).to_have_count(0)
            require(not pageerrors, f"{label}: touch pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: touch Illegal invocation")
            report.append(dict(kind="touch-tooltip", label=label, checked=["tap-open", "tap-outside-close", "single-popper"]))
        finally:
            page.close()


def check_default_columns_actions(browser, width, height, lang, theme, output, report):
    label = f"{width}x{height}-{lang}-{theme}-default-columns"
    translate = translator(lang)
    with new_context(browser, width, height, lang, theme, all_columns=False) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="1970-01-01 03:16")
            geometry = page.evaluate(GEOMETRY_JS)
            require(geometry["pageOverflow"] <= 1 and geometry["mainOverflow"] <= 1,
                    f"{label}: page/main overflow {geometry['pageOverflow']}/{geometry['mainOverflow']}")
            require(not geometry["scrollableX"],
                    f"{label}: default columns unexpectedly overflow horizontally")
            require(geometry["scrollContainerScrollWidth"] <= geometry["scrollContainerClientWidth"] + 1,
                    f"{label}: default columns have internal horizontal overflow")
            require(geometry["actionPosition"] in ("sticky", "fixed"),
                    f"{label}: Actions cell is {geometry['actionPosition']!r}, expected sticky/fixed without overflow")
            require(geometry["actionRect"]["left"] >= geometry["previousCellRight"] - 0.5 and
                    geometry["actionRect"]["right"] <= geometry["scrollerRight"] + 1 and
                    geometry["actionRect"]["left"] >= geometry["scrollerLeft"] - 1,
                    f"{label}: Actions cell overlaps or escapes the table")
            if output:
                page.screenshot(path=str(output / f"head-{label}.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="default-columns-actions", label=label, legacy=False,
                               **summarize_geometry(geometry)))
        finally:
            page.close()


def check_time_states(browser, state, output, report):
    label = f"server-time-{state}"
    translate = translator("en")
    state_label = translate(TIME_STATE_KEYS[state])
    server_time = server_time_fields(state=state)
    fail = ({"config/app": (503, "server time config unavailable"),
             "config/all": (503, "server time config unavailable")}
            if state == "error" else None)
    rows_fixture = rich_peer_fixture()["list"]
    date_fields = ("last_online_time", "last_hbbs_seen", "last_sysinfo_at",
                   "created_at", "updated_at")
    with new_context(browser, 1280, 800, "en", "light", server_time=server_time,
                     fail=fail) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, state_label=state_label)
            page_text = page.locator(".devices-page").inner_text()
            require("UTC" not in page_text, f"{label}: unavailable server time claims UTC")
            require("1970-01-01" not in page_text and "2026-01-10" not in page_text and
                    "2026-01-02" not in page_text,
                    f"{label}: unavailable server time invented formatted instants")
            snapshot = page.locator(".devices-page .peer-snapshot")
            expect(snapshot).to_contain_text(translate("DeviceSnapshotAt", time=state_label))

            rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
            for row_index, fixture in enumerate(rows_fixture):
                for field in date_fields:
                    raw = (fixture.get(field + "_unix")
                           if field in ("created_at", "updated_at") else fixture.get(field))
                    blank = raw in (None, "") or (isinstance(raw, (int, float)) and raw == 0)
                    cell = rows.nth(row_index).locator("td").nth(COLUMN_INDEX[field])
                    if blank:
                        expect(cell).to_have_text("—")
                        expect(cell.locator(".server-date__state--unavailable")).to_have_count(0)
                        expect(cell.locator(".visually-hidden")).to_have_count(0)
                        continue
                    unavailable = cell.locator(".server-date__state--unavailable")
                    expect(unavailable).to_have_count(1)
                    expect(unavailable).to_be_visible()
                    expect(unavailable).to_have_attribute("data-state", state)
                    expect(unavailable).to_contain_text(state_label)
                    expect(unavailable.locator(".cell-text")).to_be_visible()
                    expect(unavailable.locator(".visually-hidden")).to_have_count(0)
                    expect(unavailable.locator("[aria-hidden='true']")).to_have_count(0)
                    cell_text = unavailable.inner_text().strip()
                    require(state_label in cell_text and cell_text != "—",
                            f"{label}: unavailable date is not the visible state label "
                            f"row {row_index + 1} {field}: {cell_text!r}")
                    if unavailable.locator(".cell-text__trigger").count():
                        expect(unavailable.locator(".cell-text__trigger")).to_have_attribute(
                            "aria-label", state_label)

            hbbs_trigger = rows.nth(0).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
            hbbs_trigger.focus()
            expected_hint = translate("PeerStatusConfirmedUnavailable", reason=state_label)
            assert_popper(page, hbbs_trigger, translate, expected_hint, f"{label} status hint")
            popper_text = visible_poppers(page).first.inner_text()
            require("UTC" not in popper_text and "12:00" not in popper_text,
                    f"{label}: status tooltip invented a time: {popper_text!r}")
            close_poppers(page)
            if output:
                page.screenshot(path=str(output / f"head-{label}-devices.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: devices pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: devices Illegal invocation")
        finally:
            page.close()

        page, pageerrors, console_errors = open_page(context, "/admin/server/config", ".product-settings")
        try:
            page.locator(".product-settings .setting-row").first.wait_for()
            page.wait_for_load_state("networkidle")
            page.locator(".product-settings").get_by_role(
                "tab", name=translate("ProductConnection"), exact=False).click()
            timezone = page.locator(".page-section").filter(
                has=page.locator(".page-section__title", has_text=translate("ProductServerTimezone")))
            expect(timezone).to_be_visible()
            expect(timezone.locator(".server-timezone")).to_contain_text(state_label)
            expect(timezone.locator(".server-timezone code")).to_have_count(0)
            expect(timezone.locator(".server-timezone input, .server-timezone select, "
                                    ".server-timezone button, .server-timezone textarea")).to_have_count(0)
            require("UTC" not in timezone.inner_text(), f"{label}: server config claims UTC")
            require(not pageerrors, f"{label}: config pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: config Illegal invocation")
        finally:
            page.close()

        page, pageerrors, console_errors = open_page(context, "/admin/server/metrics", ".metrics-page")
        try:
            page.wait_for_load_state("networkidle")
            updated = page.locator(".metrics-page .metrics-updated")
            expect(updated).to_contain_text(state_label)
            require("UTC" not in updated.inner_text(), f"{label}: metrics claims UTC")
            require(not pageerrors, f"{label}: metrics pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: metrics Illegal invocation")
        finally:
            page.close()

        page, pageerrors, console_errors = open_page(context, "/dashboard", ".dashboard")
        try:
            page.wait_for_load_state("networkidle")
            times = page.locator(".dashboard-snapshot-time")
            expect(times).to_have_count(3)
            for index in range(3):
                expect(times.nth(index)).to_contain_text(state_label)
            activity = page.locator(".dashboard .activity-item")
            expect(activity).to_have_count(2)
            activity_state = activity.nth(0).locator(
                ".activity-time .server-date__state--unavailable")
            expect(activity_state).to_have_count(1)
            expect(activity_state).to_contain_text(state_label)
            expect(activity_state.locator(".visually-hidden")).to_have_count(0)
            legacy_time = activity.nth(1).locator(".activity-time")
            expect(legacy_time).to_have_text(
                f"2026-01-09 08:30:00 ({translate('AuditUnknownTimezone')})")
            expect(legacy_time.locator(".server-date__state--unavailable")).to_have_count(0)
            expect(legacy_time.locator(".visually-hidden")).to_have_count(0)
            require("UTC" not in page.locator(".dashboard").inner_text(),
                    f"{label}: dashboard claims UTC")
            require(not pageerrors, f"{label}: dashboard pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: dashboard Illegal invocation")
        finally:
            page.close()
        report.append(dict(kind="server-time-state", label=label, state=state,
                           checked=["devices", "empty-dates", "status-tooltip", "server-config",
                                    "metrics", "dashboard", "legacy-unavailable"]))


def check_server_config(browser, output, report):
    label = "server-config-en-light"
    translate = translator("en")
    with new_context(browser, 1280, 800, "en", "light") as context:
        page, pageerrors, console_errors = open_page(context, "/admin/server/config", ".product-settings")
        try:
            page.locator(".product-settings .setting-row").first.wait_for()
            page.wait_for_load_state("networkidle")
            page.locator(".product-settings").get_by_role(
                "tab", name=translate("ProductConnection"), exact=False).click()
            timezone = page.locator(".page-section").filter(
                has=page.locator(".page-section__title", has_text=translate("ProductServerTimezone")))
            expect(timezone).to_be_visible()
            expect(timezone.locator(".server-timezone")).to_contain_text("Europe/Moscow")
            expect(timezone.locator(".server-timezone__meta")).to_have_text("MSK · UTC+03:00")
            expect(timezone.locator("input, select, button, textarea, [contenteditable='true']")).to_have_count(0)
            expect(timezone.locator(".server-timezone")).to_have_attribute("role", "status")
            if output:
                page.screenshot(path=str(output / "head-1280x800-en-light-server-config.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="server-config", label=label,
                               checked=["Europe/Moscow", "MSK · UTC+03:00", "read-only"]))
        finally:
            page.close()


def check_metrics(browser, output, report):
    translate = translator("en")
    with new_context(browser, 1280, 800, "en", "light") as context:
        page, pageerrors, console_errors = open_page(context, "/admin/server/metrics", ".metrics-page")
        try:
            expect(page.locator(".metrics-page .el-table[aria-busy='false']")).to_be_visible()
            table = page.locator(".metrics-page .data-table")
            expect(table).to_have_count(1)
            headers = table.locator(".el-table__header-wrapper th .cell")
            expect(headers).to_have_text([
                translate("MetricsClass"), translate("MetricsScope"), translate("MetricsCount"),
            ])
            rows = table.locator(".el-table__body-wrapper tbody tr")
            expect(rows).to_have_count(2)
            expect(rows.nth(0)).to_contain_text("public")
            expect(rows.nth(0)).to_contain_text("ip")
            expect(rows.nth(0)).to_contain_text("12")
            expect(rows.nth(1)).to_contain_text("user")
            expect(rows.nth(1)).to_contain_text("global")
            expect(rows.nth(1)).to_contain_text("3")
            updated = page.locator(".metrics-page .metrics-updated")
            short_text = updated.inner_text()
            require(re.search(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2}", short_text) is not None,
                    f"metrics: updated label lacks server time: {short_text!r}")
            require("UTC" not in short_text, f"metrics: short updated label claims UTC: {short_text!r}")
            trigger = updated.locator(".cell-text__trigger")
            expect(trigger).to_have_count(1)
            trigger.focus()
            popper = assert_popper(page, trigger, translate, "Europe/Moscow, UTC+03:00", "metrics updated")
            require(re.search(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \(Europe/Moscow, UTC\+03:00\)",
                              popper.inner_text()) is not None,
                    f"metrics: full updated disclosure malformed: {popper.inner_text()!r}")
            if output:
                page.screenshot(path=str(output / "head-1280x800-en-light-metrics.png"),
                                full_page=True, animations="disabled")
            close_poppers(page)
            require(not pageerrors, f"metrics: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    "metrics: Illegal invocation")
        finally:
            page.close()

    empty = metrics_fixture()
    empty["api"]["rate_limit_denials"] = []
    with new_context(browser, 1280, 800, "en", "light", override={"metrics": empty}) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/server/metrics", ".metrics-page")
        try:
            page.wait_for_load_state("networkidle")
            expect(page.locator(".metrics-page .data-table")).to_have_count(0)
            expect(page.locator(".metrics-page .metrics-muted").filter(
                has_text=translate("MetricsNoDenials"))).to_be_visible()
            if output:
                page.screenshot(path=str(output / "head-1280x800-en-light-metrics-empty.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"metrics empty: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    "metrics empty: Illegal invocation")
            report.append(dict(kind="metrics", label="1280x800-en-light",
                               rows=2, empty=True, checked=["rows", "empty", "date-disclosure"]))
        finally:
            page.close()


def check_dashboard(browser, output, report):
    translate = translator("en")
    with new_context(browser, 1280, 800, "en", "light") as context:
        page, pageerrors, console_errors = open_page(context, "/dashboard", ".dashboard")
        try:
            expect(page.locator(".kpi-panel .kpi-value").first).to_have_text("3 / 8")
            expect(page.locator(".kpi-panel .kpi-value")).to_have_text(["3 / 8", "4 / 1", "3", "2", "1", "2"])
            page.wait_for_load_state("networkidle")
            times = page.locator(".dashboard-snapshot-time")
            expect(times).to_have_count(3)
            presence = times.nth(1)
            expect(presence).to_contain_text("1970-01-01 03:16")
            for index in range(3):
                text = times.nth(index).inner_text()
                require("UTC" not in text, f"dashboard: snapshot short label claims UTC: {text!r}")
                require(re.search(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2}", text) is not None,
                        f"dashboard: snapshot short label lacks time: {text!r}")
            presence_trigger = presence.locator(".cell-text__trigger")
            expect(presence_trigger).to_have_count(1)
            presence_trigger.focus()
            presence_full = translate("DashboardPresenceSnapshotAt", time=server_full(1000))
            assert_popper(page, presence_trigger, translate, presence_full, "dashboard presence")
            close_poppers(page)

            received_trigger = times.nth(0).locator(".cell-text__trigger")
            expect(received_trigger).to_have_count(1)
            received_trigger.focus()
            expect(visible_poppers(page)).to_have_count(1)
            received_text = visible_poppers(page).first.inner_text()
            require(re.search(r"\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \(Europe/Moscow, UTC\+03:00\)",
                              received_text) is not None,
                    f"dashboard: received disclosure malformed: {received_text!r}")
            require(translate("DashboardReceivedAt", time="").split("{")[0] in received_text,
                    f"dashboard: received disclosure lost label: {received_text!r}")
            close_poppers(page)

            activity = page.locator(".dashboard .activity-item")
            expect(activity).to_have_count(2)
            first_time = activity.nth(0).locator(".activity-time")
            expect(first_time).to_have_text("2026-01-10 12:00")
            activity_trigger = first_time.locator(".cell-text__trigger")
            expect(activity_trigger).to_have_count(1)
            activity_trigger.focus()
            assert_popper(page, activity_trigger, translate, server_full(1768035600), "dashboard activity")
            close_poppers(page)
            legacy_time = activity.nth(1).locator(".activity-time")
            expect(legacy_time).to_have_text(f"2026-01-09 08:30:00 ({translate('AuditUnknownTimezone')})")
            expect(legacy_time.locator(".cell-text__trigger")).to_have_count(0)
            require("UTC" not in activity.nth(1).inner_text(),
                    "dashboard: legacy wall time claims UTC")
            if output:
                page.screenshot(path=str(output / "head-1280x800-en-light-dashboard.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"dashboard: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    "dashboard: Illegal invocation")
            report.append(dict(kind="dashboard", label="1280x800-en-light",
                               checked=["received", "presence", "activity", "legacy"]))
        finally:
            page.close()


def check_history_range_picker(browser, output, report):
    label = "history-range-picker-en-light"
    translate = translator("en")
    requests = []

    def handler(route):
        requests.append(route.request.url)
        mock_table_api(route, server_time=NEW_YORK)

    with new_context(browser, 1280, 800, "en", "light", server_time=NEW_YORK,
                     handler=handler) as context:
        page, pageerrors, console_errors = open_page(
            context, "/admin/monitoring/login-logs", ".monitoring-page")
        try:
            table = page.locator(".monitoring-page .data-table")
            rows = table.locator(".el-table__body-wrapper tbody tr")
            expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
            expect(rows).to_have_count(2)
            page.wait_for_load_state("networkidle")
            picker = page.locator(".filter-bar .server-date-time-picker--range")
            expect(picker).to_have_count(1)
            expect(picker.locator("input")).to_have_count(2)
            expect(page.locator(".filter-bar .el-date-editor, .filter-bar .el-date-picker")).to_have_count(0)
            start = picker.get_by_placeholder(translate("HistoryRangeFrom"))
            end = picker.get_by_placeholder(translate("HistoryRangeTo"))
            expect(start).to_be_visible()
            expect(end).to_be_visible()
            require(start.get_attribute("aria-label") ==
                    f"{translate('HistoryCreatedRange')} — {translate('HistoryRangeFrom')}",
                    f"{label}: range start accessible label changed: "
                    f"{start.get_attribute('aria-label')!r}")
            require(end.get_attribute("aria-label") ==
                    f"{translate('HistoryCreatedRange')} — {translate('HistoryRangeTo')}",
                    f"{label}: range end accessible label changed: "
                    f"{end.get_attribute('aria-label')!r}")
            require(not start.get_attribute("aria-describedby") and
                    not end.get_attribute("aria-describedby"),
                    f"{label}: ready range inputs still reference a status cause")
            field = page.locator(".filter-bar__field").filter(
                has=page.locator(".server-date-time-picker--range"))
            error = field.locator(".el-form-item__error[role='alert']")
            filter_button = page.locator(".filter-bar__form").get_by_role(
                "button", name=translate("Filter"), exact=True)
            export_button = page.locator(".filter-bar__actions").get_by_role(
                "button", name=translate("Export"), exact=True)

            def list_requests():
                return [url for url in requests
                        if urlparse(url).path.endswith("/login_log/list")]

            initial_requests = len(list_requests())
            require(initial_requests >= 1,
                    f"{label}: initial login log list request missing")

            start.fill("2026-01-10 12:00")
            end.fill("2026-01-10 11:00")
            filter_button.click()
            expect(error).to_be_visible()
            expect(error).to_have_text(translate("HistoryRangeOrder"))
            page.wait_for_timeout(150)
            require(len(list_requests()) == initial_requests,
                    f"{label}: invalid range order still requested the list")
            expect(page.locator(".monitoring-page")).not_to_contain_text(translate("FailedToLoad"))
            expect(rows).to_have_count(2)

            export_button.click()
            expect(page.locator(".el-message--error").filter(
                has_text=translate("HistoryRangeOrder")).last).to_be_visible()
            page.wait_for_timeout(150)
            require(len(list_requests()) == initial_requests,
                    f"{label}: invalid range export still requested the list")
            expect(page.locator(".monitoring-page")).not_to_contain_text(translate("FailedToLoad"))

            start.fill("2026-03-08 02:30")
            end.fill("2026-03-08 04:00")
            filter_button.click()
            expect(error).to_have_text(translate("HistoryRangeNonexistent"))
            page.wait_for_timeout(150)
            require(len(list_requests()) == initial_requests,
                    f"{label}: DST-gap range still requested the list")
            export_button.click()
            expect(page.locator(".el-message--error").filter(
                has_text=translate("HistoryRangeNonexistent")).last).to_be_visible()
            page.wait_for_timeout(150)
            require(len(list_requests()) == initial_requests,
                    f"{label}: DST-gap export still requested the list")

            start.fill("2026-01-10 12:00")
            end.fill("2026-01-10 13:00")
            expect(error).to_have_count(0)
            with page.expect_request(
                    lambda request: urlparse(request.url).path.endswith("/login_log/list")) as request_info:
                filter_button.click()
            query = parse_qs(urlparse(request_info.value.url).query)
            require(query.get("created_from") == ["2026-01-10T17:00:00.000Z"],
                    f"{label}: start wall time did not convert in server zone: {query}")
            require(query.get("created_to") == ["2026-01-10T18:00:00.000Z"],
                    f"{label}: end wall time did not convert in server zone: {query}")
            expect(error).to_have_count(0)
            expect(rows).to_have_count(2)
            if output:
                page.screenshot(path=str(output / f"head-{label}-range.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            require(not [text for text in console_errors if "Failed to load" in text],
                    f"{label}: list error console noise: {console_errors}")
            report.append(dict(kind="history-range-picker", label=label,
                               checked=["naive-range-inputs", "order", "dst-nonexistent",
                                        "export-error", "no-list-error", "zone-conversion"]))
        finally:
            page.close()

    with new_context(browser, 1280, 800, "en", "light",
                     server_time=server_time_fields(state="invalid")) as context:
        page, pageerrors, console_errors = open_page(
            context, "/admin/monitoring/login-logs", ".monitoring-page")
        try:
            picker = page.locator(".filter-bar .server-date-time-picker--range")
            expect(picker).to_have_count(1)
            inputs = picker.locator("input")
            expect(inputs).to_have_count(2)
            for index in range(2):
                expect(inputs.nth(index)).to_be_disabled()
            status = picker.locator(".server-date-time-picker__status[role='status']")
            expect(status).to_have_count(1)
            expect(status).to_be_visible()
            expect(status).to_have_text(translate("ServerTimeZoneInvalid"))
            status_id = status.get_attribute("id")
            require(status_id, f"{label}: range status cause has no id")
            for index in range(2):
                expect(inputs.nth(index)).to_have_attribute("aria-describedby", status_id)
            expect(page.locator(".filter-bar .el-date-editor, .filter-bar .el-date-picker")).to_have_count(0)
            require(not pageerrors, f"{label} invalid timezone pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label} invalid timezone Illegal invocation")
        finally:
            page.close()


def check_device_token_picker(browser, output, report):
    label = "device-token-picker-en-light"
    translate = translator("en")
    create_payloads = []
    created = {
        "token": {
            "id": 9, "name": "Browser token", "scopes": "devices:read",
            "created_by_user_id": 1, "expires_at": 0, "revoked_at": 0, "last_used_at": 0,
            "created_at": "2026-01-10 04:00:00", "created_at_unix": 1768035600,
            "updated_at": "2026-01-10 04:00:00", "updated_at_unix": 1768035600,
        },
        "secret": "dfd_test_secret_value",
    }

    def handler(route):
        if urlparse(route.request.url).path.endswith("/device_token/create"):
            create_payloads.append(route.request.post_data_json)
        mock_table_api(route, server_time=NEW_YORK,
                       override={"device_token/create": created})

    with new_context(browser, 1280, 800, "en", "light", server_time=NEW_YORK,
                     handler=handler) as context:
        page, pageerrors, console_errors = open_page(
            context, "/admin/device-tokens", ".device-token-page")
        try:
            table = page.locator(".device-token-page .data-table")
            expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
            expect(table.locator(".el-table__body-wrapper tbody tr")).to_have_count(3)
            page.get_by_role("button", name=translate("DeviceTokenCreate"), exact=True).click()
            dialog = page.get_by_role("dialog", name=translate("DeviceTokenCreate"))
            expect(dialog).to_be_visible()
            picker = dialog.locator(".server-date-time-picker")
            expect(picker).to_have_count(1)
            expect(picker.locator(".server-date-time-picker--range")).to_have_count(0)
            expect(picker.locator("input")).to_have_count(1)
            input_el = picker.locator("input")
            expect(input_el).to_be_enabled()
            expect(input_el).to_have_attribute("placeholder", translate("ServerDateTimePlaceholder"))
            require(input_el.get_attribute("aria-label") ==
                    f"{translate('DeviceTokenExpiry')} — {translate('ServerDateTimePlaceholder')}",
                    f"{label}: expiry picker accessible label changed: "
                    f"{input_el.get_attribute('aria-label')!r}")
            require(not input_el.get_attribute("aria-describedby"),
                    f"{label}: ready expiry picker still references a status cause")
            expect(picker.locator(".server-date-time-picker__status")).to_have_count(0)
            expect(dialog.locator(".el-date-editor, .el-date-picker")).to_have_count(0)
            input_el.click()
            expect(page.locator(".el-picker-panel:visible")).to_have_count(0)

            dialog.locator(".el-form-item").filter(
                has_text=translate("DeviceTokenName")).locator("input").fill("Browser token")
            dialog.locator(".el-checkbox").filter(
                has_text=translate("DeviceTokenScopeDevicesRead")).click()
            input_el.fill("not-a-date")
            dialog.get_by_role("button", name=translate("Create"), exact=True).click()
            inline_error = dialog.locator(".inline-error[role='alert']")
            expect(inline_error).to_be_visible()
            expect(inline_error).to_contain_text(translate("DeviceTokenExpiryInvalid"))
            require(not create_payloads, f"{label}: invalid expiry submitted a create request")

            input_el.fill("2030-01-10 12:00")
            expect(inline_error).to_have_count(0)
            with page.expect_response(
                    lambda response: urlparse(response.url).path.endswith("/device_token/create")) as response_info:
                dialog.get_by_role("button", name=translate("Create"), exact=True).click()
            require(response_info.value.ok, f"{label}: create response was not delivered")
            expected_expiry = int(datetime.datetime(
                2030, 1, 10, 17, tzinfo=datetime.timezone.utc).timestamp())
            require(len(create_payloads) == 1 and create_payloads[0] == {
                "name": "Browser token",
                "scopes": ["devices:read"],
                "expires_at": expected_expiry,
            }, f"{label}: create payload did not use the server wall-clock zone: {create_payloads}")
            secret_dialog = page.get_by_role("dialog", name=translate("DeviceTokenSecretTitle"))
            expect(secret_dialog).to_be_visible()
            expect(secret_dialog).to_contain_text(created["secret"])
            secret_dialog.get_by_role("button", name=translate("Close"), exact=True).click()
            expect(secret_dialog).not_to_be_visible()
            if output:
                page.screenshot(path=str(output / f"head-{label}.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="device-token-picker", label=label,
                               checked=["single-input", "invalid-format", "payload-zone"]))
        finally:
            page.close()

    with new_context(browser, 1280, 800, "en", "light",
                     server_time=server_time_fields(state="invalid")) as context:
        page, pageerrors, console_errors = open_page(
            context, "/admin/device-tokens", ".device-token-page")
        try:
            table = page.locator(".device-token-page .data-table")
            expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
            page.get_by_role("button", name=translate("DeviceTokenCreate"), exact=True).click()
            dialog = page.get_by_role("dialog", name=translate("DeviceTokenCreate"))
            expect(dialog).to_be_visible()
            picker = dialog.locator(".server-date-time-picker")
            input_el = picker.locator("input")
            expect(input_el).to_be_disabled()
            status = picker.locator(".server-date-time-picker__status[role='status']")
            expect(status).to_have_count(1)
            expect(status).to_be_visible()
            expect(status).to_have_text(translate("ServerTimeZoneInvalid"))
            status_id = status.get_attribute("id")
            require(status_id, f"{label}: unavailable picker status has no id")
            expect(input_el).to_have_attribute("aria-describedby", status_id)
            expect(picker.locator(".el-date-editor, .el-date-picker")).to_have_count(0)
            require(not pageerrors, f"{label} unavailable pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label} unavailable Illegal invocation")
            report.append(dict(kind="device-token-picker-disabled", label=label,
                               checked=["single-input-disabled", "status-cause"]))
        finally:
            page.close()


def check_clock_guard(browser, output, report):
    with new_context(browser, 1280, 800, "en", "light") as context:
        for name, route, selector in CLOCK_ROUTES:
            page = context.new_page()
            pageerrors = []
            console_errors = []
            page.on("pageerror", lambda error: pageerrors.append(str(error)))
            page.on("console", lambda message: console_errors.append(message.text)
                    if message.type == "error" else None)
            try:
                page.goto(BASE + "/admin/#" + route, wait_until="domcontentloaded")
                expect(page.locator(selector).first).to_be_visible()
                page.wait_for_load_state("networkidle")
                page.wait_for_timeout(400)
                illegal = [text for text in console_errors if "Illegal invocation" in text]
                other = [text for text in console_errors if "Illegal invocation" not in text]
                require(not pageerrors, f"clock guard {name}: pageerror: {pageerrors}")
                require(not illegal, f"clock guard {name}: Illegal invocation console errors: {illegal}")
                report.append(dict(kind="clock-guard", route=route, name=name,
                                   pageerrors=0, illegal_invocation=0, other_console_errors=other))
            finally:
                page.close()


def main():
    raw = os.environ.get("DESKFORGE_VISUAL_OUTPUT")
    output = Path(raw) / "table" if raw else None
    if output:
        output.mkdir(parents=True, exist_ok=True)
    report = []
    revisions = ["base", "head"] if os.environ.get("DESKFORGE_VISUAL_BASE_DIST") else ["head"]
    channel = os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL") or None
    passed_contexts = 0

    def checked(label, action):
        try:
            action()
        except Exception as error:
            print(f"FAIL table UI {label}: {error}", flush=True)
            raise

    try:
        with sync_playwright() as playwright, playwright.chromium.launch(channel=channel) as browser:
            for revision in revisions:
                for width, height, lang, theme in MATRIX + NARROW_MATRIX:
                    label = f"{width}x{height}-{lang}-{theme}"
                    translate = translator(lang)
                    if revision == "base":
                        def action(width=width, height=height, lang=lang, theme=theme,
                                   label=label, translate=translate):
                            with new_context(browser, width, height, lang, theme) as context:
                                check_base_devices(context, translate, lang, width, theme,
                                                   output, report, label)
                        checked(f"base {label}", action)
                    else:
                        checked(f"head {label}", lambda width=width, height=height, lang=lang,
                                theme=theme: check_head_context(
                                    browser, width, height, lang, theme, output, report))
                    passed_contexts += 1
                    print(f"PASS table UI {revision} {width}x{height} {lang} {theme}", flush=True)

            checked("head en interactions", lambda: check_en_interactions(
                browser, output, report))
            print("PASS table UI head en interactions (dates/status/quarantine)", flush=True)
            for lang in ("ru", "zh-CN"):
                checked(f"head localized tooltips {lang}", lambda lang=lang: check_localized_tooltips(
                    browser, lang, "light", output, report))
                print(f"PASS table UI head localized tooltips {lang}", flush=True)
            checked("head narrow quarantine", lambda: check_narrow_quarantine(browser, output, report))
            print("PASS table UI head narrow quarantine 390x844", flush=True)
            checked("head touch tooltip", lambda: check_touch_tooltip(browser, output, report))
            print("PASS table UI head touch tooltip 1280x800", flush=True)
            checked("head default columns 1920", lambda: check_default_columns_actions(
                browser, 1920, 1080, "en", "light", output, report))
            checked("head default columns 3440", lambda: check_default_columns_actions(
                browser, 3440, 1440, "zh-CN", "dark", output, report))
            print("PASS table UI head default-columns Actions sticky 1920/3440", flush=True)
            for state in ("unset", "invalid", "unsupported", "error", "unavailable"):
                checked(f"head server time {state}", lambda state=state: check_time_states(
                    browser, state, output, report))
                print(f"PASS table UI head server time {state}", flush=True)
            checked("head server config", lambda: check_server_config(browser, output, report))
            checked("head metrics", lambda: check_metrics(browser, output, report))
            checked("head dashboard", lambda: check_dashboard(browser, output, report))
            print("PASS table UI head config/metrics/dashboard", flush=True)
            checked("head history range picker", lambda: check_history_range_picker(
                browser, output, report))
            print("PASS table UI head history range picker (order/DST/export/zone)", flush=True)
            checked("head device token picker", lambda: check_device_token_picker(
                browser, output, report))
            print("PASS table UI head device token picker (single input/validation/disabled cause)", flush=True)
            checked("head clock guard", lambda: check_clock_guard(browser, output, report))
            print("PASS table UI head clock guard routes", flush=True)
    finally:
        if output:
            (output / "report.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
    print(f"PASS table UI matrix: {passed_contexts} rendered contexts, mock API only", flush=True)


if __name__ == "__main__":
    main()
