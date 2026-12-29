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
import math
import os
import re
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright
from admin_ui_browser import (BASE, check_focus_ring, contrast, contrast_ratio, css_channels,
                              require, require_contrast, require_icon_contrast)
from admin_ui_fixtures import (RICH_DEVICE_GROUPS, RICH_PEER_USERS, doctor_report_fixture,
                               metrics_fixture, mock_table_api, peer_fixture, rich_peer_fixture)
from admin_ui_server_visual import CATALOG, LOCALES, NARROW, VIEWPORTS


DEFAULT_TIMEOUT_MS = 15000
# Playwright expect() assertions default to 5000ms independently of
# context.set_default_timeout(), so align them with the context timeout.
expect.set_options(timeout=DEFAULT_TIMEOUT_MS)


def rounded_column_width(width: float) -> int:
    """Match Math.round for the nonnegative widths accepted by DataTable."""
    return math.floor(width + 0.5)


ALL_COLUMNS = (
    "id", "hostname", "alias", "owner_group", "username", "os",
    "last_online_time", "last_online_ip", "version", "cpu", "memory", "uuid",
    "created_at", "updated_at", "match_state", "hbbs_status", "last_hbbs_seen",
    "last_sysinfo_at", "guid", "note",
)
COLUMN_INDEX = {"status": 1, "actions": 2,
                **{name: 3 + index for index, name in enumerate(ALL_COLUMNS)}}
HEADER_LABELS = (
    ("literal", ""), ("key", "Status"), ("key", "Actions"), ("key", "Id"), ("key", "Hostname"),
    ("key", "Alias"), ("key", "OwnerGroup"), ("key", "Username"),
    ("key", "Os"), ("key", "LastOnlineTime"), ("key", "LastOnlineIp"), ("key", "Version"),
    ("key", "Cpu"), ("key", "Memory"), ("key", "Uuid"), ("key", "CreatedAt"),
    ("key", "UpdatedAt"), ("key", "DeviceRegistrationState"), ("key", "DeviceStatus"),
    ("key", "DeviceHbbsSeen"), ("key", "DeviceInventoryUpdated"), ("key", "DeviceGuid"),
    ("key", "Note"),
)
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
    # Keep the obsolete group_id preference to prove saved preferences are
    # sanitized by readColumnSettings and do not reintroduce a duplicate column.
    columns = json.dumps([{"name": name, "visible": True} for name in (*ALL_COLUMNS, "group_id")],
                         separators=(",", ":"))
    return f"localStorage.setItem('peer_visible_columns', {json.dumps(columns)});"


def new_context(browser, width, height, lang, theme, *, touch=False,
                override=None, fail=None, all_columns=True, handler=None,
                display_timezone="UTC", width_seed=None, storage_failure=None):
    locale = LOCALES[lang][0]
    context = browser.new_context(locale=locale, viewport={"width": width, "height": height},
                                  color_scheme=theme, has_touch=touch, timezone_id="UTC")
    context.set_default_timeout(DEFAULT_TIMEOUT_MS)
    route_handler = handler or (lambda route: mock_table_api(
        route, override=override, fail=fail))
    context.route("**/api/admin/**", route_handler)
    base_script = (
        "localStorage.setItem('access_token', 'sidebar-test-token');"
        f"localStorage.setItem('lang', {json.dumps(lang)});"
        f"localStorage.setItem('theme-mode', {json.dumps(theme)});"
        f"localStorage.setItem('display-timezone', {json.dumps(display_timezone)});"
    )
    script = base_script + (columns_init_script(lang, theme) if all_columns else "")
    if width_seed is not None:
        script += (
            "if (!sessionStorage.getItem('__widthPilotSeeded')) {"
            f"localStorage.setItem('deskforge_table_widths_v1', {json.dumps(json.dumps(width_seed))});"
            "sessionStorage.setItem('__widthPilotSeeded', '1');}"
        )
    if storage_failure == "write":
        script += (
            "const setItem = Storage.prototype.setItem;"
            "Storage.prototype.setItem = function(key, value) {"
            "if (key === 'deskforge_table_widths_v1') throw new DOMException('denied', 'SecurityError');"
            "return setItem.call(this, key, value);};"
        )
    elif storage_failure == "reset":
        script += (
            "const setItem = Storage.prototype.setItem;"
            "const removeItem = Storage.prototype.removeItem;"
            "Storage.prototype.setItem = function(key, value) {"
            "if (key === 'deskforge_table_widths_v1') throw new DOMException('denied', 'SecurityError');"
            "return setItem.call(this, key, value);};"
            "Storage.prototype.removeItem = function(key) {"
            "if (key === 'deskforge_table_widths_v1') throw new DOMException('denied', 'SecurityError');"
            "return removeItem.call(this, key);};"
        )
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


def wait_for_devices(page, translate, *, time_text=None):
    page.locator(".devices-page").wait_for()
    rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
    expect(rows).to_have_count(8)
    expect(page.locator(".devices-page .el-table")).to_have_attribute("aria-busy", "false")
    header_labels = [text.strip() for text in page.locator(
        ".devices-page .el-table__header-wrapper thead th .cell").all_inner_texts()]
    owner_group_label = translate("OwnerGroup")
    owner_index = next(
        (index for index, label in enumerate(header_labels) if label == owner_group_label), None)
    require(owner_index is not None,
            f"owner group header {owner_group_label!r} missing from {header_labels}")
    owner_group = rows.first.locator("td").nth(owner_index)
    expect(owner_group).to_contain_text("avery.long.operator.username.for.layout")
    expect(owner_group).to_contain_text("Field Engineering - EMEA Workstations and Test Laptops")
    snapshot = page.locator(".devices-page .peer-snapshot")
    if time_text is not None:
        expect(snapshot).to_contain_text(translate("DeviceSnapshotAt", time=time_text))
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
      ariaSort: th.getAttribute('aria-sort'),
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
        isActions: td.classList.contains('data-table__cell--actions'),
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
  const actionIndex = firstRow ? firstRow.cells.findIndex(cell => cell.isActions) : -1;
  const actionCell = actionIndex >= 0 ? firstRow.cells[actionIndex] : null;
  const previousCell = actionIndex > 0 ? firstRow.cells[actionIndex - 1] : null;
  const nextCell = actionIndex >= 0 && actionIndex < firstRow.cells.length - 1
    ? firstRow.cells[actionIndex + 1] : null;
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
    nextCellLeft: nextCell ? nextCell.rect.left : null,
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


def display_datetime(seconds, lang, with_zone=False):
    if seconds in (None, 0, "", 0.0):
        return "—"
    moment = datetime.datetime.fromtimestamp(seconds, tz=datetime.timezone.utc)
    if lang == "en":
        text = moment.strftime("%m/%d/%Y, %H:%M:%S")
    elif lang == "ru":
        text = moment.strftime("%d.%m.%Y, %H:%M:%S")
    else:
        text = moment.strftime("%Y/%m/%d %H:%M:%S")
    return text + (" (UTC)" if with_zone else "")


def fixture_instant(row, field):
    raw = row.get(field)
    if field in ("created_at", "updated_at") and isinstance(raw, str) and raw:
        text = raw.strip()
        try:
            if text.endswith("Z"):
                moment = datetime.datetime.fromisoformat(text[:-1] + "+00:00")
            else:
                moment = datetime.datetime.strptime(text, "%Y-%m-%d %H:%M:%S").replace(tzinfo=datetime.timezone.utc)
            return moment.timestamp()
        except ValueError:
            pass
    if isinstance(raw, str) and raw:
        text = raw.strip()
        try:
            if text.endswith("Z"):
                moment = datetime.datetime.fromisoformat(text[:-1] + "+00:00")
            else:
                moment = datetime.datetime.strptime(text, "%Y-%m-%d %H:%M:%S").replace(tzinfo=datetime.timezone.utc)
            return moment.timestamp()
        except ValueError:
            return None
    if isinstance(raw, (int, float)) and raw > 0:
        return raw
    unix_field = field + "_unix"
    fallback = row.get(unix_field)
    return fallback if isinstance(fallback, (int, float)) and fallback > 0 else None


def date_cell_value(row, field, lang):
    instant = fixture_instant(row, field)
    return "—" if instant is None else display_datetime(instant, lang)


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

    if lang == "en":
        online_presence = page.locator(".devices-page .peer-presence.is-online").first
        expect(online_presence).to_be_visible()
        require_contrast(contrast(online_presence), f"{label}: online presence contrast")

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
    require(geometry["actionPosition"] in ("static", "relative"),
            f"{label}: leading Actions cell is {geometry['actionPosition']!r}, expected static (R1) with no fixed overlay")
    require(geometry["actionRect"] is not None and geometry["previousCellRight"] is not None and
            geometry["nextCellLeft"] is not None and
            geometry["actionRect"]["left"] >= geometry["previousCellRight"] - 0.5 and
            geometry["actionRect"]["right"] <= geometry["nextCellLeft"] + 0.5,
            f"{label}: leading Actions cell overlaps adjacent data "
            f"({geometry['previousCellRight']} | {geometry['actionRect']} | {geometry['nextCellLeft']})")

    headers = geometry["headers"]
    expected_headers = [value if style == "literal" else translate(value)
                        for style, value in HEADER_LABELS]
    require([header["text"] for header in headers] == expected_headers,
            f"{label}: header labels changed: {[header['text'] for header in headers]} != {expected_headers}")
    require(headers[0]["align"] == "center" and headers[COLUMN_INDEX["actions"]]["align"] == "right" and
            headers[COLUMN_INDEX["memory"]]["align"] == "right" and
            headers[COLUMN_INDEX["hbbs_status"]]["align"] == "left",
            f"{label}: selection/actions/size/status header alignment changed")
    require(all(h["ariaSort"] in (None, "ascending", "descending") for h in headers),
            f"{label}: invalid aria-sort: {[(h['text'], h['ariaSort']) for h in headers if h['ariaSort'] not in (None, 'ascending', 'descending')]}")
    require(all(h["ariaSort"] is None for h in headers if not h["sortable"]),
            f"{label}: non-sortable header has aria-sort")
    require(all(h["ariaSort"] is None for h in headers),
            f"{label}: initial unsorted headers carry aria-sort")
    require(geometry["headerTitles"] == 0, f"{label}: native title attribute on table header")
    require(geometry["overflowTooltipCells"] == 0,
            f"{label}: table cells use native/overflow tooltip wrappers")
    require(32 <= geometry["headerHeight"] <= 51,
            f"{label}: header row height {geometry['headerHeight']} outside one/two-line bounds")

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
        else:
            require("—" in owner_cell["text"],
                    f"{label}: empty group is not an em dash row {row_index + 1}: {owner_cell['text']!r}")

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
        # Compact status tags may ellipsize longer localized labels; the cell
        # itself must never overflow and the disclosure trigger carries the full
        # accessible status name.
        require(hbbs_cell["cellScrollWidth"] <= hbbs_cell["cellClientWidth"] + 1,
                f"{label}: device status tag overflows cell row {row_index + 1}: "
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
            expected = date_cell_value(fixture, field, lang)
            require(cell["text"] == expected,
                    f"{label}: {field} row {row_index + 1}: {cell['text']!r} != {expected!r}")
            require("UTC" not in cell["text"],
                    f"{label}: short date claims UTC row {row_index + 1} {field}: {cell['text']!r}")
            if expected != "—":
                require(cell["triggerCount"] <= 1,
                        f"{label}: duplicate date disclosure row {row_index + 1} {field}")
                for text in cell["texts"]:
                    if text["scrollWidth"] > text["clientWidth"] + 1:
                        require(cell["triggerCount"] == 1,
                                f"{label}: truncated date has no disclosure row {row_index + 1} {field}")

        if fixture["id"] == "":
            require(row["cells"][COLUMN_INDEX["id"]]["text"] == "—",
                    f"{label}: empty ID is not an em dash row {row_index + 1}")
        if fixture["guid"] in (None, ""):
            require(row["cells"][COLUMN_INDEX["guid"]]["text"] == "—",
                    f"{label}: empty GUID is not an em dash row {row_index + 1}")

    long_cells = [
        (0, "hostname"), (0, "os"), (0, "username"), (0, "owner_group"),
        (4, "match_state"), (5, "hostname"), (5, "os"), (5, "match_state"),
        (6, "match_state"),
    ]
    for row_index, column in long_cells:
        cell = geometry["rows"][row_index]["cells"][COLUMN_INDEX[column]]
        require(cell["triggerCount"] > 0,
                f"{label}: long value has no disclosure trigger row {row_index + 1} {column}")

    expected_snapshot = translate("DeviceSnapshotAt", time=display_datetime(1000, lang))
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
            wait_for_devices(page, translate, time_text=display_datetime(1000, lang))
            check_head_devices(page, translate, lang, width, theme, output, report, label)
            table = page.locator(".devices-page .data-table").first
            hostname = table.locator(".el-table__header-wrapper th.is-sortable").filter(
                has_text=translate("Hostname")).first.locator(".data-table__resize")
            targets = check_header_target(page, hostname, translate, translate("Hostname"), label)
            report.append(dict(kind="resize-header-targets", label=label, **targets))
            illegal = [text for text in console_errors if "Illegal invocation" in text]
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not illegal, f"{label}: Illegal invocation console error: {illegal}")
        finally:
            page.close()


def check_header_target(page, trigger, translate, column_label, label, *, force_alignment=None,
                        scroll=True):
    expect(trigger).to_have_count(1)
    if force_alignment:
        trigger.evaluate("""(button, alignment) => {
          const header = button.closest('th')
          header.classList.remove('is-left', 'is-center', 'is-right')
          header.classList.add(`is-${alignment}`)
        }""", force_alignment)
    # Hit-testing needs the browser to bring narrow/off-screen table targets
    # into view through their normal scroll containers first.
    if scroll:
        trigger.scroll_into_view_if_needed()

    name = translate("ResizeTableColumn", column=column_label)
    description = translate("ResizeTableColumnHelp")
    expect(trigger).to_have_accessible_name(name)
    expect(trigger).to_have_attribute("aria-description", description)
    geometry = trigger.evaluate("""button => {
      const header = button.closest('th')
      const sort = header?.querySelector('.caret-wrapper')
      const bounds = element => {
        const rect = element?.getBoundingClientRect()
        return rect ? {left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom,
                       width: rect.width, height: rect.height} : null
      }
      const resizeRect = button.getBoundingClientRect()
      const sortRect = sort?.getBoundingClientRect()
      const centerHit = element => {
        if (!element) return false
        const rect = element.getBoundingClientRect()
        const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2)
        return hit === element || element.contains(hit)
      }
      const marker = button.querySelector('span')
      return {
        resize: bounds(button), sort: bounds(sort),
        resizeCenterHit: centerHit(button),
        sortCenterHit: centerHit(sort),
        overlap: Boolean(sortRect &&
          Math.min(resizeRect.right, sortRect.right) > Math.max(resizeRect.left, sortRect.left) &&
          Math.min(resizeRect.bottom, sortRect.bottom) > Math.max(resizeRect.top, sortRect.top)),
        resizeFocusable: button.tabIndex >= 0,
        sortFocusable: Boolean(sort && sort.tabIndex >= 0),
        alignment: ['is-left', 'is-center', 'is-right']
          .find(value => header?.classList.contains(value))?.slice(3) ?? null,
        markerColor: marker ? getComputedStyle(marker).backgroundColor : null,
        headerColor: header ? getComputedStyle(header).backgroundColor : null,
      }
    }""")
    require(geometry["resize"] is not None and geometry["sort"] is not None and
            geometry["resize"]["width"] >= 24 and geometry["resize"]["height"] >= 24 and
            geometry["sort"]["width"] >= 24 and geometry["sort"]["height"] >= 24 and
            not geometry["overlap"] and geometry["resizeCenterHit"] and geometry["sortCenterHit"] and
            geometry["resizeFocusable"] and geometry["sortFocusable"],
            f"{label}: sortable/resizer targets overlap or miss the center hit: {geometry}")
    expected_alignment = force_alignment or "left"
    require(geometry["alignment"] == expected_alignment,
            f"{label}: unexpected header alignment {geometry['alignment']!r}: {geometry}")

    ratio = contrast_ratio(css_channels(geometry["markerColor"]), css_channels(geometry["headerColor"]))
    require_icon_contrast({"ratio": ratio, "fg": geometry["markerColor"], "bg": geometry["headerColor"]},
                          f"{label}: resting resize marker")
    trigger.focus()
    expect(trigger).to_be_focused()
    focus = trigger.evaluate("""button => {
      const style = getComputedStyle(button)
      return {visible: button.matches(':focus-visible'), outlineStyle: style.outlineStyle,
              outlineWidth: parseFloat(style.outlineWidth), outlineOffset: parseFloat(style.outlineOffset),
              outlineColor: style.outlineColor}
    }""")
    focus_ratio = contrast_ratio(css_channels(focus["outlineColor"]), css_channels(geometry["headerColor"]))
    require(focus["visible"] and focus["outlineStyle"] == "solid" and focus["outlineWidth"] >= 2 and
            focus["outlineOffset"] <= 0 and focus_ratio >= 3,
            f"{label}: resize focus state is not visibly contrasting: {focus}, {focus_ratio:.2f}:1")

    cdp = page.context.new_cdp_session(page)
    try:
        root_id = cdp.send("DOM.getDocument")["root"]["nodeId"]
        table_id = trigger.get_attribute("data-resize-table")
        column_id = trigger.get_attribute("data-column-resize")
        node_id = cdp.send("DOM.querySelector", {
            "nodeId": root_id,
            "selector": f'.data-table__resize[data-resize-table="{table_id}"]'
                        f'[data-column-resize="{column_id}"]',
        })["nodeId"]
        require(node_id, f"{label}: resize trigger missing from the DOM accessibility query")
        nodes = cdp.send("Accessibility.getPartialAXTree", {
            "nodeId": node_id, "fetchRelatives": False,
        })["nodes"]
        accessible = nodes[0]
        ax_name = accessible.get("name", {}).get("value")
        ax_description = accessible.get("description", {}).get("value")
        ax_role = accessible.get("role", {}).get("value")
        require(ax_role == "button" and ax_name == name and ax_description == description,
                f"{label}: rendered accessibility node lost resize name/description: "
                f"role={ax_role!r}, name={ax_name!r}, description={ax_description!r}")
    finally:
        cdp.detach()

    return dict(alignment=geometry["alignment"], markerContrast=round(ratio, 2),
                focusContrast=round(focus_ratio, 2),
                targetOverlap=geometry["overlap"], accessibleName=ax_name,
                accessibleDescription=ax_description)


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
        (0, "last_online_time"), (1, "last_online_time"), (0, "last_hbbs_seen"),
        (0, "last_sysinfo_at"), (0, "created_at"), (0, "updated_at"),
    ]
    checked = []
    for row_index, column in cases:
        expected = date_cell_value(rows_fixture[row_index], column, lang)
        cell = cells.nth(row_index).locator("td").nth(COLUMN_INDEX[column])
        expect(cell).to_have_text(expected)
        trigger = cell.locator(".cell-text__trigger")
        clipped = cell.locator(".cell-text").first.evaluate(
            "el => el.scrollWidth > el.clientWidth + 1")
        if clipped:
            expect(trigger).to_have_count(1)
            trigger.focus()
            assert_popper(page, trigger, translate, expected, f"{label} {column}")
            close_poppers(page)
        else:
            expect(trigger).to_have_count(0)
        checked.append(f"{row_index + 1}:{column}:{expected}")

    snapshot_trigger = page.locator(".devices-page .peer-snapshot__time .cell-text__trigger")
    expect(snapshot_trigger).to_have_count(1)
    snapshot_trigger.focus()
    snapshot_full = translate("DeviceSnapshotAt", time=display_datetime(1000, lang, True))
    assert_popper(page, snapshot_trigger, translate, snapshot_full, f"{label} snapshot")
    if output:
        page.screenshot(path=str(output / f"head-{label}-snapshot-tooltip.png"),
                        full_page=True, animations="disabled")
    close_poppers(page)
    report.append(dict(kind="date-disclosures", label=label, lang=lang,
                       checked=checked + [f"snapshot:{snapshot_full}"]))


def exercise_device_status_tooltips(page, translate, output, report, label):
    rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
    known = rows.nth(0).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
    expect(known).to_have_accessible_name(translate("PeerStatusEnabled"))
    expect(known).to_have_attribute("aria-label", translate("PeerStatusEnabled"))

    known.hover()
    expected_known = translate("PeerStatusConfirmedAt", time=display_datetime(1768035600, "en", True))
    popper = assert_popper(page, known, translate, expected_known, f"{label} hover status")
    require("(UTC)" in popper.inner_text(),
            f"{label}: status tooltip lacks the display time zone suffix")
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
                  translate("PeerStatusConfirmedAt", time=display_datetime(1768035600, "en", True)),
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
            wait_for_devices(page, translate, time_text=display_datetime(1000, "en"))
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
            wait_for_devices(page, translate, time_text=display_datetime(1000, lang))
            rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
            known = rows.nth(0).locator("td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
            known.hover()
            assert_popper(page, known, translate,
                          translate("PeerStatusConfirmedAt", time=display_datetime(1768035600, lang, True)),
                          f"{label} status")
            close_poppers(page)

            snapshot = page.locator(".devices-page .peer-snapshot__time .cell-text__trigger")
            snapshot.focus()
            assert_popper(page, snapshot, translate,
                          translate("DeviceSnapshotAt", time=display_datetime(1000, lang, True)),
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
            wait_for_devices(page, translate, time_text=display_datetime(1000, lang))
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
            wait_for_devices(page, translate, time_text=display_datetime(1000, "en"))
            trigger = page.locator(".devices-page .el-table__body-wrapper tbody tr").first.locator(
                "td").nth(COLUMN_INDEX["hbbs_status"]).locator(".disclosure-tooltip__trigger")
            trigger.tap()
            expected = translate("PeerStatusConfirmedAt", time=display_datetime(1768035600, "en", True))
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
            wait_for_devices(page, translate, time_text=display_datetime(1000, lang))
            expected_headers = ["", translate("Status"), translate("Actions"), translate("Id"), translate("Hostname"),
                                translate("OwnerGroup"), translate("Username"), translate("Os"),
                                translate("LastOnlineTime")]
            headers = [text.strip() for text in page.locator(".devices-page .el-table__header-wrapper thead th .cell").all_inner_texts()]
            require(headers == expected_headers, f"{label}: default columns changed: {headers} != {expected_headers}")
            geometry = page.evaluate(GEOMETRY_JS)
            require(geometry["pageOverflow"] <= 1 and geometry["mainOverflow"] <= 1,
                    f"{label}: page/main overflow {geometry['pageOverflow']}/{geometry['mainOverflow']}")
            require(not geometry["scrollableX"],
                    f"{label}: default columns unexpectedly overflow horizontally")
            require(geometry["scrollContainerScrollWidth"] <= geometry["scrollContainerClientWidth"] + 1,
                    f"{label}: default columns have internal horizontal overflow")
            require(geometry["actionPosition"] in ("static", "relative"),
                    f"{label}: leading Actions cell is {geometry['actionPosition']!r}, expected static without fixed overlay")
            require(geometry["headers"][COLUMN_INDEX["actions"]]["align"] == "right",
                    f"{label}: Actions header alignment changed")
            require(geometry["actionRect"] is not None and geometry["previousCellRight"] is not None and
                    geometry["nextCellLeft"] is not None and
                    geometry["actionRect"]["left"] >= geometry["previousCellRight"] - 0.5 and
                    geometry["actionRect"]["right"] <= geometry["nextCellLeft"] + 0.5 and
                    geometry["actionRect"]["right"] <= geometry["scrollerRight"] + 1 and
                    geometry["actionRect"]["left"] >= geometry["scrollerLeft"] - 1,
                    f"{label}: leading Actions cell overlaps or escapes the table")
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


def check_metrics(browser, output, report):
    translate = translator("en")
    with new_context(browser, 1280, 800, "en", "light") as context:
        page, pageerrors, console_errors = open_page(context, "/admin/server/metrics", ".metrics-page")
        try:
            table = page.locator(".metrics-page .data-table")
            expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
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
            expect(updated).to_be_visible()
            expect(updated).to_contain_text(re.compile(r"\d{2}:\d{2}:\d{2}"))
            require("UTC" not in updated.inner_text(),
                    f"metrics: updated label claims UTC: {updated.inner_text()!r}")
            require(not pageerrors, f"metrics: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    "metrics: Illegal invocation")
            if output:
                page.screenshot(path=str(output / "head-1280x800-en-light-metrics.png"),
                                full_page=True, animations="disabled")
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
                               rows=2, empty=True, checked=["rows", "empty", "updated-time"]))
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
            expect(presence).to_contain_text(display_datetime(1000, "en"))
            for index in range(3):
                text = times.nth(index).inner_text()
                require("UTC" not in text, f"dashboard: snapshot short label claims UTC: {text!r}")
                require(re.search(r"\d{2}/\d{2}/\d{4}, \d{2}:\d{2}:\d{2}", text) is not None,
                        f"dashboard: snapshot short label lacks localized date/time: {text!r}")
            presence_trigger = presence.locator(".cell-text__trigger")
            expect(presence_trigger).to_have_count(1)
            presence_trigger.focus()
            presence_full = translate("DashboardPresenceSnapshotAt", time=display_datetime(1000, "en", True))
            assert_popper(page, presence_trigger, translate, presence_full, "dashboard presence")
            close_poppers(page)

            received_trigger = times.nth(0).locator(".cell-text__trigger")
            expect(received_trigger).to_have_count(1)
            received_trigger.focus()
            expect(visible_poppers(page)).to_have_count(1)
            received_text = visible_poppers(page).first.inner_text()
            require(re.search(r"\d{2}/\d{2}/\d{4}, \d{2}:\d{2}:\d{2} \(UTC\)", received_text) is not None,
                    f"dashboard: received disclosure malformed: {received_text!r}")
            require(translate("DashboardReceivedAt", time="").split("{")[0] in received_text,
                    f"dashboard: received disclosure lost label: {received_text!r}")
            close_poppers(page)

            activity = page.locator(".dashboard .activity-item")
            expect(activity).to_have_count(2)
            expect(activity.nth(0).locator(".activity-time")).to_contain_text("01/10/2026, 09:00:00")
            expect(activity.nth(1).locator(".activity-time")).to_contain_text("01/09/2026, 08:30:00")
            require("(UTC)" not in activity.nth(1).inner_text(),
                    "dashboard: legacy activity short label claims a zone")
            if output:
                page.screenshot(path=str(output / "head-1280x800-en-light-dashboard.png"),
                                full_page=True, animations="disabled")
            require(not pageerrors, f"dashboard: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    "dashboard: Illegal invocation")
            report.append(dict(kind="dashboard", label="1280x800-en-light",
                               checked=["received", "presence", "activity", "display-zone"]))
        finally:
            page.close()


def check_display_timezone(browser, output, report):
    label = "display-timezone-en-light"
    translate = translator("en")
    with new_context(browser, 1280, 800, "en", "light",
                     display_timezone="Europe/Berlin") as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text="01/01/1970, 01:16:40")
            rows = page.locator(".devices-page .el-table__body-wrapper tbody tr")
            expect(rows.nth(0).locator("td").nth(COLUMN_INDEX["last_hbbs_seen"])).to_have_text(
                "01/10/2026, 10:00:00")
            expect(page.locator(".timezone-trigger")).to_be_visible()
            snapshot_trigger = page.locator(".devices-page .peer-snapshot__time .cell-text__trigger")
            snapshot_trigger.focus()
            expected_full = translate("DeviceSnapshotAt", time="01/01/1970, 01:16:40 (GMT+1)")
            assert_popper(page, snapshot_trigger, translate, expected_full, label)
            close_poppers(page)
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="display-timezone", label=label,
                               checked=["header-control", "table-dates", "snapshot-disclosure"]))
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


def check_table_accessibility(browser, output, report):
    width, height, lang, theme = 1280, 800, "en", "light"
    label = f"{width}x{height}-{lang}-{theme}-table-a11y"
    translate = translator(lang)
    pending, hold = [], [False]

    def handler(route):
        path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
        if path == "peer/list" and hold[0]:
            pending.append(route)
            return
        mock_table_api(route)

    with new_context(browser, width, height, lang, theme, handler=handler) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/devices", ".devices-page")
        try:
            wait_for_devices(page, translate, time_text=display_datetime(1000, lang))
            sync = page.evaluate("""() => {
                const root = document.querySelector('.devices-page')
                const wrap = root?.querySelector('.el-table__body-wrapper .el-scrollbar__wrap')
                const header = root?.querySelector('.el-table__header-wrapper')
                if (!wrap || !header) return null
                wrap.scrollLeft = 180
                wrap.dispatchEvent(new Event('scroll'))
                const result = { wrap: wrap.scrollLeft, header: header.scrollLeft, windowX: window.scrollX }
                wrap.scrollLeft = 0
                wrap.dispatchEvent(new Event('scroll'))
                return result
            }""")
            require(sync is not None and sync["wrap"] > 0 and
                    abs(sync["wrap"] - sync["header"]) <= 1 and sync["windowX"] == 0,
                    f"{label}: header did not mirror body scrollLeft in the scroll event: {sync}")
            sorts = page.evaluate("""() => [...document.querySelectorAll(
                '.devices-page .el-table__header-wrapper th.is-sortable')].map(th => th.getAttribute('aria-sort'))""")
            require(sorts and all(value is None for value in sorts),
                    f"{label}: unsorted headers carry aria-sort: {sorts}")
            trigger = page.locator(".devices-page .el-table__header-wrapper th.is-sortable").filter(
                has_text=translate("Hostname")).first.locator(".caret-wrapper")
            expect(trigger).to_have_count(1)
            hold[0] = True
            trigger.focus()
            page.keyboard.press("Enter")
            for _ in range(200):
                if pending:
                    break
                page.wait_for_timeout(10)
            require(len(pending) == 1, f"{label}: sort request was not held")
            expect(page.locator(".devices-page .el-table")).to_have_attribute("aria-busy", "true")
            require(page.locator(".devices-page .data-table__scroller").evaluate("el => el.hasAttribute('inert')"),
                    f"{label}: loading table was not inert")
            page.evaluate("document.activeElement?.blur()")
            require(page.evaluate("document.activeElement === document.body"),
                    f"{label}: focus did not move to body while loading")
            pending.pop().fulfill(json={"code": 0, "data": rich_peer_fixture()})
            hold[0] = False
            expect(page.locator(".devices-page .el-table")).to_have_attribute("aria-busy", "false")
            expect(page.locator(".devices-page .el-table__body-wrapper tbody tr")).to_have_count(8)
            focus = page.evaluate("""() => {
                const active = document.activeElement, header = active?.closest('th.is-sortable')
                return { caret: active?.classList.contains('caret-wrapper') === true,
                         header: header?.querySelector('.cell')?.innerText.trim() || null,
                         ariaSort: header?.getAttribute('aria-sort') || null,
                         sorts: [...document.querySelectorAll('.devices-page .el-table__header-wrapper th.is-sortable')].map(th => th.getAttribute('aria-sort')) }
            }""")
            require(focus["caret"] and translate("Hostname") in (focus["header"] or "") and focus["ariaSort"] == "ascending",
                    f"{label}: focus was not restored to the sorted header caret: {focus}")
            require(focus["sorts"].count("ascending") == 1 and all(value in (None, "ascending") for value in focus["sorts"]),
                    f"{label}: sorted header aria-sort changed: {focus['sorts']}")
            if output:
                page.screenshot(path=str(output / f"head-{label}.png"), full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="table-accessibility", label=label,
                               checked=["scroll-sync", "aria-sort", "loading-focus-restore"]))
        finally:
            hold[0] = False
            pending.clear()
            page.close()


def check_relay_activity_narrow(browser, output, report):
    width, height, lang, theme = 390, 844, "en", "light"
    label = f"{width}x{height}-{lang}-{theme}-relay"
    translate = translator(lang)
    health = {"active_connections": 3, "total_bandwidth": 100, "single_bandwidth": 100,
              "limit_speed": 100, "current_total_kbps": 10, "current_peak_kbps": 10,
              "id_server": {"online": True, "port": 21116}, "relay_server": {"online": True, "port": 21117},
              "database": {"online": True},
              "usage": [{"ip": "2001:0db8:85a3:0000:0000:8a2e:0370:7334", "time": 30, "total": 12, "speed": 100},
                        {"ip": "192.0.2.10", "time": 60, "total": 24, "speed": 50}]}
    with new_context(browser, width, height, lang, theme,
                     override={"dashboard/health": health}) as context:
        page, pageerrors, console_errors = open_page(context, "/dashboard", ".dashboard")
        try:
            expect(page.locator(".health-card .top-table")).to_be_visible()
            scroller = page.locator(".health-card .top-table-scroll")
            expect(scroller).to_have_count(1)
            expect(scroller.locator("table.top-table")).to_have_count(1)
            for name, value in (("role", "region"), ("aria-label", translate("DashboardTopConnections")), ("tabindex", "0")):
                expect(scroller).to_have_attribute(name, value)
            expect(page.locator(".health-card .top-connections-header .top-table-scroll")).to_have_count(0)
            expect(page.locator(".health-card .top-table-scroll .top-more")).to_have_count(0)
            expect(page.locator(".health-card .top-connections > .top-more")).to_have_count(1)
            geometry = page.evaluate("""() => {
                const root = document.documentElement, main = document.querySelector('.app-main')
                const card = document.querySelector('.health-card'), body = card?.querySelector('.el-card__body')
                const scroller = card?.querySelector('.top-table-scroll')
                if (!main || !card || !body || !scroller) return null
                return { pageOverflow: root.scrollWidth - root.clientWidth, mainOverflow: main.scrollWidth - main.clientWidth,
                         cardOverflow: card.scrollWidth - card.clientWidth, bodyOverflow: body.scrollWidth - body.clientWidth,
                         scrollerOverflow: scroller.scrollWidth - scroller.clientWidth }
            }""")
            require(geometry is not None and geometry["pageOverflow"] <= 1 and geometry["mainOverflow"] <= 1 and
                    geometry["cardOverflow"] <= 1 and geometry["bodyOverflow"] <= 1 and geometry["scrollerOverflow"] > 1,
                    f"{label}: long IPv6 did not stay in a local scroller without page/card/body overflow: {geometry}")
            scroller.focus()
            expect(scroller).to_be_focused()
            check_focus_ring(scroller, f"{label}: local scroller focus", {})
            page.keyboard.press("ArrowRight")
            scrolled = page.wait_for_function(
                "() => document.querySelector('.health-card .top-table-scroll').scrollLeft > 0").json_value()
            require(scrolled, f"{label}: focused region did not scroll with keyboard")
            if output:
                page.screenshot(path=str(output / f"head-{label}.png"), full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="relay-activity-scroll", label=label,
                               checked=["region-name", "focus", "keyboard-scroll", "no-page-overflow"]))
        finally:
            page.close()


def check_upgrade_environment(browser, output, report):
    width, height, lang, theme = 1280, 800, "en", "light"
    label = f"{width}x{height}-{lang}-{theme}-upgrade"
    translate = translator(lang)
    with new_context(browser, width, height, lang, theme) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/server/upgrade", ".upgrade-page")
        try:
            table = page.locator(".upgrade-page .data-table")
            expect(table).to_be_visible()
            rendered_table = table.locator(".el-table")
            expect(rendered_table).to_have_class(re.compile(r"\bel-table--border\b"))
            expect(rendered_table).to_have_class(re.compile(r"\bdata-table__table--compact\b"))
            expect(rendered_table.locator(".el-table__header-wrapper th .cell")).to_have_text([
                translate("UpgradeEnvironmentName"), translate("UpgradeEnvironmentPurpose"),
                translate("UpgradeEnvironmentState")])
            rows = rendered_table.locator(".el-table__body-wrapper tbody tr")
            expect(rows).to_have_count(2)
            expect(rows.nth(0)).to_contain_text("SECRET_ENCRYPTION_KEY")
            expect(rows.nth(0)).to_contain_text("Encrypts stored credentials at rest")
            expect(rows.nth(0).locator(".el-tag")).to_have_text(translate("UpgradeEnvironmentSet"))
            expect(rows.nth(1)).to_contain_text("STUN")
            expect(rows.nth(1).locator(".el-tag")).to_have_text(translate("UpgradeEnvironmentNotSet"))
            geometry = page.evaluate("""() => {
                const root = document.documentElement, main = document.querySelector('.app-main')
                const table = document.querySelector('.upgrade-page .data-table')
                if (!main || !table) return null
                return { pageOverflow: root.scrollWidth - root.clientWidth, mainOverflow: main.scrollWidth - main.clientWidth,
                         headerWidths: [...table.querySelectorAll('.el-table__header-wrapper th .cell')].map(el => el.getBoundingClientRect().width) }
            }""")
            require(geometry is not None and geometry["pageOverflow"] <= 1 and geometry["mainOverflow"] <= 1 and
                    len(geometry["headerWidths"]) == 3 and 100 <= geometry["headerWidths"][2] <= 140,
                    f"{label}: upgrade environment table geometry changed: {geometry}")
            if output:
                page.screenshot(path=str(output / f"head-{label}.png"), full_page=True, animations="disabled")
            require(not pageerrors, f"{label}: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label}: Illegal invocation")
            report.append(dict(kind="upgrade-environment", label=label, checked=["columns", "rows", "state-tags", "widths"]))
        finally:
            page.close()

    empty_report = doctor_report_fixture()
    empty_report["environment"] = []
    with new_context(browser, width, height, lang, theme,
                     override={"config/doctor": empty_report}) as context:
        page, pageerrors, console_errors = open_page(context, "/admin/server/upgrade", ".upgrade-page")
        try:
            empty = page.locator(".upgrade-page .data-table__empty")
            expect(empty).to_be_visible()
            expect(empty).to_contain_text(translate("UpgradeEnvironmentEmpty"))
            expect(page.locator(".upgrade-page .el-table__body-wrapper tbody tr")).to_have_count(0)
            require(not pageerrors, f"{label} empty: pageerror: {pageerrors}")
            require(not [text for text in console_errors if "Illegal invocation" in text],
                    f"{label} empty: Illegal invocation")
            report.append(dict(kind="upgrade-environment-empty", label=label, checked=["empty-title"]))
        finally:
            page.close()


def wait_for_hostname_header_settled(page):
    table = page.locator(".devices-page .data-table .el-table").first
    expect(table).to_have_attribute("aria-busy", "false")
    expect(table.locator(".el-loading-mask")).to_have_count(0)
    page.wait_for_function("""() => {
      const button = document.querySelector(
        '.devices-page .data-table__resize[data-resize-table="devices.all"]' +
        '[data-column-resize="prop:hostname"]')
      const area = button?.closest('.el-table__header-wrapper')
      return area && ![...document.getAnimations()].some(animation => {
        const target = animation.effect?.target
        return animation.playState === 'running' && target instanceof Element && area.contains(target)
      })
    }""")
    page.evaluate("new Promise(resolve => requestAnimationFrame(() => "
                  "requestAnimationFrame(resolve)))")


def activate_resize_with_diagnostics(page, trigger, controls, target_geometry, expected, label,
                                     requests, timeout_ms=DEFAULT_TIMEOUT_MS):
    page.evaluate("""() => {
      const describe = element => {
        if (!(element instanceof Element)) return null
        const resize = element.closest('.data-table__resize')
        return {tag:element.tagName.toLowerCase(), classes:element.className || null,
          resize:resize ? [resize.dataset.resizeTable, resize.dataset.columnResize] : null}
      }
      const capture = {events: [], describe, listener:null}
      capture.listener = event => capture.events.push({
        type:event.type, point:{x:event.clientX, y:event.clientY},
        target:describe(event.target),
        hit:describe(document.elementFromPoint(event.clientX, event.clientY)),
      })
      document.addEventListener('pointerdown', capture.listener, true)
      document.addEventListener('click', capture.listener, true)
      window.__widthPilotResizeCapture = capture
    }""")

    def finish_capture():
        return page.evaluate("""() => {
          const capture = window.__widthPilotResizeCapture
          if (!capture) return []
          document.removeEventListener('pointerdown', capture.listener, true)
          document.removeEventListener('click', capture.listener, true)
          delete window.__widthPilotResizeCapture
          return capture.events
        }""")

    point = target_geometry["center"]
    page.mouse.click(point["x"], point["y"])
    try:
        expect(controls).to_be_visible(timeout=timeout_ms)
    except (AssertionError, PlaywrightTimeoutError) as error:
        after_click = trigger.evaluate("""button => {
          const header = button.closest('th'), rect = button.getBoundingClientRect()
          const page = button.closest('.devices-page')
          const table = button.closest('.data-table')?.querySelector('.el-table')
          return {
            alignment:['is-left', 'is-center', 'is-right']
              .find(value => header?.classList.contains(value))?.slice(3) ?? null,
            rect:{left:rect.left, top:rect.top, width:rect.width, height:rect.height},
            ariaSort:header?.getAttribute('aria-sort') ?? null,
            tableBusy:table?.getAttribute('aria-busy') ?? null,
            loading:[...(page?.querySelectorAll('.el-loading-mask') ?? [])].some(mask =>
              getComputedStyle(mask).display !== 'none' && getComputedStyle(mask).visibility === 'visible'),
            popoverVisible:[...document.querySelectorAll('.data-table__resize-popover')].some(popover =>
              getComputedStyle(popover).display !== 'none' && getComputedStyle(popover).visibility === 'visible'),
          }
        }""")
        pointer_events = finish_capture()
        click_event = next((event for event in pointer_events if event["type"] == "click"), None)
        actual_target = click_event["target"] if click_event else None
        actual_hit = click_event["hit"] if click_event else None
        expected_id = [expected["table"], expected["column"]]
        if click_event is None:
            classification = "no-click"
        elif actual_target and actual_target.get("resize") == expected_id and \
                actual_hit and actual_hit.get("resize") == expected_id:
            classification = "own-click-not-open"
        else:
            classification = "wrong-target"
        raise AssertionError(
            f"{label}: {classification}; expected={expected}; actualTarget={actual_target}; "
            f"actualHit={actual_hit}; pointerEvents={pointer_events}; "
            f"preClick={target_geometry}; afterClick={after_click}; requests={requests}; "
            f"visibilityFailure={type(error).__name__}"
        ) from None
    pointer_events = finish_capture()
    click_event = next((event for event in pointer_events if event["type"] == "click"), None)
    expected_id = [expected["table"], expected["column"]]
    require(click_event is not None and click_event["target"] is not None and
            click_event["target"].get("resize") == expected_id and click_event["hit"] is not None and
            click_event["hit"].get("resize") == expected_id,
            f"{label}: exact-center click missed expected target {expected}; "
            f"actualClick={click_event}; pointerEvents={pointer_events}")
    return pointer_events


def check_column_width_pilot(browser, output=None):
    contact_rows = [{
        "row_id": 1, "id": "123456780", "user_id": 1, "collection_id": 0,
        "username": "operator", "hostname": "host-1", "alias": "Workstation One",
        "platform": "Linux", "tags": [],
    }]

    def api(route):
        path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
        if path in ("address_book/list", "my/address_book/list"):
            route.fulfill(json={"code": 0, "data": {"list": contact_rows, "total": len(contact_rows)}})
        elif path in ("address_book_collection/list", "my/address_book_collection/list"):
            route.fulfill(json={"code": 0, "data": {"list": [
                {"id": 1, "user_id": 1, "name": "Team", "created_at": 1000},
            ], "total": 1}})
        elif path in ("peer/simpleData", "my/peer/simpleData"):
            route.fulfill(json={"code": 0, "data": peer_fixture()})
        elif path in ("tag/list", "my/tag/list"):
            route.fulfill(json={"code": 0, "data": {"list": [], "total": 0}})
        elif path == "peer/import":
            route.fulfill(json={"code": 0, "data": [
                {"index": 0, "id": "123456789", "result": "not_found", "reason": "registration_missing"},
            ]})
        else:
            mock_table_api(route)

    def opened(route, table_id, *, touch=False, width_seed=None, storage_failure=None,
               viewport=(1280, 800)):
        context = new_context(
            browser, 390 if touch else viewport[0], 844 if touch else viewport[1], "en", "light",
            touch=touch, handler=api, width_seed=width_seed,
            storage_failure=storage_failure,
        )
        page, _, _ = open_page(context, route, ".data-table")
        table = page.locator(".data-table").first
        expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
        expect(table.locator(".el-loading-mask")).to_have_count(0)
        trigger = page.locator(
            f'.data-table__resize[data-resize-table="{table_id}"][data-column-resize="prop:alias"]'
        )
        expect(trigger).to_have_count(1)
        calls = []
        page.on("request", lambda request: calls.append(
            request.url
        ) if "/api/admin/" in request.url else None)
        return context, page, table, trigger, calls

    def column_width(table):
        column = table.locator(".el-table__header-wrapper th").filter(has_text=translator("en")("Alias"))
        expect(column).to_have_count(1)
        return column

    def wait_for_column_width(page, column, expected, label):
        immediate = column.evaluate("el => el.getBoundingClientRect().width")
        resize = column.locator(".data-table__resize").first
        table_id = resize.get_attribute("data-resize-table")
        column_id = resize.get_attribute("data-column-resize")
        require(table_id is not None and column_id is not None,
                f"{label}: column width target lost its table or column identity")
        selector = (
            f".data-table__resize[data-resize-table={json.dumps(table_id)}]"
            f"[data-column-resize={json.dumps(column_id)}]"
        )
        try:
            page.wait_for_function("""({selector, expected}) => {
              const trigger = document.querySelector(selector)
              const width = trigger?.closest('th')?.getBoundingClientRect().width
              return Number.isFinite(width) && Math.abs(width - expected) <= 1.5
            }""", arg={"selector": selector, "expected": expected})
        except PlaywrightTimeoutError as error:
            settled = column.evaluate("el => el.getBoundingClientRect().width")
            raise AssertionError(
                f"{label}: rendered width did not settle to {expected} "
                f"(immediate={immediate}, last={settled})"
            ) from error
        settled = column.evaluate("el => el.getBoundingClientRect().width")
        return immediate, settled

    def expect_width_not_saved(page):
        status = page.locator(".data-table__resize-status")
        expect(status).to_be_visible()
        expect(status).to_have_text(translator("en")("TableColumnWidthNotSaved"))
        expect(status).to_have_attribute("role", "status")
        expect(status).to_have_attribute("aria-live", "polite")

    def check_target(target, label, *, scroll=True):
        if scroll:
            target.scroll_into_view_if_needed()
        geometry = target.evaluate("""button => {
          const r = button.getBoundingClientRect(), style = getComputedStyle(button)
          let hits = 0
          for (let y = 0; y < 5; y++) for (let x = 0; x < 5; x++) {
            const hit = document.elementFromPoint(r.left + r.width * (x + .5) / 5,
              r.top + r.height * (y + .5) / 5)
            if (hit === button || button.contains(hit)) hits++
          }
          return {width:r.width, height:r.height, hits,
            center:{x:r.left + r.width / 2, y:r.top + r.height / 2},
            inViewport:r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight,
            display:style.display, visibility:style.visibility}
        }""")
        require(geometry["width"] >= 24 and geometry["height"] >= 24 and geometry["hits"] == 25 and
                geometry["display"] != "none" and geometry["visibility"] == "visible" and
                (scroll or geometry["inViewport"]),
                f"{label}: resize target lacks an un-clipped 24px independent hit area: {geometry}")
        return geometry

    pilots = (
        ("/admin/address-book/books", "contacts.admin"),
        ("/my/address-books", "contacts.personal"),
        ("/admin/devices", "devices.all"),
    )
    for route, table_id in pilots:
        seed = ({"contacts.admin": {"prop:id": 188}, "unrelated.table": {"prop:alias": 333}}
                if table_id == "contacts.admin" else {})
        context, page, table, trigger, calls = opened(
            route, table_id, width_seed=seed)
        try:
            check_target(trigger, table_id)
            if table_id == "contacts.admin":
                saved_id = page.locator(
                    '.data-table__resize[data-resize-table="contacts.admin"][data-column-resize="prop:id"]'
                )
                expect(saved_id).to_have_count(1)
                saved_header = saved_id.locator("xpath=ancestor::th[1]")
                saved_width_immediate, saved_width = wait_for_column_width(
                    page, saved_header, 188, f"{table_id}: saved ID width")
                require(abs(saved_width - 188) <= 1.5,
                        f"{table_id}: saved-width representative did not load at 188px "
                        f"(immediate={saved_width_immediate}, settled={saved_width})")
                check_target(saved_id, f"{table_id} saved ID")
                saved_targets = check_header_target(
                    page, saved_id, translator("en"), "ID", f"{table_id} saved ID")
                require(saved_targets["alignment"] == "left",
                        f"{table_id}: saved sortable ID alignment changed: {saved_targets}")
            if table_id.startswith("contacts."):
                expect(table.locator(".el-table__header-wrapper th").filter(
                    has_text=translator("en")("Actions"))).to_have_count(0)
                cell = table.locator(".el-table__body-wrapper tbody tr").first.locator(
                    "td").filter(has=page.locator(".data-table__cell-inline")).first
                expect(cell.locator("button.row-actions__icon-action")).to_have_count(1)
                menu_trigger = cell.locator("button.row-actions__trigger")
                menu_trigger.click()
                expect(page.locator(".row-actions-menu:visible")).to_contain_text("Edit")
                menu_trigger.click()
                expect(page.locator(".row-actions-menu:visible")).to_have_count(0)
            col = column_width(table)
            start, sort = col.evaluate("el => el.getBoundingClientRect().width"), col.get_attribute("aria-sort")
            prefs = page.evaluate("localStorage.getItem('peer_visible_columns')")
            calls.clear()
            trigger.click()
            controls = page.locator(".data-table__resize-popover:visible")
            expect(controls).to_be_visible()
            if output:
                page.screenshot(path=str(output / f"head-1280x800-en-light-{table_id}-width-controls.png"),
                                full_page=True, animations="disabled")
            if table_id == "contacts.admin":
                trigger.click()
                expect(controls).to_have_count(0)
                row = table.locator(".el-table__body-wrapper tbody tr").first
                row.locator(".el-checkbox").first.click()
                expect(row.locator(".el-checkbox__input.is-checked")).to_have_count(1)
                trigger.click()
                expect(controls).to_be_visible()
            page.get_by_role("button", name="Make Alias column wider").click()
            saved_raw = page.evaluate("localStorage.getItem('deskforge_table_widths_v1')")
            saved = json.loads(saved_raw) if saved_raw else {}
            after_immediate, after = wait_for_column_width(
                page, col, start + 10, f"{table_id}: wider click")
            require(abs(after - start - 10) <= 1.5,
                    f"{table_id}: click did not widen Alias by 10px "
                    f"({start} -> {after}; immediate={after_immediate})")
            require(saved.get(table_id, {}).get("prop:alias") == rounded_column_width(start + 10),
                    f"{table_id}: wider click did not store its requested width "
                    f"({start} -> {after}, {saved})")
            require(not calls and col.get_attribute("aria-sort") == sort,
                    f"{table_id}: resize click changed sort or sent a table request: {calls}")
            page.get_by_role("button", name="Reset width").click()
            stored_raw = page.evaluate("localStorage.getItem('deskforge_table_widths_v1')")
            stored = json.loads(stored_raw) if stored_raw else {}
            reset_immediate, reset_width = wait_for_column_width(
                page, col, start, f"{table_id}: normal reset")
            expect(controls).to_have_count(0)
            expect(trigger).to_be_focused()
            require("prop:alias" not in stored.get(table_id, {}) and
                    abs(reset_width - start) <= 1.5,
                    f"{table_id}: reset did not restore the starting width: {stored}; "
                    f"immediate={reset_immediate}, settled={reset_width}")
            if table_id == "contacts.admin":
                require(stored.get("contacts.admin", {}).get("prop:id") == 188 and
                        stored.get("unrelated.table", {}).get("prop:alias") == 333 and
                        page.evaluate("localStorage.getItem('peer_visible_columns')") == prefs,
                        f"contacts.admin: reset overwrote unrelated preferences: {stored}")
                expect(row.locator(".el-checkbox__input.is-checked")).to_have_count(1)
                other = page.locator(
                    '.data-table__resize[data-resize-table="contacts.admin"][data-column-resize="prop:id"]'
                )
                trigger.click()
                expect(controls).to_be_visible()
                other.click()
                expect(controls).to_have_count(1)
                expect(trigger).to_have_attribute("aria-expanded", "false")
                expect(other).to_have_attribute("aria-expanded", "true")
                other.click()
                expect(controls).to_have_count(0)
                trigger.click()
                page.get_by_role("button", name="Make Alias column wider").click()
                expected = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))[
                    "contacts.admin"]["prop:alias"]
                page.reload(wait_until="domcontentloaded")
                table = page.locator(".data-table").first
                expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
                restored_immediate, restored_width = wait_for_column_width(
                    page, column_width(table), expected, "contacts.admin: persisted reload")
                require(abs(restored_width - expected) <= 1.5,
                        f"contacts.admin: persisted width did not restore ({expected}; "
                        f"immediate={restored_immediate}, settled={restored_width})")
        finally:
            page.close()
            context.close()

    context, page, table, trigger, calls = opened(
        "/admin/address-book/books", "contacts.admin", width_seed={},
        viewport=(1920, 1080))
    try:
        col = column_width(table)
        automatic = col.evaluate("el => el.getBoundingClientRect().width")
        require(automatic > 170,
                f"contacts.admin: Alias must start flex-sized above its 160px floor: {automatic}")
        calls.clear()

        trigger.click()
        controls = page.locator(".data-table__resize-popover:visible")
        expect(controls).to_be_visible()
        trigger.click()
        expect(controls).to_have_count(0)
        closed_width = col.evaluate("el => el.getBoundingClientRect().width")
        stored_raw = page.evaluate("localStorage.getItem('deskforge_table_widths_v1')")
        stored = json.loads(stored_raw) if stored_raw else {}
        require(abs(closed_width - automatic) <= 1.5 and
                "prop:alias" not in stored.get("contacts.admin", {}),
                f"contacts.admin: open/close pinned automatic Alias width "
                f"({automatic} -> {closed_width}, {stored})")

        trigger.click()
        page.get_by_role("button", name="Make Alias column wider").click()
        requested_wider = rounded_column_width(automatic + 10)
        stored = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')") or "{}")
        wider_immediate, wider = wait_for_column_width(
            page, col, automatic + 10, "contacts.admin: automatic width plus 10px")
        require(abs(wider - automatic - 10) <= 1.5,
                f"contacts.admin: first wider action was not relative to rendered "
                f"Alias width ({automatic} -> {wider}; immediate={wider_immediate})")
        require(stored.get("contacts.admin", {}).get("prop:alias") == requested_wider,
                f"contacts.admin: first wider action did not store its requested width "
                f"({automatic} -> {wider}, requested {requested_wider}, {stored})")
        page.get_by_role("button", name="Reset width").click()
        stored = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')") or "{}")
        expect(controls).to_have_count(0)
        reset_immediate, reset_width = wait_for_column_width(
            page, col, automatic, "contacts.admin: reset to automatic width")
        require(abs(reset_width - automatic) <= 1.5 and
                "prop:alias" not in stored.get("contacts.admin", {}),
                f"contacts.admin: reset did not restore automatic Alias width "
                f"({automatic} -> {reset_width}; immediate={reset_immediate}, {stored})")

        trigger.click()
        page.get_by_role("button", name="Make Alias column narrower").click()
        requested_narrower = rounded_column_width(automatic - 10)
        stored = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')") or "{}")
        narrower_immediate, narrower = wait_for_column_width(
            page, col, automatic - 10, "contacts.admin: automatic width minus 10px")
        require(abs(narrower - automatic + 10) <= 1.5,
                f"contacts.admin: first narrower action was not relative to rendered "
                f"Alias width ({automatic} -> {narrower}; immediate={narrower_immediate})")
        require(stored.get("contacts.admin", {}).get("prop:alias") == requested_narrower,
                f"contacts.admin: first narrower action did not store its requested width "
                f"({automatic} -> {narrower}, requested {requested_narrower}, {stored})")
        require(not calls,
                f"contacts.admin: narrowing Alias sent a table request: {calls}")

        page.reload(wait_until="domcontentloaded")
        table = page.locator(".data-table").first
        expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
        col = column_width(table)
        restored = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')") or "{}")
        restored_narrower_immediate, restored_narrower = wait_for_column_width(
            page, col, narrower, "contacts.admin: narrower persisted reload")
        require(abs(restored_narrower - narrower) <= 1.5,
                f"contacts.admin: visible narrower width did not restore at 1920 "
                f"({narrower} -> {restored_narrower}; immediate={restored_narrower_immediate})")
        require(restored.get("contacts.admin", {}).get("prop:alias") == requested_narrower,
                f"contacts.admin: requested narrower width changed during reload "
                f"({requested_narrower}, {restored})")
        calls.clear()
        trigger.click()
        expect(controls).to_be_visible()
        page.get_by_role("button", name="Reset width").click()
        stored = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')") or "{}")
        expect(controls).to_have_count(0)
        reset_immediate, reset_width = wait_for_column_width(
            page, col, automatic, "contacts.admin: persisted automatic reset")
        require("prop:alias" not in stored.get("contacts.admin", {}) and
                abs(reset_width - automatic) <= 1.5 and
                not calls,
                f"contacts.admin: automatic width reset or no-request behavior changed: "
                f"{stored}, {calls}; immediate={reset_immediate}, settled={reset_width}")
    finally:
        page.close()
        context.close()

    context, page, table, trigger, _calls = opened(
        "/admin/devices", "devices.all", width_seed={})
    try:
        right_header = table.locator(".el-table__header-wrapper th.is-sortable").filter(
            has_text=translator("en")("Hostname")).first
        right_trigger = right_header.locator(".data-table__resize")
        # This explicit class fixture proves right-aligned geometry only; it is
        # not a natural post-sort state or evidence for the native click below.
        right_alignment = check_header_target(
            page, right_trigger, translator("en"), "Hostname",
            "devices.all forced-right diagnostic fixture (geometry only; not post-sort)",
            force_alignment="right")
        require(right_alignment["alignment"] == "right",
                f"devices.all: forced-right diagnostic fixture did not render right alignment: "
                f"{right_alignment}")
        check_target(
            right_trigger, "devices.all forced-right diagnostic fixture (geometry only)",
            scroll=False)
    finally:
        page.close()
        context.close()

    context, page, table, trigger, calls = opened(
        "/admin/devices", "devices.all", width_seed={})
    try:
        default_id = page.locator(
            '.data-table__resize[data-resize-table="devices.all"][data-column-resize="prop:id"]'
        )
        expect(default_id).to_have_count(1)
        default_width = default_id.locator("xpath=ancestor::th[1]").evaluate(
            "el => el.getBoundingClientRect().width")
        require(abs(default_width - 140) <= 1.5,
                f"devices.all: default-width representative did not load at 140px: {default_width}")
        check_target(default_id, "devices.all default ID")
        check_header_target(page, default_id, translator("en"), "ID", "devices.all default ID")

        hostname_header = table.locator(".el-table__header-wrapper th.is-sortable").filter(
            has_text=translator("en")("Hostname")).first
        hostname_trigger = hostname_header.locator(".data-table__resize")
        sort_trigger = hostname_header.locator(".caret-wrapper")
        expect(sort_trigger).to_have_count(1)
        sort_trigger.focus()
        expect(sort_trigger).to_be_focused()
        sort_bounds = sort_trigger.bounding_box()
        require(sort_bounds is not None, "devices.all: sort target has no pointer bounds")
        previous_sort = hostname_header.get_attribute("aria-sort")
        calls.clear()
        page.mouse.click(sort_bounds["x"] + sort_bounds["width"] / 2,
                         sort_bounds["y"] + sort_bounds["height"] / 2)
        page.wait_for_function("""() => {
          const button = document.querySelector(
            '.devices-page .data-table__resize[data-column-resize="prop:hostname"]')
          const value = button?.closest('th')?.getAttribute('aria-sort')
          return value === 'ascending' || value === 'descending'
        }""")
        wait_for_hostname_header_settled(page)
        current_sort = hostname_header.get_attribute("aria-sort")
        sort_requests = [request for request in calls
                         if urlparse(request).path.rstrip("/").endswith("/peer/list")]
        require(previous_sort is None and current_sort in ("ascending", "descending") and
                any(parse_qs(urlparse(request).query).get("sort_by") == ["hostname"]
                    for request in sort_requests),
                f"devices.all: caret-center click did not change/dispatch Hostname sort "
                f"({previous_sort} -> {current_sort}): {calls}")
        expect(page.locator(".data-table__resize-popover:visible")).to_have_count(0)

        calls.clear()
        post_sort_geometry = check_target(
            hostname_trigger, "devices.all natural Hostname header after sort", scroll=False)
        post_sort_header = hostname_trigger.evaluate("""button => {
          const header = button.closest('th'), sort = header?.querySelector('.caret-wrapper')
          const r = sort?.getBoundingClientRect()
          const center = r && {x:r.left + r.width / 2, y:r.top + r.height / 2}
          const hit = center && document.elementFromPoint(center.x, center.y)
          const resize = button.getBoundingClientRect()
          return {
            alignment:['is-left', 'is-center', 'is-right']
              .find(value => header?.classList.contains(value))?.slice(3) ?? null,
            sort:r && {width:r.width, height:r.height,
              inViewport:r.left >= 0 && r.top >= 0 && r.right <= innerWidth && r.bottom <= innerHeight},
            sortCenterHit:Boolean(sort && (sort === hit || sort.contains(hit))),
            overlap:Boolean(r && Math.min(resize.right, r.right) > Math.max(resize.left, r.left) &&
              Math.min(resize.bottom, r.bottom) > Math.max(resize.top, r.top)),
            resizerFocused:document.activeElement === button,
          }
        }""")
        post_sort_geometry.update(post_sort_header)
        sort_geometry = post_sort_geometry["sort"]
        require(post_sort_geometry["alignment"] == "left" and not post_sort_geometry["resizerFocused"] and
                sort_geometry is not None and sort_geometry["width"] >= 24 and
                sort_geometry["height"] >= 24 and sort_geometry["inViewport"] and
                post_sort_geometry["sortCenterHit"] and not post_sort_geometry["overlap"],
                f"devices.all: natural post-sort Hostname header geometry changed: {post_sort_geometry}")
        controls = page.locator(".data-table__resize-popover:visible")
        activate_resize_with_diagnostics(
            page, hostname_trigger, controls, post_sort_geometry,
            {"table": "devices.all", "column": "prop:hostname"},
            "devices.all Hostname post-sort resize", calls)
        require(not calls and hostname_header.get_attribute("aria-sort") == current_sort,
                f"devices.all: resize-center click sorted instead of opening width controls: {calls}")
        page.keyboard.press("Escape")
        expect(controls).to_have_count(0)
        expect(hostname_trigger).to_be_focused()

        start = hostname_header.evaluate("el => el.getBoundingClientRect().width")
        resize_bounds = hostname_trigger.bounding_box()
        require(resize_bounds is not None, "devices.all: resize target lost pointer bounds")
        id_header = default_id.locator("xpath=ancestor::th[1]")
        id_bounds = id_header.bounding_box()
        require(id_bounds is not None and start > 0,
                f"devices.all: Hostname/ID gesture headers have no pointer bounds "
                f"({start}, {id_bounds})")
        id_sort = id_header.get_attribute("aria-sort")
        calls.clear()
        start_x = resize_bounds["x"] + resize_bounds["width"] / 2
        page.mouse.move(start_x, resize_bounds["y"] + resize_bounds["height"] / 2)
        page.mouse.down()
        end_x = id_bounds["x"] + id_bounds["width"] / 2
        end_y = id_bounds["y"] + id_bounds["height"] / 2
        page.mouse.move(end_x, end_y, steps=6)
        over_id = id_header.evaluate(
            "(el, point) => {const hit = document.elementFromPoint(point.x, point.y); "
            "return hit === el || el.contains(hit)}",
            {"x": end_x, "y": end_y})
        require(over_id, f"devices.all: drag no longer ends over the ID header: {end_x}, {end_y}")
        page.mouse.up()
        stored_hostname = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        requested_hostname = stored_hostname["devices.all"]["prop:hostname"]
        clamped_hostname_request = max(108, min(
            1600, rounded_column_width(start + end_x - start_x)))
        hostname_immediate, hostname_width = wait_for_column_width(
            page, hostname_header, 108, "devices.all: post-sort Hostname drag")
        require(requested_hostname == clamped_hostname_request and
                abs(start - 108) <= 1.5 and abs(hostname_width - 108) <= 1.5 and
                hostname_header.get_attribute("aria-sort") == current_sort and
                id_header.get_attribute("aria-sort") == id_sort and not calls,
                f"devices.all: drag ending over ID did not retain the clamped minimum-width "
                f"geometry/override independently of sorting (start={start}, rendered={hostname_width}, "
                f"immediate={hostname_immediate}, requested={clamped_hostname_request}, "
                f"stored={requested_hostname}, sort="
                f"{hostname_header.get_attribute('aria-sort')}/{id_header.get_attribute('aria-sort')}, "
                f"requests={calls})")
        expect(page.locator(".data-table__resize-popover:visible")).to_have_count(0)
        hostname_trigger.click()
        expect(page.locator(".data-table__resize-popover:visible")).to_be_visible()
        hostname_trigger.click()
        expect(page.locator(".data-table__resize-popover:visible")).to_have_count(0)
        require(hostname_header.get_attribute("aria-sort") == current_sort and
                id_header.get_attribute("aria-sort") == id_sort and not calls,
                f"devices.all: independent activation after drag did not remain isolated: {calls}")

        col = column_width(table)
        bounds = trigger.bounding_box()
        require(bounds is not None, "devices.all: resize target has no pointer bounds")
        x, y = bounds["x"] + bounds["width"] / 2, bounds["y"] + bounds["height"] / 2
        start = col.evaluate("el => el.getBoundingClientRect().width")
        calls.clear()
        page.mouse.move(x, y)
        page.mouse.down()
        page.mouse.move(x + 48, y, steps=6)
        page.mouse.up()
        requested = rounded_column_width(start + 48)
        stored = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        committed_width = stored["devices.all"]["prop:alias"]
        committed_immediate, committed = wait_for_column_width(
            page, col, requested, "devices.all: Alias drag commit")
        require(committed > start + 20,
                f"devices.all: drag did not visibly widen Alias "
                f"({start} -> {committed}; immediate={committed_immediate})")
        require(abs(committed - requested) <= 1.5,
                f"devices.all: rendered Alias drag width did not match requested integer "
                f"({requested} -> {committed})")
        require(committed_width == requested,
                f"devices.all: drag did not commit width "
                f"({start} -> {committed}, requested {requested}, {stored})")
        expect(page.locator(".data-table__resize-popover:visible")).to_have_count(0)
        selector = '[data-column-resize="prop:alias"][data-resize-table="devices.all"]'
        resize_trigger = page.locator(selector)
        cancel_bounds = resize_trigger.bounding_box()
        require(cancel_bounds is not None, "devices.all: cancel target lost pointer bounds")
        cancel_x = cancel_bounds["x"] + cancel_bounds["width"] / 2
        cancel_y = cancel_bounds["y"] + cancel_bounds["height"] / 2
        page.evaluate("""selector => {
          const record = event => {
            if (!(event.target instanceof Element) || !event.target.closest(selector)) return;
            window.__widthPilotPointerId = event.pointerId;
            document.removeEventListener('pointerdown', record, true);
          };
          document.addEventListener('pointerdown', record, true);
        }""", selector)
        cdp = page.context.new_cdp_session(page)
        cdp.send("Input.dispatchTouchEvent", {
            "type": "touchStart",
            "touchPoints": [{"x": cancel_x, "y": cancel_y, "id": 1}],
        })
        cdp.send("Input.dispatchTouchEvent", {
            "type": "touchMove",
            "touchPoints": [{"x": cancel_x + 36, "y": cancel_y, "id": 1}],
        })
        pointer_id = page.evaluate("window.__widthPilotPointerId")
        require(isinstance(pointer_id, int) and
                resize_trigger.evaluate("(el, id) => el.hasPointerCapture(id)", pointer_id),
                f"devices.all: native drag did not capture its pointer: {pointer_id}")
        preview_requested = committed_width + 36
        preview_immediate, preview_width = wait_for_column_width(
            page, col, preview_requested, "devices.all: native pointer preview")
        require(preview_width > committed + 20,
                f"devices.all: native pointer preview was not visible "
                f"(immediate={preview_immediate}, settled={preview_width})")
        # Chromium touchCancel emits a browser pointercancel and releases the
        # capture, unlike a synthetic document-level pointer event.
        cdp.send("Input.dispatchTouchEvent", {
            "type": "touchCancel",
            "touchPoints": [],
        })
        cdp.detach()
        cancelled_stored = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        pointer_released = not resize_trigger.evaluate(
            "(el, id) => el.hasPointerCapture(id)", pointer_id)
        cancel_immediate, cancelled_width = wait_for_column_width(
            page, col, committed_width, "devices.all: pointercancel rollback")
        require(abs(cancelled_width - committed_width) <= 1.5 and
                cancelled_stored == stored and pointer_released,
                f"devices.all: captured pointercancel failed to roll back preview "
                f"(immediate={cancel_immediate}, settled={cancelled_width})")
        expect(page.locator(".data-table__resize-popover:visible")).to_have_count(0)
        trigger.focus()
        trigger.press("Enter")
        controls = page.locator(".data-table__resize-popover:visible")
        expect(controls).to_be_visible()
        page.keyboard.press("Escape")
        expect(controls).to_have_count(0)
        expect(trigger).to_be_focused()
        page.keyboard.press("ArrowRight")
        keyboard_requested = committed_width + 10
        keyboard_stored = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        keyboard_immediate, keyboard_width = wait_for_column_width(
            page, col, keyboard_requested, "devices.all: focused ArrowRight")
        require(keyboard_width > committed + 1 and
                keyboard_stored["devices.all"]["prop:alias"] == keyboard_requested,
                f"devices.all: focused ArrowRight did not adjust width "
                f"({committed} -> {keyboard_width}; immediate={keyboard_immediate}, "
                f"requested={keyboard_requested}, stored={keyboard_stored})")
        page.keyboard.press("Home")
        raw = page.evaluate("localStorage.getItem('deskforge_table_widths_v1')")
        home_immediate, home_width = wait_for_column_width(
            page, col, start, "devices.all: focused Home reset")
        require("prop:alias" not in json.loads(raw or "{}").get("devices.all", {}),
            f"devices.all: focused Home did not reset width "
            f"(immediate={home_immediate}, settled={home_width})")
        expect(trigger).to_be_focused()
        trigger.press("Enter")
        controls = page.locator(".data-table__resize-popover:visible")
        expect(controls).to_be_visible()
        expect(controls.locator("button").first).to_be_focused()
        page.keyboard.press("Escape")
        expect(controls).to_have_count(0)
        expect(trigger).to_be_focused()
        require(not calls, f"devices.all: resize dispatched table requests: {calls}")
    finally:
        page.close()
        context.close()

    context, page, table, trigger, _calls = opened(
        "/my/address-books", "contacts.personal", touch=True, width_seed={})
    try:
        check_target(trigger, "contacts.personal touch")
        before = column_width(table).evaluate("el => el.getBoundingClientRect().width")
        trigger.tap()
        expect(page.locator(".data-table__resize-popover:visible")).to_be_visible()
        page.get_by_role("button", name="Make Alias column wider").tap()
        touch_immediate, touch_width = wait_for_column_width(
            page, column_width(table), before + 10, "contacts.personal: touch widen")
        require(touch_width > before + 1,
                f"contacts.personal: touch tap did not adjust width "
                f"(immediate={touch_immediate}, settled={touch_width})")
        page.get_by_role("button", name="Reset width").tap()
        touch_reset_immediate, touch_reset_width = wait_for_column_width(
            page, column_width(table), before, "contacts.personal: touch reset")
        expect(page.locator(".data-table__resize-popover:visible")).to_have_count(0)
        require(abs(touch_reset_width - before) <= 1.5,
                f"contacts.personal: touch reset did not restore automatic width "
                f"(immediate={touch_reset_immediate}, settled={touch_reset_width})")
    finally:
        page.close()
        context.close()

    context, page, table, trigger, _calls = opened(
        "/admin/address-book/books", "contacts.admin", width_seed={}, storage_failure="write")
    try:
        start = column_width(table).evaluate("el => el.getBoundingClientRect().width")
        trigger.click()
        page.get_by_role("button", name="Make Alias column wider").click()
        saved = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        col = column_width(table)
        write_immediate, write_width = wait_for_column_width(
            page, col, start + 10, "contacts.admin: denied width write")
        expect_width_not_saved(page)
        require(write_width > start + 1 and saved == {},
                f"contacts.admin: denied width write did not remain usable without saving "
                f"({start} -> {write_width}; immediate={write_immediate}; stored={saved})")
    finally:
        page.close()
        context.close()

    baseline_seed = {
        "contacts.admin": {"prop:id": 188},
        "unrelated.table": {"prop:alias": 333},
    }
    context, page, table, trigger, _calls = opened(
        "/admin/address-book/books", "contacts.admin", width_seed=baseline_seed)
    try:
        baseline_id = page.locator(
            '.data-table__resize[data-resize-table="contacts.admin"][data-column-resize="prop:id"]'
        ).locator("xpath=ancestor::th[1]")
        baseline_id_immediate, baseline_id_width = wait_for_column_width(
            page, baseline_id, 188, "contacts.admin: automatic-width baseline sibling ID")
        automatic_alias = column_width(table).evaluate("el => el.getBoundingClientRect().width")
        baseline_stored = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')"))
        require(baseline_stored == baseline_seed and abs(baseline_id_width - 188) <= 1.5,
                f"contacts.admin: automatic-width baseline lost comparable sibling settings "
                f"(ID immediate={baseline_id_immediate}, settled={baseline_id_width}, "
                f"stored={baseline_stored})")
    finally:
        page.close()
        context.close()

    reset_seed = {
        "contacts.admin": {"prop:alias": 210, "prop:id": 188},
        "unrelated.table": {"prop:alias": 333},
    }
    require(abs(automatic_alias - 210) > 20,
            f"contacts.admin: denied-reset seed 210px is not meaningfully distinct from "
            f"automatic Alias width {automatic_alias}")
    context, page, table, trigger, _calls = opened(
        "/admin/address-book/books", "contacts.admin",
        width_seed=reset_seed, storage_failure="reset")
    try:
        col = column_width(table)
        seeded_immediate, seeded_width = wait_for_column_width(
            page, col, 210, "contacts.admin: seeded denied-reset width")
        before_reset = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        require(before_reset == reset_seed and abs(seeded_width - 210) <= 1.5,
                f"contacts.admin: persisted width did not restore before denied reset "
                f"(immediate={seeded_immediate}, settled={seeded_width}, stored={before_reset})")
        saved_id = page.locator(
            '.data-table__resize[data-resize-table="contacts.admin"][data-column-resize="prop:id"]'
        ).locator("xpath=ancestor::th[1]")
        id_immediate, id_width = wait_for_column_width(
            page, saved_id, 188, "contacts.admin: seeded sibling ID width")
        trigger.click()
        page.get_by_role("button", name="Reset width").click()
        saved = json.loads(page.evaluate("localStorage.getItem('deskforge_table_widths_v1')"))
        reset_immediate, reset_width = wait_for_column_width(
            page, col, automatic_alias, "contacts.admin: denied reset automatic layout")
        expect_width_not_saved(page)
        id_after_immediate, id_after_width = wait_for_column_width(
            page, saved_id, 188, "contacts.admin: denied reset preserves sibling width")
        require(abs(reset_width - automatic_alias) <= 1.5 and saved == reset_seed and
                abs(id_after_width - id_width) <= 1.5,
                f"contacts.admin: denied reset did not use automatic layout while preserving "
                f"stored widths (automatic={automatic_alias}, seeded={seeded_width}, "
                f"immediate={reset_immediate}, settled={reset_width}, "
                f"ID={id_width}/{id_after_width}, ID immediate={id_after_immediate}, "
                f"stored={saved})")
        page.reload(wait_until="domcontentloaded")
        table = page.locator(".data-table").first
        expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
        saved_after_reload = json.loads(page.evaluate(
            "localStorage.getItem('deskforge_table_widths_v1')"))
        reload_immediate, reload_width = wait_for_column_width(
            page, column_width(table), 210, "contacts.admin: denied-reset reload restores old width")
        reloaded_id = page.locator(
            '.data-table__resize[data-resize-table="contacts.admin"][data-column-resize="prop:id"]'
        ).locator("xpath=ancestor::th[1]")
        reload_id_immediate, reload_id_width = wait_for_column_width(
            page, reloaded_id, 188, "contacts.admin: denied-reset reload preserves sibling width")
        require(abs(reload_width - 210) <= 1.5 and saved_after_reload == reset_seed and
                abs(reload_id_width - 188) <= 1.5,
                f"contacts.admin: old widths did not restore after denied reset "
                f"(Alias immediate={reload_immediate}, settled={reload_width}; "
                f"ID immediate={reload_id_immediate}, settled={reload_id_width}; "
                f"stored={saved_after_reload})")
    finally:
        page.close()
        context.close()

    context = None
    try:
        context = new_context(browser, 1280, 800, "en", "light", handler=api, width_seed={})
        page, _, _ = open_page(context, "/admin/users", ".data-table")
        expect(page.locator('.data-table__resize[data-resize-table="users.admin"]')).to_have_count(10)
        page.goto(BASE + "/admin/#/admin/devices", wait_until="domcontentloaded")
        table = page.locator(".data-table").first
        expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
        page.get_by_role("button", name=translator("en")("Import")).click()
        expect(page.locator(".el-popover:visible .el-upload")).to_be_visible()
        page.locator('.el-popover:visible input[type="file"]').set_input_files({
            "name": "import-check.csv",
            "mimeType": "text/csv",
            "buffer": b"id,cpu,hostname,memory,os,username,uuid,version,group_id\n"
                      b"123456789,8,workstation,16GB,Linux,operator,fixture-uuid,1.0,0\n",
        })
        dialog = page.locator(".app-dialog:visible")
        expect(dialog).to_be_visible()
        errors = dialog.locator(".data-table")
        expect(errors.locator(".el-table")).to_have_attribute("aria-busy", "false")
        expect(errors.locator(".el-table__body-wrapper tbody tr")).to_have_count(1)
        expect(errors.locator('.data-table__resize[data-resize-table="devices.import-errors"]')).to_have_count(3)
        index_header = errors.locator(".el-table__header-wrapper th").filter(
            has_text=translator("en")("Index"))
        expect(index_header).to_have_count(1)
        expect(index_header.locator(".data-table__resize")).to_have_count(0)
        expect(errors.locator(".el-table__body-wrapper tbody tr").first).to_contain_text("0")
        if output:
            page.screenshot(path=str(output / "head-1280x800-en-light-devices-import-errors.png"),
                            full_page=True, animations="disabled")
    finally:
        if context:
            context.close()


    if output and os.environ.get("DESKFORGE_VISUAL_BASE_DIST"):
        for route, table_id in pilots[:2]:
            context = new_context(browser, 1280, 800, "en", "light", handler=api, width_seed={})
            try:
                page = context.new_page()
                page.goto(BASE + "/base/admin/#" + route, wait_until="domcontentloaded")
                table = page.locator(".data-table").first
                expect(table).to_be_visible()
                expect(table.locator(".el-table")).to_have_attribute("aria-busy", "false")
                page.screenshot(path=str(output / f"base-1280x800-en-light-{table_id}.png"),
                                full_page=True, animations="disabled")
            finally:
                context.close()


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
            print("PASS table UI head default-columns Actions static 1920/3440", flush=True)
            checked("head metrics", lambda: check_metrics(browser, output, report))
            checked("head dashboard", lambda: check_dashboard(browser, output, report))
            checked("head display timezone", lambda: check_display_timezone(browser, output, report))
            print("PASS table UI head metrics/dashboard/display-timezone", flush=True)
            checked("head table accessibility", lambda: check_table_accessibility(browser, output, report))
            print("PASS table UI head table accessibility (scroll sync/aria-sort/focus)", flush=True)
            checked("head column-width pilot", lambda: check_column_width_pilot(browser, output))
            print("PASS table UI head column-width pilot", flush=True)
            checked("head relay activity narrow", lambda: check_relay_activity_narrow(browser, output, report))
            print("PASS table UI head relay activity narrow local scroller", flush=True)
            checked("head upgrade environment", lambda: check_upgrade_environment(browser, output, report))
            print("PASS table UI head upgrade environment DataTable", flush=True)
            checked("head clock guard", lambda: check_clock_guard(browser, output, report))
            print("PASS table UI head clock guard routes", flush=True)
    finally:
        if output:
            (output / "report.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
    print(f"PASS table UI matrix: {passed_contexts} rendered contexts, mock API only", flush=True)


if __name__ == "__main__":
    main()
