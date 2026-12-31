"""Organization portal visual acceptance matrix and base/head shell evidence.

Mock API only. Head captures the full organization portal matrix at the
established 1280x800 / 1920x1080 / 3440x1440 baselines, light/dark and
en/ru/zh-CN, plus the narrow contexts, audit tabs, key dialogs/drawers and
exception scenarios. When DESKFORGE_VISUAL_BASE_DIST is provided, the base
bundle (75c7d2c8, pre-organization routes) is captured for the flag-off global
consumers and legacy/flag-off behavior with the same fixtures.

Optional DESKFORGE_VISUAL_OUTPUT=<directory> saves full-page PNGs and
geometry.json / report.json under <directory>/org. No live server access.
"""
import copy
import json
import os
import re
import subprocess
from contextlib import contextmanager
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import TimeoutError as PlaywrightTimeoutError, expect, sync_playwright
from admin_ui_browser import BASE, require, wait_dialog_settled
from admin_ui_fixtures import (
    LOCALE_FILES,
    LOCALE_TAGS,
    ORG_DISABLED_ID,
    ORG_LICENSE_NOW,
    ORG_TEST_TOKEN,
    RICH_DEVICE_GROUPS,
    RICH_LOGIN_LOGS,
    OrgMockAPI,
    org_audit_conns_fixture,
    org_audit_files_fixture,
    org_license_fixture,
    rich_peer_fixture,
)
from admin_ui_server_visual import CATALOG, NARROW, VIEWPORTS, visual_settings

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_TIMEOUT = 20000
expect.set_options(timeout=DEFAULT_TIMEOUT)

HEAD_SHA = "unknown"
BASE_SHA = "75c7d2c8793c29c0616fa64e4c828c808e958969"
BRANCH = "unknown"
try:
    HEAD_SHA = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "HEAD"],
                              capture_output=True, text=True, check=True).stdout.strip()
    BRANCH = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "--abbrev-ref", "HEAD"],
                            capture_output=True, text=True, check=True).stdout.strip()
    resolved_base = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "75c7d2c8"],
                                   capture_output=True, text=True, check=True).stdout.strip()
    BASE_SHA = resolved_base or BASE_SHA
except (OSError, subprocess.CalledProcessError):
    pass

HEAD_DIST = str((ROOT / "admin-ui" / "dist").resolve())
BASE_DIST = (str(Path(os.environ["DESKFORGE_VISUAL_BASE_DIST"]).resolve())
             if os.environ.get("DESKFORGE_VISUAL_BASE_DIST") else None)
CHANNEL = os.environ.get("DESKFORGE_TEST_BROWSER_CHANNEL") or None

LANGS = list(LOCALE_FILES)
CATALOGS = {lang: json.loads((CATALOG / filename).read_text(encoding="utf-8"))
            for lang, filename in LOCALE_FILES.items()}


def t(lang, key, params=None, num=None):
    entry = CATALOGS[lang].get(key) or {}
    if lang == "ru" and isinstance(num, (int, float)) and "Few" in entry and "Many" in entry:
        if num % 10 in (2, 3, 4) and num % 100 not in (12, 13, 14):
            form = "Few"
        elif num % 10 == 1 and num % 100 != 11:
            form = "One"
        else:
            form = "Many"
        text = entry.get(form) or entry.get("One") or key
    else:
        text = entry.get("Other") if isinstance(num, (int, float)) and num > 1 and entry.get("Other") else entry.get("One")
    if not isinstance(text, str):
        return key
    for name, value in (params or {}).items():
        text = text.replace("{" + str(name) + "}", str(value))
    return text


# Multiword English chrome that must not leak into ru/zh-CN pages. Raw backend
# values (names, hostnames, action codes, file names, contexts) are data.
ENGLISH_UI_KEYS = (
    "OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit", "OrgLicense", "OrgAudit",
    "OrgDevices", "OrgDeviceGroups", "OrgLicenseReadOnlyNotice", "OrgAuditReadOnlyNotice",
    "OrgHomeLicenseTitle", "OrgLicenseFeaturesTitle", "OrgLicenseLimitsTitle",
    "OrgUsersHelp", "OrgLicenseHelp", "OrgAuditHelp", "OrgDevicesHelp", "OrgDeviceGroupsHelp",
    "OrgUsersAddMember", "OrgUserListProtectionTitle", "OrgUsersGroupDirectoryFallback",
    "OrgHomeLicenseExpiredAlert", "OrgUserDeleteTitle", "OrgUserDeleteDisableHelp",
    "OrgUserDeletePermanentHelp", "OrgDeviceDetailTitle", "OrgDeviceGroupCreateTitle",
    "OrgDeviceGroupDeleteTitle", "PeerAssignTitle", "OrgAuditTabLogin",
    "OrgAuditTabConnections", "OrgAuditTabFiles", "OrgAuditTabServer",
    "OrgContextSelectTitle", "OrgContextInvalidTitle", "OrgContextForbiddenTitle",
)
ENGLISH_BUTTON_KEYS = (
    "Refresh", "Filter", "Reset", "Create", "Delete", "Edit", "Save", "Cancel", "Confirm",
)

ORG_VIEWS = [
    ("home", None, None),
    ("users", None, "OrgUsers"),
    ("user-add", None, "OrgUserAdd"),
    ("user-edit", None, "OrgUserEdit"),
    ("license", None, "OrgLicense"),
    ("audit", "login", "OrgAudit"),
    ("audit", "connections", "OrgAudit"),
    ("audit", "files", "OrgAudit"),
    ("audit", "server", "OrgAudit"),
    ("devices", None, "OrgDevices"),
    ("device-groups", None, "OrgDeviceGroups"),
]
AUDIT_TABS = [
    ("login", "OrgAuditTabLogin", 2),
    ("connections", "OrgAuditTabConnections", 2),
    ("files", "OrgAuditTabFiles", 2),
    ("server", "OrgAuditTabServer", 5),
]
LIST_VIEWS = {"users", "devices", "device-groups", "audit"}
FORM_VIEWS = {"user-add", "user-edit"}

MATRIX = [(w, h, lang, theme) for w, h in VIEWPORTS for lang in LANGS
          for theme in ("light", "dark")] + list(NARROW)
# Key dialogs/drawers: all locale x theme combinations at 1280x800, all narrow
# contexts, plus wide boundedness samples.
DIALOG_MATRIX = {
    (1280, 800, "en", "light"), (1280, 800, "en", "dark"),
    (1280, 800, "ru", "light"), (1280, 800, "ru", "dark"),
    (1280, 800, "zh-CN", "light"), (1280, 800, "zh-CN", "dark"),
    (390, 844, "ru", "light"), (768, 900, "zh-CN", "dark"), (640, 400, "en", "light"),
    (1920, 1080, "en", "light"), (3440, 1440, "zh-CN", "dark"),
}
DIALOG_ONLY_CONTEXTS = sorted(DIALOG_MATRIX - set(MATRIX))

# Representative base/head comparison: every viewport, locale, theme and narrow
# context is represented across the global consumer views.
GLOBAL_CONTEXTS = [
    (1280, 800, "en", "light"), (1280, 800, "ru", "dark"),
    (1920, 1080, "zh-CN", "light"), (3440, 1440, "en", "dark"),
    (390, 844, "ru", "light"), (768, 900, "zh-CN", "dark"), (640, 400, "en", "light"),
]
GLOBAL_VIEWS = [
    {"key": "dashboard", "route": "/dashboard", "root": ".dashboard", "title": "Dashboard"},
    {"key": "admin-users", "route": "/admin/users", "root": ".security-page", "title": "Users"},
    {"key": "admin-devices", "route": "/admin/devices", "root": ".devices-page", "title": "AllDevices"},
    {"key": "server-license", "route": "/admin/server/license", "root": ".license-page", "title": "License"},
    {"key": "login-logs", "route": "/admin/monitoring/login-logs", "root": ".monitoring-page", "title": "LoginHistory"},
    {"key": "connections", "route": "/admin/monitoring/connections", "root": ".monitoring-page", "title": "ConnectionHistory"},
    {"key": "file-transfers", "route": "/admin/monitoring/file-transfers", "root": ".monitoring-page", "title": "FileTransferHistory"},
    {"key": "server-config", "route": "/admin/server/config", "root": ".server-config", "title": "ServerConfig"},
]

GEOMETRY_JS = r"""({rootSelector, layerSelector}) => {
  const rect = el => {
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return { x: r.x, y: r.y, left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
  };
  const visible = el => {
    if (!el) return false;
    const cs = getComputedStyle(el);
    return cs.display !== 'none' && cs.visibility !== 'hidden' && el.getClientRects().length > 0;
  };
  const firstVisible = sel => {
    if (!sel) return null;
    return Array.from(document.querySelectorAll(sel)).find(visible) || null;
  };
  const root = document.documentElement;
  const main = document.querySelector('.app-main');
  const mainStyle = main ? getComputedStyle(main) : null;
  const contentLeft = main ? main.getBoundingClientRect().left + main.clientLeft + parseFloat(mainStyle.paddingLeft) : null;
  const contentTop = main ? main.getBoundingClientRect().top + main.clientTop + parseFloat(mainStyle.paddingTop) : null;
  const contentWidth = main ? main.clientWidth - parseFloat(mainStyle.paddingLeft) - parseFloat(mainStyle.paddingRight) : null;
  const view = firstVisible(rootSelector);
  const header = firstVisible(rootSelector ? `${rootSelector} .page-header` : '.page-header');
  const headerTitle = header ? header.querySelector('h1') : firstVisible('.page-header h1');
  const headerActions = header ? Array.from(header.querySelectorAll('.page-header__actions button, .page-header__actions a')).filter(visible) : [];
  const headerActionClipped = contentWidth !== null ? headerActions.filter(el => {
    const r = el.getBoundingClientRect();
    return r.left < contentLeft - 1 || r.right > contentLeft + contentWidth + 1;
  }).length : 0;
  const filter = firstVisible(rootSelector ? `${rootSelector} .filter-bar` : '.filter-bar');
  const filterControls = filter ? Array.from(filter.querySelectorAll(
    '.filter-bar__control .el-input, .filter-bar__control .el-select, .filter-bar__control .el-date-editor, .filter-bar__form button'
  )).filter(visible) : [];
  const filterClipped = contentWidth !== null ? filterControls.filter(el => {
    const r = el.getBoundingClientRect();
    return r.left < contentLeft - 1 || r.right > contentLeft + contentWidth + 1;
  }).length : 0;
  const table = firstVisible(rootSelector ? `${rootSelector} .data-table` : '.data-table');
  const scroller = table ? table.querySelector('.data-table__scroller') : null;
  const elTable = table ? table.querySelector('.el-table') : null;
  const bodyWrap = table ? table.querySelector('.el-table__body-wrapper .el-scrollbar__wrap') : null;
  const footer = firstVisible(rootSelector ? `${rootSelector} .page-section__footer` : '.page-section__footer');
  const layer = firstVisible(layerSelector);
  const layerOverlay = layer ? layer.closest('.el-overlay') : null;
  const layerScroller = layer ? (layer.closest('.el-overlay-dialog') || layer.closest('.el-overlay')) : null;
  const layerBody = layer ? (layer.querySelector('.app-dialog__body, .app-drawer__body, .el-dialog__body, .el-drawer__body') || layer) : null;
  const layerControls = layer ? Array.from(layer.querySelectorAll(
    'button, input, select, textarea, .el-select__wrapper, .el-radio, .el-checkbox'
  )).filter(visible) : [];
  const layerRect = layer ? layer.getBoundingClientRect() : null;
  const clippedControls = layerControls.filter(el => {
    const r = el.getBoundingClientRect();
    return layerRect && (r.left < layerRect.left - 1 || r.right > layerRect.right + 1);
  }).map(el => ({
    tag: el.tagName,
    text: (el.innerText || el.getAttribute('aria-label') || '').trim().slice(0, 80),
    ...rect(el),
  }));
  const tagsStrip = firstVisible('.header-tags');
  const tags = tagsStrip ? Array.from(tagsStrip.querySelectorAll('.tag')).map(el =>
    (el.innerText || '').replace(/\s+/g, ' ').trim()) : [];
  const form = view ? view.querySelector('.org-user-form') : null;
  const formFields = form ? Array.from(form.querySelectorAll(
    '.org-user-form__fields .el-input, .org-user-form__fields .el-select'
  )).filter(visible) : [];
  const measureForm = parseFloat(getComputedStyle(root).getPropertyValue('--measure-form')) || 0;
  const measureFormControl = parseFloat(getComputedStyle(root).getPropertyValue('--measure-form-control')) || 0;
  const formFieldWidths = formFields.map(el => el.getBoundingClientRect().width);
  const sidebar = document.querySelector('.app-left');
  return {
    url: location.href,
    hash: location.hash,
    documentLang: root.lang,
    document: {
      clientWidth: root.clientWidth,
      scrollWidth: root.scrollWidth,
      clientHeight: root.clientHeight,
      scrollHeight: root.scrollHeight,
      pageOverflow: root.scrollWidth - root.clientWidth,
      pageOverflowFlag: root.scrollWidth > root.clientWidth + 1,
    },
    workspace: main ? {
      bounds: rect(main),
      clientWidth: main.clientWidth,
      scrollWidth: main.scrollWidth,
      mainOverflow: main.scrollWidth - main.clientWidth,
      contentLeft,
      contentTop,
      contentWidth,
      paddingLeft: parseFloat(mainStyle.paddingLeft),
      paddingRight: parseFloat(mainStyle.paddingRight),
    } : null,
    contentBounds: rect(view),
    contentMaxWidth: view ? getComputedStyle(view).maxWidth : null,
    pageHeader: header ? {
      bounds: rect(header),
      text: headerTitle ? (headerTitle.innerText || '').trim() : null,
      actionCount: headerActions.length,
      clippedActions: headerActionClipped,
    } : null,
    filterBar: filter ? {
      bounds: rect(filter),
      controlCount: filterControls.length,
      clippedControls: filterClipped,
      clientWidth: filter.clientWidth,
      scrollWidth: filter.scrollWidth,
    } : null,
    table: table ? {
      bounds: rect(table),
      scroller: scroller ? {
        bounds: rect(scroller),
        clientWidth: scroller.clientWidth,
        scrollWidth: scroller.scrollWidth,
        overflowX: getComputedStyle(scroller).overflowX,
      } : null,
      elTable: elTable ? {
        bounds: rect(elTable),
        scrollableX: elTable.classList.contains('el-table--scrollable-x'),
        ariaBusy: elTable.getAttribute('aria-busy'),
      } : null,
      bodyWrap: bodyWrap ? {
        clientWidth: bodyWrap.clientWidth,
        scrollWidth: bodyWrap.scrollWidth,
        scrollLeft: bodyWrap.scrollLeft,
      } : null,
      rowCount: table.querySelectorAll('.el-table__body-wrapper tbody tr').length,
      headerCount: table.querySelectorAll('.el-table__header-wrapper thead th').length,
    } : null,
    listFooter: footer ? {
      bounds: rect(footer),
      clientWidth: footer.clientWidth,
      scrollWidth: footer.scrollWidth,
      text: (footer.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 200),
    } : null,
    layer: layer ? {
      bounds: rect(layer),
      tag: layer.tagName,
      classes: layer.className,
      title: ((layer.querySelector('.el-dialog__title, .el-drawer__title') || {}).innerText || '').trim(),
      body: layerBody ? {
        bounds: rect(layerBody),
        clientWidth: layerBody.clientWidth,
        scrollWidth: layerBody.scrollWidth,
        clientHeight: layerBody.clientHeight,
        scrollHeight: layerBody.scrollHeight,
        overflowY: getComputedStyle(layerBody).overflowY,
      } : null,
      scroller: layerScroller ? {
        bounds: rect(layerScroller),
        clientWidth: layerScroller.clientWidth,
        scrollWidth: layerScroller.scrollWidth,
        clientHeight: layerScroller.clientHeight,
        scrollHeight: layerScroller.scrollHeight,
        overflowY: getComputedStyle(layerScroller).overflowY,
      } : null,
      controlCount: layerControls.length,
      clippedControls,
      fitsViewport: layerRect
        ? layerRect.left >= -1 && layerRect.top >= -1 &&
          layerRect.right <= window.innerWidth + 1 && layerRect.bottom <= window.innerHeight + 1
        : null,
      horizontallyInside: layerRect
        ? layerRect.left >= -1 && layerRect.right <= window.innerWidth + 1
        : null,
    } : null,
    tagStrip: tagsStrip ? { bounds: rect(tagsStrip), visible: true, count: tags.length, texts: tags }
      : { visible: false, count: 0, texts: [] },
    orgContext: {
      control: document.querySelectorAll('.org-context-control').length,
      switcher: Array.from(document.querySelectorAll('.org-switcher')).filter(visible).length,
      badge: Array.from(document.querySelectorAll('.org-badge')).filter(visible).length,
    },
    sidebar: {
      bounds: rect(sidebar),
      groups: Array.from(document.querySelectorAll('.app-left [data-menu-group]')).map(el => el.getAttribute('data-menu-group')),
      routes: Array.from(document.querySelectorAll('.app-left [data-menu-route]')).map(el => el.getAttribute('data-menu-route')),
    },
    form: form ? {
      bounds: rect(form),
      width: form.getBoundingClientRect().width,
      maxWidth: getComputedStyle(form).maxWidth,
      measureForm: getComputedStyle(root).getPropertyValue('--measure-form').trim(),
      measureFormControl: getComputedStyle(root).getPropertyValue('--measure-form-control').trim(),
      fieldCount: formFields.length,
      maxFieldWidth: formFieldWidths.length ? Math.max(...formFieldWidths) : null,
      fieldsOverMeasure: formFields.filter(el => {
        const r = el.getBoundingClientRect();
        return measureFormControl > 0 && r.width > measureFormControl + 1;
      }).length,
    } : null,
    token: localStorage.getItem('access_token'),
  };
}"""


def settle(page):
    page.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))")


def record_capture(page, output, report, *, revision, dist_path, kind, label, route, view, tab,
                   dialog, width, height, lang, theme, root_selector, layer_selector=None):
    page.evaluate("window.scrollTo(0, 0)")
    settle(page)
    geometry = page.evaluate(GEOMETRY_JS, {
        "rootSelector": root_selector, "layerSelector": layer_selector,
    })
    record = {
        "revision": revision,
        "head_sha": HEAD_SHA,
        "base_sha": BASE_SHA,
        "dist_path": dist_path,
        "sha": HEAD_SHA if revision == "head" else BASE_SHA,
        "kind": kind,
        "label": label,
        "route": route,
        "view": view,
        "tab": tab,
        "dialog": dialog,
        "viewport": {"width": width, "height": height},
        "locale": LOCALE_TAGS[lang],
        "lang": lang,
        "theme": theme,
        "screenshot": f"{revision}-{label}.png",
        "pageOverflowFlag": geometry["document"]["pageOverflowFlag"],
        "mainOverflow": geometry["workspace"]["mainOverflow"] if geometry["workspace"] else None,
        "assertions": {},
        **geometry,
    }
    report.append(record)
    if output:
        page.screenshot(path=str(output / record["screenshot"]), full_page=True, animations="disabled")
    return record


def mark(record, **checks):
    record["assertions"].update({key: bool(value) for key, value in checks.items()})


def validate_workspace(record, *, expect_header=True, expect_filter=False, expect_table=False,
                       expect_footer=False, rows=None, expect_form=False):
    label = record["label"]
    require(record["pageOverflowFlag"] is False,
            f"{label}: page horizontal overflow {record['document']}")
    workspace = record["workspace"]
    require(workspace is not None and workspace["mainOverflow"] <= 1,
            f"{label}: main horizontal overflow {workspace}")
    content = record["contentBounds"]
    require(content is not None and content["width"] > 0, f"{label}: missing view bounds")
    require(abs(content["left"] - workspace["contentLeft"]) <= 2 and
            abs(content["width"] - workspace["contentWidth"]) <= 2,
            f"{label}: view does not fill workspace content={content} workspace={workspace}")
    require(record["contentMaxWidth"] in (None, "", "none"),
            f"{label}: per-view max-width cap {record['contentMaxWidth']}")
    if expect_header:
        header = record["pageHeader"]
        require(header is not None and header["text"], f"{label}: missing page header")
        bounds = header["bounds"]
        require(abs(bounds["left"] - workspace["contentLeft"]) <= 2 and
                abs(bounds["width"] - workspace["contentWidth"]) <= 2,
                f"{label}: page header misaligned {bounds} vs {workspace['contentLeft']}/{workspace['contentWidth']}")
        require(header["clippedActions"] == 0, f"{label}: page header actions clipped {header}")
    if expect_filter:
        filter_bar = record["filterBar"]
        require(filter_bar is not None, f"{label}: missing filter bar")
        bounds = filter_bar["bounds"]
        require(bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: filter bar escapes workspace {bounds}")
        require(filter_bar["clippedControls"] == 0, f"{label}: filter controls clipped {filter_bar}")
        require(filter_bar["scrollWidth"] <= filter_bar["clientWidth"] + 1,
                f"{label}: filter bar internal overflow {filter_bar}")
    if expect_table:
        table = record["table"]
        require(table is not None, f"{label}: missing data table")
        bounds = table["bounds"]
        require(bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: table escapes workspace {bounds}")
        require(table["scroller"] is not None and table["scroller"]["overflowX"] == "auto",
                f"{label}: table scroller is not overflow-x auto {table['scroller']}")
        require(table["scroller"]["clientWidth"] <= workspace["contentWidth"] + 1,
                f"{label}: table scroller wider than workspace {table['scroller']}")
        require(table["elTable"] is not None and table["elTable"]["ariaBusy"] == "false",
                f"{label}: table not settled {table['elTable']}")
        if rows is not None:
            require(table["rowCount"] == rows,
                    f"{label}: row count {table['rowCount']} != {rows}")
    if expect_footer:
        footer = record["listFooter"]
        require(footer is not None, f"{label}: missing list footer")
        bounds = footer["bounds"]
        require(bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: footer escapes workspace {bounds}")
        require(footer["scrollWidth"] <= footer["clientWidth"] + 1,
                f"{label}: footer internal overflow {footer}")
    if expect_form:
        form = record["form"]
        require(form is not None, f"{label}: missing form geometry")
        measure_form = float(form["measureForm"].replace("px", "") or 0)
        measure_control = float(form["measureFormControl"].replace("px", "") or 0)
        require(form["maxWidth"] == form["measureForm"],
                f"{label}: form max-width {form['maxWidth']} != {form['measureForm']}")
        require(form["width"] <= min(measure_form, workspace["contentWidth"]) + 2,
                f"{label}: form exceeds bounded measure {form['width']}")
        require(form["fieldCount"] > 0, f"{label}: no form controls measured")
        require(form["maxFieldWidth"] <= min(measure_control, workspace["contentWidth"]) + 2,
                f"{label}: form control exceeds bounded measure {form['maxFieldWidth']}")
        require(form["fieldsOverMeasure"] == 0,
                f"{label}: form control exceeds shared token")
    mark(record, noPageOverflow=True, workspaceFill=True, headerAligned=expect_header,
         tableScroller=expect_table, boundedForm=expect_form)
    return record


def validate_simple(record, *, root_selector=None):
    label = record["label"]
    require(record["pageOverflowFlag"] is False,
            f"{label}: page horizontal overflow {record['document']}")
    content = record["contentBounds"]
    require(content is not None and content["width"] > 0, f"{label}: missing content bounds")
    require(content["left"] >= -1 and content["right"] <= record["viewport"]["width"] + 1,
            f"{label}: content escapes viewport {content}")
    workspace = record["workspace"]
    if workspace is not None:
        require(workspace["mainOverflow"] <= 1, f"{label}: main horizontal overflow {workspace}")
    mark(record, noPageOverflow=True, contentInsideViewport=True)


def validate_layer(record, *, title, max_width):
    label = record["label"]
    layer = record["layer"]
    require(layer is not None, f"{label}: dialog/drawer layer not rendered")
    require(layer["title"] == title,
            f"{label}: layer title {layer['title']!r} != {title!r}")
    bounds = layer["bounds"]
    require(layer["horizontallyInside"] and bounds["left"] >= -1 and bounds["top"] >= -1,
            f"{label}: layer clipped by viewport {bounds}")
    require(bounds["width"] <= min(max_width, record["viewport"]["width"]) + 2,
            f"{label}: layer width {bounds['width']} is not bounded")
    body = layer["body"]
    require(body is not None and body["scrollWidth"] <= body["clientWidth"] + 1,
            f"{label}: layer body horizontal overflow {body}")
    require(not layer["clippedControls"], f"{label}: clipped layer controls {layer['clippedControls']}")
    if body["scrollHeight"] > body["clientHeight"] + 1:
        require(body["overflowY"] in ("auto", "scroll"),
                f"{label}: vertically overflowing layer body is not scrollable {body}")
    if not layer["fitsViewport"]:
        scroller = layer["scroller"]
        require(scroller is not None and scroller["scrollHeight"] > scroller["clientHeight"] + 1 and
                scroller["overflowY"] in ("auto", "scroll"),
                f"{label}: tall layer is not reachable through a scrollable overlay {layer['scroller']}")
    mark(record, layerBounded=True, controlsUnclipped=True, layerReachable=True)
    return record


def assert_localized_ui(page, lang, label):
    if lang == "en":
        return
    visible = " ".join(page.locator("body").inner_text().split())
    leaked = []
    for key in ENGLISH_UI_KEYS:
        english = t("en", key)
        localized = t(lang, key)
        if not english or english == localized or len(english.split()) < 2:
            continue
        if re.search(r"(?<!\w)" + re.escape(english) + r"(?!\w)", visible):
            leaked.append((key, english))
    require(not leaked, f"{label}: English UI text leaked in {lang}: {leaked}")
    for key in ENGLISH_BUTTON_KEYS:
        english = t("en", key)
        if english == t(lang, key):
            continue
        require(page.get_by_role("button", name=english, exact=True).count() == 0,
                f"{label}: English button label {english!r} leaked in {lang}")
    raw_keys = sorted(set(re.findall(r"\bOrg[A-Z][A-Za-z]+\b", visible)))
    require(not raw_keys, f"{label}: untranslated i18n keys visible in {lang}: {raw_keys}")


def exercise_table_scroll(page, root_selector, record):
    table = record["table"]
    if not table or not table["scroller"] or table["scroller"]["scrollWidth"] <= table["scroller"]["clientWidth"] + 1:
        mark(record, tableInternalScroll="not-needed")
        return
    result = page.evaluate("""rootSelector => {
      const root = Array.from(document.querySelectorAll(rootSelector)).find(el => el.getClientRects().length);
      const scroller = root ? root.querySelector('.data-table__scroller') : null;
      if (!scroller) return null;
      const before = scroller.scrollLeft;
      const windowBefore = window.scrollX;
      scroller.scrollLeft = 80;
      const moved = scroller.scrollLeft;
      scroller.scrollLeft = before;
      return { moved, windowBefore, windowAfter: window.scrollX };
    }""", root_selector)
    require(result is not None and result["moved"] > 0 and
            result["windowBefore"] == result["windowAfter"],
            f"{record['label']}: table scroll is not contained in the data region {result}")
    mark(record, tableInternalScroll=True)


# --- org fixture state and context helpers -----------------------------------


def org_state(actor="org_admin", **kwargs):
    state = OrgMockAPI(actor, **kwargs)
    rich_files = [
        ["report.pdf", 2048], ["scan.png", 512], ["notes.txt", 1024],
        ["archive.zip", 65536], ["scan-2.png", 4096],
    ]
    state.audit_files[0]["info"] = json.dumps({"files": rich_files})
    return state


def global_state():
    state = OrgMockAPI("flag_off_admin")
    users = [
        {"id": 1, "username": "global.admin", "email": "admin@example.test",
         "nickname": "Global Admin", "role": "admin", "status": 1, "group_id": 1,
         "created_at": "2026-01-02T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z",
         "remark": "Primary administrator"},
        {"id": 2, "username": "operator", "email": "operator@example.test",
         "nickname": "Operator", "role": "operator", "status": 1, "group_id": 0,
         "created_at": "2026-01-03T09:00:00Z", "updated_at": "2026-01-09T09:00:00Z",
         "remark": "Operations account"},
        {"id": 3, "username": "auditor", "email": "auditor@example.test",
         "nickname": "Auditor", "role": "auditor", "status": 2, "group_id": 2,
         "created_at": "2026-01-04T09:00:00Z", "updated_at": "2026-01-08T09:00:00Z",
         "remark": "Read-only audit account"},
    ]
    groups = [{"id": 1, "name": "Engineering"}, {"id": 2, "name": "Operations"}]
    license_data = org_license_fixture("valid")
    license_data.update({
        "scope_type": "self_hosted",
        "scope_identifier": "visual-fixture",
        "license_id": "VISUAL-LICENSE-001",
        "issued_at": ORG_LICENSE_NOW - 30 * 86400,
        "not_before": ORG_LICENSE_NOW - 30 * 86400,
        "policy_version": "1",
        "source": "offline_file",
        "artifact_hash": "visual-artifact-hash",
        "imported_at": ORG_LICENSE_NOW - 5 * 86400,
        "last_seen_at": ORG_LICENSE_NOW,
        "public_keys_configured": 1,
        "relay_caps": {
            "free_channels": 2, "free_bandwidth_mbps": 10, "pro_bandwidth_mbps": 100,
        },
    })
    state.override.update({
        "dashboard/stats": {
            "snapshot_at": 1000, "presence_window_seconds": 60,
            "total_users": 3, "total_peers": 12, "online_peers": 3,
            "offline_peers": 7, "unknown_peers": 2, "total_groups": 2,
            "recent_logins": 2, "total_logins": 5,
        },
        "user/list": {"list": users, "total": len(users), "page": 1, "page_size": 10},
        "group/list": {"list": groups, "total": len(groups), "page": 1, "page_size": 1000},
        "device_group/list": {"list": copy.deepcopy(RICH_DEVICE_GROUPS), "total": 2,
                              "page": 1, "page_size": 1000},
        "peer/list": rich_peer_fixture(),
        "login_log/list": {"list": copy.deepcopy(RICH_LOGIN_LOGS), "total": len(RICH_LOGIN_LOGS),
                           "page": 1, "page_size": 10},
        "audit_conn/list": {"list": org_audit_conns_fixture(), "total": 2,
                            "page": 1, "page_size": 10},
        "audit_file/list": {"list": org_audit_files_fixture(), "total": 2,
                            "page": 1, "page_size": 10},
        "license/status": license_data,
        "config/product_settings": visual_settings(),
        "config/all": {"id_server": "id.example.net:21116", "key": "deskforge-visual-public-key"},
        "config/app": {"web_client": 1, "show_swagger": 1},
        "config/admin": {"title": "DeskForge"},
        "config/server": {},
    })
    return state


@contextmanager
def browser_page(browser, state, width, height, lang, theme, *, token=ORG_TEST_TOKEN, extra_init=""):
    context = browser.new_context(
        locale=LOCALE_TAGS[lang], viewport={"width": width, "height": height},
        color_scheme=theme, timezone_id="UTC",
    )
    context.set_default_timeout(DEFAULT_TIMEOUT)
    context.route("**/api/admin/**", state)
    script = (
        f"localStorage.setItem('lang', {json.dumps(lang)});"
        f"localStorage.setItem('theme-mode', {json.dumps(theme)});"
        "localStorage.setItem('display-timezone', 'UTC');"
    )
    if token:
        script += f"localStorage.setItem('access_token', {json.dumps(token)});"
    script += extra_init
    context.add_init_script(script)
    page = context.new_page()
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    try:
        yield page, errors
    finally:
        context.close()


def prefix_for(revision):
    return BASE + ("/base/admin/" if revision == "base" else "/admin/")


def hash_route(page):
    raw = page.evaluate("() => location.hash.replace(/^#/, '')")
    parts = urlsplit(raw)
    query = {key: values[-1] for key, values in parse_qs(parts.query, keep_blank_values=True).items()}
    return parts.path, query, raw


def goto(page, route, revision="head"):
    page.goto(prefix_for(revision) + "#" + route, wait_until="domcontentloaded")


def spa(page, route):
    page.evaluate("route => { location.hash = '#' + route }", route)


def wait_path(page, path, query=None):
    page.wait_for_function("""({ path, query }) => {
      const raw = location.hash.replace(/^#/, '');
      const url = new URL(raw, 'http://local');
      if (url.pathname !== path) return false;
      return Object.entries(query || {}).every(([key, value]) => url.searchParams.get(key) === String(value));
    }""", arg={"path": path, "query": query or {}})


def table_rows(scope):
    return scope.locator(".el-table__body-wrapper tbody tr")


def row_with(scope, text):
    row = table_rows(scope).filter(has_text=text).first
    expect(row).to_be_visible()
    return row


def form_item(scope, label):
    items = scope.locator(".el-form-item")
    for index in range(items.count()):
        item = items.nth(index)
        label_locator = item.locator(".el-form-item__label").first
        if label_locator.count() == 0:
            continue
        if " ".join(label_locator.inner_text().split()) == label:
            return item
    raise AssertionError(f"form item {label!r} not found")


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


def visible_dialog(page, title):
    dialog = page.locator(".el-dialog.app-dialog:visible")
    expect(dialog).to_be_visible()
    expect(dialog.locator(".el-dialog__title")).to_have_text(title)
    wait_dialog_settled(dialog)
    return dialog


def close_dialog(page, dialog):
    dialog.locator(".app-dialog__footer .el-button").first.click()
    expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)


# --- org readiness and checks -----------------------------------------------


def wait_home(page, lang):
    home = page.locator(".org-home")
    expect(home).to_be_visible()
    expect(home.locator(".page-header h1")).to_have_text("Acme Health")
    expect(home).to_have_attribute("aria-busy", "false")
    expect(home.locator(".org-stat-value")).to_have_count(6)
    expect(home.locator(".org-stat-value").last).to_have_text("3")
    expect(home).to_contain_text(t(lang, "LicenseStateValid"))
    return home


def wait_users(page, lang):
    users = page.locator(".org-users")
    expect(users).to_be_visible()
    expect(users.locator(".page-header h1")).to_have_text(t(lang, "OrgUsers"))
    expect(users).to_have_attribute("aria-busy", "false")
    expect(table_rows(users)).to_have_count(5)
    expect(users.locator(".el-table")).to_have_attribute("aria-busy", "false")
    expect(users).to_contain_text("alice")
    expect(users).to_contain_text("Clinical Ops")
    return users


def wait_user_form(page, lang, title_key, *, editing=False):
    form_page = page.locator(".org-user-form-page")
    expect(form_page).to_be_visible()
    expect(form_page.locator(".page-header h1")).to_have_text(t(lang, title_key))
    expect(form_page).to_have_attribute("aria-busy", "false")
    form = form_page.locator(".org-user-form")
    expect(form).to_be_visible()
    expect(form_item(form, t(lang, "Username")).locator("input")).to_be_visible()
    if editing:
        expect(form_item(form, t(lang, "Nickname")).locator("input")).to_have_value("Alice")
        expect(form_item(form, t(lang, "Group"))).to_contain_text("Clinical Ops")
    else:
        expect(form_item(form, t(lang, "Group"))).to_contain_text(t(lang, "OrgUserGroupDefault"))
    return form


def wait_license(page, lang):
    view = page.locator(".org-license")
    expect(view).to_be_visible()
    expect(view.locator(".page-header h1")).to_have_text(t(lang, "OrgLicense"))
    expect(view).to_have_attribute("aria-busy", "false")
    expect(view.locator(".org-quota-table")).to_be_visible()
    expect(view.locator(".org-quota-table tbody tr")).to_have_count(4)
    expect(view).to_contain_text(t(lang, "LicenseStateValid"))
    expect(view.locator(".org-quota-table")).to_contain_text(t(lang, "LicenseQuotaUsers"))
    return view


TAB_EXPECTED_TEXT = {
    "login": ("webadmin", "#999"),
    "connections": ("peer-a", "clinic-laptop-01"),
    "files": ("report.pdf", "scan.png", "2.00KB"),
    "server": ("global.admin", "future_action", "future_result", "reason=ok count=1"),
}


def wait_audit_tab(page, lang, tab):
    audit = page.locator(".org-audit")
    expect(audit).to_be_visible()
    expect(audit.locator(".page-header h1")).to_have_text(t(lang, "OrgAudit"))
    expect(audit).to_have_attribute("aria-busy", "false")
    tab_key = next(key for name, key, _ in AUDIT_TABS if name == tab)
    expect(audit.get_by_role("tab", name=t(lang, tab_key), exact=True)).to_have_attribute(
        "aria-selected", "true")
    pane = audit.locator(".el-tab-pane:visible")
    expected_rows = next(count for name, _, count in AUDIT_TABS if name == tab)
    expect(table_rows(pane)).to_have_count(expected_rows)
    expect(pane.locator(".el-table")).to_have_attribute("aria-busy", "false")
    for snippet in TAB_EXPECTED_TEXT[tab]:
        expect(pane).to_contain_text(snippet)
    if tab == "login":
        expect(pane).to_contain_text("alice")
    if tab == "connections":
        expect(pane).to_contain_text(t(lang, "Common"))
        expect(pane).to_contain_text(t(lang, "File"))
    if tab == "files":
        expect(pane).to_contain_text(t(lang, "ToRemote"))
        expect(pane).to_contain_text(t(lang, "ToLocal"))
        expect(pane.locator(".org-audit__more-files")).to_be_visible()
    if tab == "server":
        expect(pane).to_contain_text(t(lang, "OrgAuditActionPeerDelete"))
        expect(pane).to_contain_text(t(lang, "OrgAuditResultSuccess"))
        expect(pane).to_contain_text(t(lang, "OrgAuditOperatorSystem"))
    return audit


def assert_audit_chrome(page, lang, label):
    audit = page.locator(".org-audit")
    expect(audit.locator("[role='tablist']")).to_have_attribute(
        "aria-label", t(lang, "OrgAuditTabsLabel"))
    expect(audit.get_by_role("tab")).to_have_text([t(lang, key) for _, key, _ in AUDIT_TABS])
    require(audit.locator("input[type='checkbox']").count() == 0,
            f"{label}: audit rendered selection checkboxes")
    require(audit.locator(".actions-toolbar").count() == 0,
            f"{label}: audit rendered bulk toolbar")


def wait_devices(page, lang):
    devices = page.locator(".org-devices")
    expect(devices).to_be_visible()
    expect(devices.locator(".page-header h1")).to_have_text(t(lang, "OrgDevices"))
    expect(devices).to_have_attribute("aria-busy", "false")
    expect(table_rows(devices)).to_have_count(3)
    expect(devices.locator(".el-table")).to_have_attribute("aria-busy", "false")
    expect(devices).to_contain_text("clinic-laptop-01")
    expect(devices).to_contain_text("Field Laptops")
    expect(devices).to_contain_text("#999")
    expect(devices.locator(".org-devices__snapshot")).to_contain_text("2026")
    return devices


def wait_device_groups(page, lang):
    groups = page.locator(".org-device-groups")
    expect(groups).to_be_visible()
    expect(groups.locator(".page-header h1")).to_have_text(t(lang, "OrgDeviceGroups"))
    expect(groups).to_have_attribute("aria-busy", "false")
    expect(table_rows(groups)).to_have_count(3)
    expect(groups.locator(".el-table")).to_have_attribute("aria-busy", "false")
    expect(groups).to_contain_text("Field Laptops")
    return groups


def audit_state_for_tab(tab):
    return {
        "login": ("/org/audit?tab=login", 2),
        "connections": ("/org/audit?tab=connections", 2),
        "files": ("/org/audit?tab=files", 2),
        "server": ("/org/audit?tab=server", 5),
    }[tab]


def run_dialog_matrix(page, output, report, *, width, height, lang, theme, base_label):
    revision, dist = "head", HEAD_DIST

    def begin(dialog_key, root_selector, layer_selector, title, max_width, route, view, tab=None):
        record = record_capture(
            page, output, report, revision=revision, dist_path=dist, kind="dialog",
            label=f"{base_label}-dialog-{dialog_key}", route=route, view=view, tab=tab,
            dialog=dialog_key, width=width, height=height, lang=lang, theme=theme,
            root_selector=root_selector, layer_selector=layer_selector,
        )
        validate_workspace(record, expect_header=True,
                           expect_table=view in LIST_VIEWS,
                           expect_filter=view in LIST_VIEWS,
                           expect_footer=view in LIST_VIEWS,
                           rows=(3 if view == "device-groups" else 5 if view == "users" else 2 if view == "audit" else None))
        validate_layer(record, title=title, max_width=max_width)
        assert_localized_ui(page, lang, record["label"])
        return record

    spa(page, "/org/device-groups")
    wait_device_groups(page, lang)
    groups = page.locator(".org-device-groups")
    groups.locator(".page-header").get_by_role("button", name=t(lang, "Create"), exact=True).click()
    dialog = visible_dialog(page, t(lang, "OrgDeviceGroupCreateTitle"))
    begin("device-group-create", ".org-device-groups", ".el-dialog.app-dialog",
          t(lang, "OrgDeviceGroupCreateTitle"), 600, "/org/device-groups", "device-groups")
    expect(form_item(dialog, t(lang, "Name")).locator("input")).to_be_visible()
    close_dialog(page, dialog)

    click_row_action(page, row_with(groups, "Field Laptops"), t(lang, "Delete"))
    dialog = visible_dialog(page, t(lang, "OrgDeviceGroupDeleteTitle"))
    begin("device-group-delete", ".org-device-groups", ".el-dialog.app-dialog",
          t(lang, "OrgDeviceGroupDeleteTitle"), 600, "/org/device-groups", "device-groups")
    expect(dialog).to_contain_text(t(lang, "OrgDeviceGroupDeleteConfirm", {"name": "Field Laptops"}))
    close_dialog(page, dialog)

    spa(page, "/org/users")
    wait_users(page, lang)
    users = page.locator(".org-users")
    click_row_action(page, row_with(users, "carol"), t(lang, "Delete"))
    dialog = visible_dialog(page, t(lang, "OrgUserDeleteTitle"))
    begin("user-delete-default", ".org-users", ".el-dialog.app-dialog",
          t(lang, "OrgUserDeleteTitle"), 600, "/org/users", "users")
    radios = dialog.locator(".el-radio")
    expect(radios).to_have_count(2)
    expect(dialog.get_by_role("radio", name=t(lang, "OrgUserDeleteDisable"))).to_be_checked()
    dialog.locator(".el-radio").filter(has_text=t(lang, "OrgUserDeletePermanent")).click()
    expect(dialog.get_by_role("radio", name=t(lang, "OrgUserDeletePermanent"))).to_be_checked()
    expect(dialog).to_have_class(re.compile(r"app-dialog--danger"))
    begin("user-delete-permanent", ".org-users", ".el-dialog.app-dialog",
          t(lang, "OrgUserDeleteTitle"), 600, "/org/users", "users")
    close_dialog(page, dialog)

    click_row_action(page, row_with(users, "alice"), t(lang, "ResetPassword"))
    dialog = visible_dialog(page, t(lang, "ResetPassword"))
    begin("user-reset-password", ".org-users", ".el-dialog.app-dialog",
          t(lang, "ResetPassword"), 600, "/org/users", "users")
    expect(form_item(dialog, t(lang, "Password")).locator("input")).to_be_visible()
    close_dialog(page, dialog)

    spa(page, "/org/devices")
    wait_devices(page, lang)
    devices = page.locator(".org-devices")
    click_row_action(page, row_with(devices, "clinic-laptop-01"), t(lang, "Assign"))
    dialog = visible_dialog(page, t(lang, "PeerAssignTitle"))
    begin("device-assign", ".org-devices", ".el-dialog.app-dialog",
          t(lang, "PeerAssignTitle"), 640, "/org/devices", "devices")
    expect(form_item(dialog, t(lang, "PeerAssignUser"))).to_be_visible()
    close_dialog(page, dialog)

    click_row_action(page, row_with(devices, "clinic-laptop-01"), t(lang, "OrgDeviceDetails"))
    drawer = page.locator(".el-drawer:visible")
    expect(drawer).to_be_visible()
    expect(drawer.locator(".el-drawer__title")).to_have_text(t(lang, "OrgDeviceDetailTitle"))
    wait_dialog_settled(drawer)
    expect(drawer.locator(".org-device-detail__list")).to_be_visible()
    begin("device-detail-drawer", ".org-devices", ".el-drawer",
          t(lang, "OrgDeviceDetailTitle"), 600, "/org/devices", "devices")
    drawer.locator(".app-drawer__footer .el-button").click()
    expect(page.locator(".el-drawer:visible")).to_have_count(0)

    spa(page, "/org/audit?tab=files")
    wait_audit_tab(page, lang, "files")
    audit = page.locator(".org-audit")
    audit.locator(".org-audit__more-files").click()
    dialog = visible_dialog(page, t(lang, "File"))
    begin("audit-file-detail", ".org-audit", ".el-dialog.app-dialog",
          t(lang, "File"), 600, "/org/audit?tab=files", "audit", tab="files")
    expect(dialog.locator(".org-audit__file-dialog-list .org-audit__file-item")).to_have_count(5)
    expect(dialog).to_contain_text("report.pdf")
    expect(dialog).to_contain_text("archive.zip")
    dialog.locator(".org-audit__file-dialog-close").click()
    expect(page.locator(".el-dialog.app-dialog:visible")).to_have_count(0)


def check_org_context(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state("org_admin")
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        goto(page, "/org")
        wait_home(page, lang)
        home = page.locator(".org-home")
        if width > 768:
            expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_contain_text(
                t(lang, "Organization"))
            expect(page.locator(".app-left [data-menu-route='OrgHome']")).to_be_visible()
            expect(page.locator(".org-switcher")).to_have_count(0)
            expect(page.locator(".org-badge")).to_contain_text("Acme Health")
        require(page.evaluate("document.documentElement.lang") == lang,
                f"{suffix}: html lang {page.evaluate('document.documentElement.lang')!r} != {lang!r}")
        assert_localized_ui(page, lang, f"{suffix}-home")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-home", route="/org", view="home", tab=None, dialog=None,
            width=width, height=height, lang=lang, theme=theme, root_selector=".org-home",
        )
        validate_workspace(record, expect_header=True)
        expect(home.locator(".org-stat-value")).to_have_text(["5", "4", "1", "3", "3", "3"])

        spa(page, "/org/users")
        users = wait_users(page, lang)
        assert_localized_ui(page, lang, f"{suffix}-users")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-users", route="/org/users", view="users", tab=None, dialog=None,
            width=width, height=height, lang=lang, theme=theme, root_selector=".org-users",
        )
        validate_workspace(record, expect_filter=True, expect_table=True, rows=5, expect_footer=True)
        exercise_table_scroll(page, ".org-users", record)
        require(users.locator(".el-alert--error").count() == 0, f"{suffix}: users error alert")

        spa(page, "/org/users/add")
        form = wait_user_form(page, lang, "OrgUserAdd")
        assert_localized_ui(page, lang, f"{suffix}-user-add")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-user-add", route="/org/users/add", view="user-add", tab=None, dialog=None,
            width=width, height=height, lang=lang, theme=theme, root_selector=".org-user-form-page",
        )
        validate_workspace(record, expect_header=True, expect_form=True)
        expect(form.locator(".org-user-form__footer").get_by_role(
            "button", name=t(lang, "Save"), exact=True)).to_be_visible()

        spa(page, "/org/users/edit/102")
        form = wait_user_form(page, lang, "OrgUserEdit", editing=True)
        assert_localized_ui(page, lang, f"{suffix}-user-edit")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-user-edit", route="/org/users/edit/102", view="user-edit", tab=None,
            dialog=None, width=width, height=height, lang=lang, theme=theme,
            root_selector=".org-user-form-page",
        )
        validate_workspace(record, expect_header=True, expect_form=True)
        expect(form_item(form, t(lang, "OrgUserRoleColumn"))).to_contain_text(
            t(lang, "OrgRoleMember"))

        spa(page, "/org/license")
        license_view = wait_license(page, lang)
        assert_localized_ui(page, lang, f"{suffix}-license")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-license", route="/org/license", view="license", tab=None, dialog=None,
            width=width, height=height, lang=lang, theme=theme, root_selector=".org-license",
        )
        validate_workspace(record, expect_header=True)
        require(license_view.locator("input, select, textarea").count() == 0,
                f"{suffix}: license rendered editable controls")

        spa(page, "/org/audit?tab=login")
        audit = wait_audit_tab(page, lang, "login")
        assert_audit_chrome(page, lang, suffix)
        path, query, _ = hash_route(page)
        require(path == "/org/audit" and query.get("tab") == "login" and "org_id" not in query,
                f"{suffix}: audit login URL changed {path} {query}")
        for tab, tab_key, _ in AUDIT_TABS:
            if tab != "login":
                audit.get_by_role("tab", name=t(lang, tab_key), exact=True).click()
                wait_audit_tab(page, lang, tab)
                path, query, _ = hash_route(page)
                require(path == "/org/audit" and query.get("tab") == tab and "org_id" not in query,
                        f"{suffix}: audit {tab} URL changed {path} {query}")
            assert_localized_ui(page, lang, f"{suffix}-audit-{tab}")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
                label=f"{suffix}-audit-{tab}", route=f"/org/audit?tab={tab}", view="audit",
                tab=tab, dialog=None, width=width, height=height, lang=lang, theme=theme,
                root_selector=".org-audit",
            )
            validate_workspace(record, expect_filter=True, expect_table=True,
                               rows=next(count for name, _, count in AUDIT_TABS if name == tab),
                               expect_footer=True)
            exercise_table_scroll(page, f".org-audit .el-tab-pane:visible", record)

        spa(page, "/org/devices")
        devices = wait_devices(page, lang)
        assert_localized_ui(page, lang, f"{suffix}-devices")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-devices", route="/org/devices", view="devices", tab=None, dialog=None,
            width=width, height=height, lang=lang, theme=theme, root_selector=".org-devices",
        )
        validate_workspace(record, expect_filter=True, expect_table=True, rows=3, expect_footer=True)
        exercise_table_scroll(page, ".org-devices", record)
        require(devices.locator(".el-alert--error").count() == 0, f"{suffix}: devices error alert")

        spa(page, "/org/device-groups")
        groups = wait_device_groups(page, lang)
        assert_localized_ui(page, lang, f"{suffix}-device-groups")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="org",
            label=f"{suffix}-device-groups", route="/org/device-groups", view="device-groups",
            tab=None, dialog=None, width=width, height=height, lang=lang, theme=theme,
            root_selector=".org-device-groups",
        )
        validate_workspace(record, expect_filter=True, expect_table=True, rows=3, expect_footer=True)
        exercise_table_scroll(page, ".org-device-groups", record)
        require(groups.locator(".el-alert--error").count() == 0, f"{suffix}: device groups error alert")

        if (width, height, lang, theme) in DIALOG_MATRIX:
            run_dialog_matrix(page, output, report, width=width, height=height,
                              lang=lang, theme=theme, base_label=suffix)
        require(not errors, f"org {suffix}: pageerror {errors}")
        print(f"PASS org visual {suffix} (views, audit tabs, dialogs={((width, height, lang, theme) in DIALOG_MATRIX)})", flush=True)


# --- global consumer base/head comparison -----------------------------------


def global_ready(page, spec, lang):
    key = spec["key"]
    root = page.locator(spec["root"]).first
    if key == "dashboard":
        expect(root).to_be_visible()
        expect(root.locator(".kpi-tile")).to_have_count(6)
        page.wait_for_function("""() => {
          const value = document.querySelector('.dashboard .kpi-value');
          return value && value.textContent.includes('/') && !value.textContent.includes('—');
        }""")
    elif key == "admin-users":
        expect(root.locator(".page-header h1")).to_have_text(t(lang, spec["title"]))
        expect(root.locator(".el-table")).to_have_attribute("aria-busy", "false")
        expect(table_rows(root)).to_have_count(3)
        expect(root).to_contain_text("global.admin")
    elif key == "admin-devices":
        expect(root.locator(".page-header h1")).to_have_text(t(lang, spec["title"]))
        expect(root.locator(".el-table")).to_have_attribute("aria-busy", "false")
        expect(table_rows(root)).to_have_count(8)
        expect(root).to_contain_text("DESKTOP-LONG-HOSTNAME")
    elif key == "server-license":
        expect(root.locator(".page-header h1")).to_have_text(t(lang, spec["title"]))
        expect(root).to_have_attribute("aria-busy", "false")
        expect(root.locator(".page-section").first).to_be_visible()
        expect(root).to_contain_text(t(lang, "LicenseStateValid"))
    elif key in ("login-logs", "connections", "file-transfers"):
        expect(root.locator(".page-header h1")).to_have_text(t(lang, spec["title"]))
        expect(root.locator(".el-table")).to_have_attribute("aria-busy", "false")
        expect(table_rows(root)).to_have_count(2)
        if key == "login-logs":
            expect(root).to_contain_text("webadmin")
        elif key == "connections":
            expect(root).to_contain_text("peer-a")
        else:
            expect(root).to_contain_text("report.pdf")
    elif key == "server-config":
        expect(root.locator(".page-header h1")).to_have_text(t(lang, spec["title"]))
        expect(root.locator(".product-settings .setting-row")).to_have_count(
            len(visual_settings()["settings"]))


def validate_global_record(record, spec, revision):
    label = record["label"]
    require(record["pageOverflowFlag"] is False, f"{label}: page horizontal overflow {record['document']}")
    workspace = record["workspace"]
    require(workspace is not None and workspace["mainOverflow"] <= 1,
            f"{label}: main horizontal overflow {workspace}")
    content = record["contentBounds"]
    require(content is not None and content["width"] > 0, f"{label}: missing global view bounds")
    require(abs(content["left"] - workspace["contentLeft"]) <= 2 and
            abs(content["width"] - workspace["contentWidth"]) <= 2,
            f"{label}: view does not fill workspace content={content} workspace={workspace}")
    if record["pageHeader"] is not None:
        bounds = record["pageHeader"]["bounds"]
        require(bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: global page header escapes workspace {bounds}")
    context = record["orgContext"]
    require(context["control"] == 0 and context["switcher"] == 0 and context["badge"] == 0,
            f"{label}: flag-off rendered organization header controls {context}")
    require("MenuOrganization" not in record["sidebar"]["groups"] and
            "OrgHome" not in record["sidebar"]["routes"],
            f"{label}: flag-off rendered organization menu {record['sidebar']}")
    if revision == "head":
        require(record["tagStrip"]["visible"] and record["tagStrip"]["count"] >= 1 and
                record["tagStrip"]["bounds"]["width"] > 0,
                f"{label}: head tag strip missing {record['tagStrip']}")
    else:
        require(not record["tagStrip"]["visible"] and record["tagStrip"]["count"] == 0,
                f"{label}: base unexpectedly rendered tag strip {record['tagStrip']}")
    mark(record, noPageOverflow=True, workspaceFill=True, flagOffNoOrgControls=True,
         tagStripPresent=record["tagStrip"]["visible"])


def run_global_revision(browser, revision, output, report):
    prefix = prefix_for(revision)
    dist = HEAD_DIST if revision == "head" else BASE_DIST
    for width, height, lang, theme in GLOBAL_CONTEXTS:
        suffix = f"{width}x{height}-{lang}-{theme}"
        state = global_state()
        # One context per matrix cell, a fresh page per view for deterministic one-tag head captures.
        context = browser.new_context(
            locale=LOCALE_TAGS[lang], viewport={"width": width, "height": height},
            color_scheme=theme, timezone_id="UTC",
        )
        context.set_default_timeout(DEFAULT_TIMEOUT)
        context.route("**/api/admin/**", state)
        context.add_init_script(
            f"localStorage.setItem('lang', {json.dumps(lang)});"
            f"localStorage.setItem('theme-mode', {json.dumps(theme)});"
            "localStorage.setItem('display-timezone', 'UTC');"
            f"localStorage.setItem('access_token', {json.dumps(ORG_TEST_TOKEN)});")
        try:
            for spec in GLOBAL_VIEWS:
                page = context.new_page()
                errors = []
                page.on("pageerror", lambda error: errors.append(str(error)))
                try:
                    page.goto(prefix + "#" + spec["route"], wait_until="domcontentloaded")
                    global_ready(page, spec, lang)
                    if revision == "head":
                        expect(page.locator(".header-tags")).to_be_visible()
                        expect(page.locator(".header-tags .tag")).to_have_count(1)
                        expect(page.locator(".header-tags .tag").first).to_contain_text(
                            t(lang, spec["title"]))
                    if lang in ("ru", "zh-CN") and revision == "head":
                        assert_localized_ui(page, lang, f"global-{suffix}-{spec['key']}")
                    record = record_capture(
                        page, output, report, revision=revision, dist_path=dist,
                        kind="global", label=f"{suffix}-{spec['key']}", route=spec["route"],
                        view=spec["key"], tab=None, dialog=None, width=width, height=height,
                        lang=lang, theme=theme, root_selector=spec["root"],
                    )
                    validate_global_record(record, spec, revision)
                    require(not errors, f"global {revision} {suffix} {spec['key']}: pageerror {errors}")
                finally:
                    page.close()
        finally:
            context.close()
        print(f"PASS global consumer {revision} {suffix} ({len(GLOBAL_VIEWS)} views)", flush=True)


def compare_global_records(report, comparisons):
    index = {}
    for record in report:
        if record["kind"] != "global":
            continue
        key = (record["label"], record["revision"])
        index[key] = record
    labels = sorted({label for label, _ in index if (label, "head") in index and (label, "base") in index})
    horizontal = [
        ("content", lambda r: r["contentBounds"]),
        ("pageHeader", lambda r: r["pageHeader"]["bounds"] if r["pageHeader"] else None),
        ("filterBar", lambda r: r["filterBar"]["bounds"] if r["filterBar"] else None),
        ("table", lambda r: r["table"]["bounds"] if r["table"] else None),
        ("listFooter", lambda r: r["listFooter"]["bounds"] if r["listFooter"] else None),
        ("workspace", lambda r: {"left": r["workspace"]["contentLeft"], "width": r["workspace"]["contentWidth"]}),
        ("sidebar", lambda r: r["sidebar"]["bounds"]),
    ]
    for label in labels:
        base = index[(label, "base")]
        head = index[(label, "head")]
        deltas = {}
        for name, getter in horizontal:
            left = getter(base)
            right = getter(head)
            if left is None or right is None:
                require((left is None) == (right is None),
                        f"{label}: {name} presence differs base={left} head={right}")
                continue
            dx = right["left"] - left["left"]
            dw = right["width"] - left["width"]
            deltas[name] = {"left": round(dx, 2), "width": round(dw, 2)}
            require(abs(dx) <= 2 and abs(dw) <= 2,
                    f"{label}: non-intentional {name} geometry shift base={left} head={right}")
        for name in ("pageOverflowFlag",):
            require(base["pageOverflowFlag"] == head["pageOverflowFlag"],
                    f"{label}: page overflow flag differs")
        tag_height = head["tagStrip"]["bounds"]["height"] if head["tagStrip"]["visible"] else 0
        top_delta = head["workspace"]["bounds"]["top"] - base["workspace"]["bounds"]["top"]
        require(abs(top_delta - tag_height) <= 2,
                f"{label}: main top delta {top_delta} != tag strip height {tag_height}")
        require(base["sidebar"]["groups"] == head["sidebar"]["groups"] and
                base["sidebar"]["routes"] == head["sidebar"]["routes"],
                f"{label}: flag-off menu routes changed base={base['sidebar']} head={head['sidebar']}")
        comparisons.append({
            "label": label,
            "route": head["route"],
            "width": head["viewport"]["width"],
            "lang": head["lang"],
            "theme": head["theme"],
            "horizontalDeltas": deltas,
            "mainTopDelta": round(top_delta, 2),
            "headTagStripHeight": round(tag_height, 2),
            "tagStripIntentionalDifference": True,
            "menuRoutesEqual": True,
            "tagStripBase": base["tagStrip"],
            "tagStripHead": head["tagStrip"],
        })


# --- scenario evidence --------------------------------------------------------


def login_card(page):
    card = page.locator(".login-card")
    expect(card).to_be_visible()
    return card


def submit_password_login(page, username):
    card = login_card(page)
    card.locator('input[autocomplete="username"]').fill(username)
    card.locator('input[autocomplete="current-password"]').fill("fixture-password")
    card.locator('button[type="submit"]').click()


def run_auth_scenarios(browser, output, report, scenarios):
    suffix = "1280x800-en-light"
    state = global_state()
    state.set_actor("global_admin")
    with browser_page(browser, state, 1280, 800, "en", "light", token=None) as (page, errors):
        goto(page, "/org/users?org_id=2")
        wait_path(page, "/login")
        _, query, _ = hash_route(page)
        require(query.get("redirect") == "/org/users?org_id=2",
                f"login deep link lost query: {query}")
        login_card(page)
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label=f"scenario-login-deeplink-{suffix}", route="/login", view="login",
            tab=None, dialog=None, width=1280, height=800, lang="en", theme="light",
            root_selector=".login-card",
        )
        validate_simple(record)
        submit_password_login(page, "global.admin")
        wait_path(page, "/org/users", {"org_id": "2"})
        expect(page.locator(".org-users")).to_be_visible()
        expect(table_rows(page.locator(".org-users"))).to_have_count(5)
        requests = state.requests_for("org/users", "GET")
        require(requests and requests[-1]["query"].get("org_id") == "2",
                "deep-linked global admin request lost org_id=2")
        state.assert_query_policy()
        require(not errors, f"password deep-link scenario pageerror {errors}")
        scenarios.append({"name": "login_deep_link_query_retention", "passed": True,
                          "redirect": query.get("redirect"), "landed": "/org/users?org_id=2"})

    # Login/register visual checks across locales.
    for lang in LANGS:
        state = org_state("org_admin")
        with browser_page(browser, state, 1280, 800, lang, "light", token=None) as (page, errors):
            goto(page, "/login")
            login_card(page)
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-login-1280x800-{lang}-light", route="/login", view="login",
                tab=None, dialog=None, width=1280, height=800, lang=lang, theme="light",
                root_selector=".login-card",
            )
            validate_simple(record)
            assert_localized_ui(page, lang, record["label"])
            goto(page, "/register?redirect=/org/devices?org_id=2")
            expect(page.locator(".login-card .login-form")).to_be_visible()
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-register-1280x800-{lang}-light", route="/register",
                view="register", tab=None, dialog=None, width=1280, height=800, lang=lang,
                theme="light", root_selector=".login-card",
            )
            validate_simple(record)
            assert_localized_ui(page, lang, record["label"])
            require(not errors, f"{lang} login/register scenario pageerror {errors}")

    landing_cases = [
        ("org_admin", "/org"), ("org_member", "/my/info"),
        ("global_admin", "/dashboard"), ("operator", "/dashboard"),
        ("auditor", "/dashboard"), ("flag_off_admin", "/dashboard"),
    ]
    landed = {}
    for actor, expected in landing_cases:
        state = org_state(actor)
        with browser_page(browser, state, 1280, 800, "en", "light", token=None) as (page, errors):
            goto(page, "/login")
            login_card(page)
            submit_password_login(page, state.principal["username"])
            wait_path(page, expected)
            if expected == "/org":
                wait_home(page, "en")
            elif expected == "/my/info":
                expect(page.locator(".profile-page")).to_be_visible()
            else:
                expect(page.locator(".dashboard")).to_be_visible()
            landed[actor] = expected
            require(not errors, f"{actor} landing pageerror {errors}")
    scenarios.append({"name": "login_default_landing", "passed": True, "landed": landed})

    # Register flow preserves redirect path and lands on the actor default.
    state = org_state("org_admin")
    with browser_page(browser, state, 1280, 800, "en", "light", token=None) as (page, errors):
        goto(page, "/register?redirect=/org/devices?org_id=2")
        form = page.locator(".login-card .login-form")
        expect(form).to_be_visible()
        form.locator("input").nth(0).fill("new.admin")
        form.locator("input").nth(1).fill("new.admin@acme.test")
        form.locator('input[type="password"]').nth(0).fill("pass1")
        form.locator('input[type="password"]').nth(1).fill("pass1")
        form.get_by_role("button", name=t("en", "Submit"), exact=True).click()
        wait_path(page, "/org/devices")
        expect(page.locator(".org-devices")).to_be_visible()
        _, query, _ = hash_route(page)
        require("org_id" not in query, f"register landing kept org_id for org_admin: {query}")
        require(state.requests_for("user/register", "POST"), "register did not post")
        require(not errors, f"register landing pageerror {errors}")
        scenarios.append({"name": "register_landing", "passed": True,
                          "landed": "/org/devices", "query": query})


def run_tag_scenario(browser, output, report, scenarios):
    state = org_state("global_admin")
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/org/users?org_id=2")
        wait_users(page, "en")
        spa(page, "/org/audit?org_id=2&tab=files")
        wait_audit_tab(page, "en", "files")
        page.wait_for_function("""() => {
          const texts = Array.from(document.querySelectorAll('.header-tags .tag'), el => el.innerText.trim());
          return texts.some(text => text.includes('Organization users')) &&
                 texts.some(text => text.includes('Organization audit'));
        }""")
        expect(page.locator(".header-tags")).to_be_visible()
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-tags-open-1280x800-en-light", route="/org/audit?org_id=2&tab=files",
            view="audit", tab="files", dialog=None, width=1280, height=800, lang="en",
            theme="light", root_selector=".org-audit",
        )
        validate_workspace(record, expect_filter=True, expect_table=True, rows=2, expect_footer=True)
        require(record["tagStrip"]["visible"] and record["tagStrip"]["count"] >= 2,
                "tag strip did not show navigated org tags")
        expect(page.locator(".header-tags .tag").filter(has_text=t("en", "OrgUsers"))).to_be_visible()
        page.locator(".header-tags .tag").filter(has_text=t("en", "OrgUsers")).click()
        wait_path(page, "/org/users", {"org_id": "2"})
        page.locator(".header-tags .tag").filter(has_text=t("en", "OrgAudit")).click()
        wait_path(page, "/org/audit", {"tab": "files", "org_id": "2"})
        active_tag = page.locator(".header-tags .tag").filter(has_text=t("en", "OrgAudit"))
        active_tag.locator(".el-tag__close").click()
        wait_path(page, "/org/users", {"org_id": "2"})
        page.wait_for_function("""() => !Array.from(document.querySelectorAll('.header-tags .tag'))
          .some(el => el.innerText.includes('Organization audit'))""")
        wait_users(page, "en")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-tags-closed-1280x800-en-light", route="/org/users?org_id=2",
            view="users", tab=None, dialog=None, width=1280, height=800, lang="en",
            theme="light", root_selector=".org-users",
        )
        validate_workspace(record, expect_filter=True, expect_table=True, rows=5, expect_footer=True)
        require(record["tagStrip"]["visible"] and
                "Organization users" in record["tagStrip"]["texts"],
                f"tag navigation lost remaining tag context: {record['tagStrip']}")
        state.assert_query_policy()
        require(not errors, f"tag scenario pageerror {errors}")
        scenarios.append({
            "name": "tag_navigation_preserves_org_context", "passed": True,
            "tags": record["tagStrip"]["texts"], "landed": "/org/users?org_id=2",
        })


def run_gate_scenarios(browser, output, report, scenarios):
    state = org_state("global_admin")
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        before = len([req for req in state.requests if req["path"].startswith("org/")])
        goto(page, "/org/users")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "select")
        expect(gate).to_contain_text(t("en", "OrgContextSelectTitle"))
        expect(page.locator(".app-header .org-switcher")).to_be_visible()
        expect(gate.locator(".org-switcher")).to_have_count(0)
        expect(page.locator(".org-switcher")).to_have_count(1)
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-gate-select-1280x800-en-light", route="/org/users", view="gate-select",
            tab=None, dialog=None, width=1280, height=800, lang="en", theme="light",
            root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)
        require(record["orgContext"]["control"] == 1 and record["orgContext"]["switcher"] == 1,
                f"selection gate duplicated org context controls: {record['orgContext']}")
        require(len([req for req in state.requests if req["path"].startswith("org/")]) == before,
                "selection gate called an org data endpoint")
        expect(page.locator(".login-card")).to_have_count(0)

        spa(page, "/org/users?org_id=abc")
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t("en", "OrgContextInvalidTitle"))
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-gate-invalid-1280x800-en-light", route="/org/users?org_id=abc",
            view="gate-invalid", tab=None, dialog=None, width=1280, height=800, lang="en",
            theme="light", root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)

        spa(page, f"/org/users?org_id={ORG_DISABLED_ID}")
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t("en", "OrgContextInvalidTitle"))
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-gate-disabled-org-1280x800-en-light",
            route=f"/org/users?org_id={ORG_DISABLED_ID}", view="gate-disabled-org",
            tab=None, dialog=None, width=1280, height=800, lang="en", theme="light",
            root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)
        require(not state.requests_for("logout"), "gate signed out unexpectedly")

        state.fail["org/current"] = (403, "NoAccess")
        spa(page, "/org/users?org_id=2")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenTitle"))
        wait_path(page, "/org/users", {"org_id": "2"})
        require(page.evaluate("localStorage.getItem('access_token')") == ORG_TEST_TOKEN,
                "forbidden gate dropped session token")
        require(not state.requests_for("logout"), "forbidden gate signed out")
        expect(page.locator(".login-card")).to_have_count(0)
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-gate-forbidden-1280x800-en-light",
            route="/org/users?org_id=2", view="gate-forbidden", tab=None, dialog=None,
            width=1280, height=800, lang="en", theme="light", root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)
        state.clear_fail("org/current")
        state.assert_query_policy()
        require(not errors, f"global gate scenario pageerror {errors}")
        scenarios.append({
            "name": "global_admin_context_gates", "passed": True,
            "states": ["select", "invalid", "disabled-org-invalid", "forbidden"],
            "session_retained": True,
        })

    disabled = org_state("org_admin")
    disabled.organizations[0]["status"] = 0
    with browser_page(browser, disabled, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/org")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenTitle"))
        wait_path(page, "/org")
        require(page.evaluate("localStorage.getItem('access_token')") == ORG_TEST_TOKEN,
                "disabled own organization gate dropped session token")
        require(not disabled.requests_for("logout"), "disabled own organization gate signed out")
        expect(page.locator(".login-card")).to_have_count(0)
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-gate-disabled-own-org-1280x800-en-light", route="/org",
            view="gate-disabled-own-org", tab=None, dialog=None, width=1280, height=800,
            lang="en", theme="light", root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)
        disabled.assert_query_policy()
        require(not errors, f"disabled own org scenario pageerror {errors}")
        scenarios.append({"name": "disabled_org_admin_gate", "passed": True,
                          "state": "forbidden", "session_retained": True})


def run_expired_scenarios(browser, output, report, scenarios):
    captures = []
    for width, height, lang, theme in (
        (1280, 800, "en", "light"),
        (1280, 800, "ru", "dark"),
        (1280, 800, "zh-CN", "light"),
    ):
        suffix = f"{width}x{height}-{lang}-{theme}"
        state = org_state("org_admin", license_state="expired")
        with browser_page(browser, state, width, height, lang, theme) as (page, errors):
            goto(page, "/org")
            home = page.locator(".org-home")
            expect(home).to_be_visible()
            expect(home).to_have_attribute("aria-busy", "false")
            expect(home.locator(".org-stat-value")).to_have_count(6)
            expect(home.locator(".org-stat-value").last).to_have_text("3")
            expect(home.locator(".el-alert--error")).to_contain_text(
                t(lang, "OrgHomeLicenseExpiredAlert"))
            assert_localized_ui(page, lang, f"expired-home-{suffix}")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-expired-home-{suffix}", route="/org", view="home",
                tab=None, dialog=None, width=width, height=height, lang=lang, theme=theme,
                root_selector=".org-home",
            )
            validate_workspace(record, expect_header=True)

            goto(page, "/org/users")
            users = wait_users(page, lang)
            expect(users.locator(".el-alert--error")).to_contain_text(
                t(lang, "OrgHomeLicenseExpiredAlert"))
            assert_localized_ui(page, lang, f"expired-users-{suffix}")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-expired-users-{suffix}", route="/org/users", view="users",
                tab=None, dialog=None, width=width, height=height, lang=lang, theme=theme,
                root_selector=".org-users",
            )
            validate_workspace(record, expect_filter=True, expect_table=True, rows=5,
                               expect_footer=True)

            if (width, height, lang, theme) == (1280, 800, "en", "light"):
                spa(page, "/org/license")
                license_view = page.locator(".org-license")
                expect(license_view).to_be_visible()
                expect(license_view).to_have_attribute("aria-busy", "false")
                expect(license_view).to_contain_text(t(lang, "LicenseStateExpired"))
                expect(license_view).to_contain_text(t(lang, "LicenseWarningExpired"))
                record = record_capture(
                    page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                    label=f"scenario-expired-license-{suffix}", route="/org/license",
                    view="license", tab=None, dialog=None, width=width, height=height,
                    lang=lang, theme=theme, root_selector=".org-license",
                )
                validate_workspace(record, expect_header=True)
            state.assert_query_policy()
            require(not errors, f"expired license {suffix} pageerror {errors}")
            captures.append(suffix)
    scenarios.append({"name": "expired_license_banner", "passed": True, "contexts": captures})


def run_flag_off_scenario(browser, revision, output, report, scenarios):
    prefix = prefix_for(revision)
    dist = HEAD_DIST if revision == "head" else BASE_DIST
    state = global_state()
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/", revision=revision)
        wait_path(page, "/dashboard")
        expect(page.locator(".dashboard")).to_be_visible()
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_have_count(0)
        expect(page.locator(".org-switcher")).to_have_count(0)
        expect(page.locator(".org-badge")).to_have_count(0)
        require(("MenuOrganization" not in page.locator(".app-left [data-menu-group]").evaluate_all(
            "els => els.map(el => el.dataset.menuGroup)")), "flag-off menu contains organization")
        goto(page, "/org/users", revision=revision)
        expect(page.locator(".not-found-page")).to_be_visible()
        expect(page.locator(".not-found-page")).to_contain_text("404")
        record = record_capture(
            page, output, report, revision=revision, dist_path=dist, kind="scenario",
            label=f"{revision}-flag-off-org-route-404-1280x800-en-light",
            route="/org/users", view="flag-off-org-route", tab=None, dialog=None,
            width=1280, height=800, lang="en", theme="light", root_selector=".not-found-page",
        )
        validate_simple(record)
        require(not [req for req in state.requests if req["path"].startswith("org/") or
                     req["path"] == "organization/list"],
                f"{revision} flag-off actor called organization endpoints")
        state.assert_query_policy()
        require(not errors, f"{revision} flag-off scenario pageerror {errors}")
        scenarios.append({
            "name": "flag_off_landing_and_unavailable_org_routes", "revision": revision,
            "passed": True, "landing": "/dashboard", "org_route": "404",
            "org_menu": False, "org_switcher": False, "org_route_calls": 0,
            "tag_strip_visible": revision == "head",
        })


def main():
    raw = os.environ.get("DESKFORGE_VISUAL_OUTPUT")
    output = Path(raw) / "org" if raw else None
    if output:
        output.mkdir(parents=True, exist_ok=True)
    report = []
    scenarios = []
    comparisons = []
    revisions = ["base", "head"] if BASE_DIST else ["head"]
    with sync_playwright() as playwright, playwright.chromium.launch(channel=CHANNEL) as browser:
        for width, height, lang, theme in MATRIX:
            check_org_context(browser, width, height, lang, theme, output, report)
        for width, height, lang, theme in DIALOG_ONLY_CONTEXTS:
            suffix = f"{width}x{height}-{lang}-{theme}"
            state = org_state("org_admin")
            with browser_page(browser, state, width, height, lang, theme) as (page, errors):
                goto(page, "/org/device-groups")
                wait_device_groups(page, lang)
                run_dialog_matrix(page, output, report, width=width, height=height,
                                  lang=lang, theme=theme, base_label=suffix)
                require(not errors, f"dialog-only {suffix}: pageerror {errors}")
                print(f"PASS org dialogs {suffix}", flush=True)

        for revision in revisions:
            run_global_revision(browser, revision, output, report)
            run_flag_off_scenario(browser, revision, output, report, scenarios)
        if BASE_DIST:
            compare_global_records(report, comparisons)

        run_auth_scenarios(browser, output, report, scenarios)
        print("PASS visual auth scenarios", flush=True)
        run_tag_scenario(browser, output, report, scenarios)
        print("PASS visual tag navigation scenario", flush=True)
        run_gate_scenarios(browser, output, report, scenarios)
        print("PASS visual context gate scenarios", flush=True)
        run_expired_scenarios(browser, output, report, scenarios)
        print("PASS visual expired license scenarios", flush=True)

    metadata = {
        "head": {
            "sha": HEAD_SHA, "branch": BRANCH, "dist": HEAD_DIST,
            "bundle": "organization portal (flag-on capable)",
        },
        "base": {
            "sha": BASE_SHA, "dist": BASE_DIST,
            "bundle": "pre-organization portal (flag-off baseline; no org routes)",
        },
        "mock_only": True,
        "live_api": False,
        "timezone": "UTC",
        "browser_channel": CHANNEL or "bundled-chromium",
        "matrix": {
            "viewports": [list(item) for item in VIEWPORTS],
            "themes": ["light", "dark"],
            "locales": LANGS,
            "narrow": [list(item) for item in NARROW],
            "org_views": [
                "home", "users", "user-add", "user-edit", "license",
                "audit-login", "audit-connections", "audit-files", "audit-server",
                "devices", "device-groups",
            ],
            "dialog_contexts": [list(item) for item in sorted(DIALOG_MATRIX)],
            "global_contexts": [list(item) for item in GLOBAL_CONTEXTS],
            "global_views": [view["key"] for view in GLOBAL_VIEWS],
            "scenarios": [entry["name"] for entry in scenarios],
        },
        "scope": {
            "org_matrix": "head only; base has no organization routes",
            "base_global_consumers": "base+head with identical fixtures" if BASE_DIST else "head only (no base dist)",
            "org_dialogs": [
                "device-group-create", "device-group-delete", "user-delete-default",
                "user-delete-permanent", "user-reset-password", "device-assign",
                "device-detail-drawer", "audit-file-detail",
            ],
            "global_consumers": [view["key"] for view in GLOBAL_VIEWS],
        },
        "invariants_checked": [
            "no page-level horizontal overflow and no app-main horizontal overflow",
            "views fill the shared workspace width/left with no per-view max-width cap",
            "page header aligned to workspace; header actions not clipped",
            "forms bounded to --measure-form and controls to --measure-form-control",
            "filter bars, tables and footers stay inside workspace; wide tables scroll in data region",
            "dialogs/drawers stay horizontally inside viewport, bounded width, scrollable when tall",
            "key dialogs/drawers render translated titles and meaningful controls",
            "ru/zh-CN UI chrome localized; no raw English UI phrases or i18n keys leaked",
            "audit has four read-only tabs, representative rows and raw fallback labels",
            "flag-off base/head render no organization menu/switcher/badge/routes",
            "base/head global geometry matches horizontally; vertical shift equals head tag strip height",
            "auth landing/deep-link query, tag navigation, org context gates and expired banner assertions",
        ],
        "intentional_differences": [
            {
                "id": "tag-strip-addition",
                "description": (
                    "Head restores the tag strip in the shared layout (U6a: <Tags /> inside .header-tags); "
                    "the base bundle rendered no tag strip. The strip appears only when tags exist and "
                    "shifts app-main content down by its own height; horizontal geometry, menu routes and "
                    "flag-off organization visibility are unchanged."
                ),
            },
            {
                "id": "base-predates-org-portal",
                "description": (
                    "The base bundle at 75c7d2c8 has no organization routes; base captures cover the "
                    "flag-off global consumers, legacy flag-off landing and 404 for /org/users, never "
                    "requiring organization views."
                ),
            },
        ],
        "localization_policy": {
            "checked": "ru/zh-CN UI chrome must not show raw English UI phrases, English action buttons or i18n keys",
            "raw_backend_values_allowed": [
                "organization and user names", "usernames and emails", "hostnames, aliases, notes and UUIDs",
                "device group names", "raw audit action/result/context fallback values", "file names and paths",
            ],
        },
        "limitations": [
            "Mock API only (Playwright route interception); no live Go/Rust services or native HBBS/HBBR.",
            "Chromium only (channel from DESKFORGE_TEST_BROWSER_CHANNEL or bundled Chromium); no WebKit/Firefox.",
            "Screenshots are full-page PNGs with geometry assertions, not pixel-diff visual baselines.",
            "Base captures cover only flag-off global consumers/landing/404 because 75c7d2c8 predates org routes.",
            "Global base/head comparison uses representative contexts spanning all viewports, locales, themes and narrow widths, not the full cartesian product; existing visual scripts cover the full matrices for shared views.",
            "Key dialogs are captured across all locale x theme combinations at 1280x800, all narrow contexts and wide 1920/3440 samples; remaining dialog/context combinations are not enumerated.",
            "Screenshots use deterministic mock fixtures; real data volume/pagination extremes are covered by behavior tests, not this visual matrix.",
        ],
        "comparisons": comparisons,
        "scenarios": scenarios,
        "counts": {
            "captures": len(report),
            "screenshots": sum(1 for _ in report) if output else 0,
            "org_captures": sum(1 for rec in report if rec["kind"] in ("org", "dialog")),
            "global_captures": sum(1 for rec in report if rec["kind"] == "global"),
            "scenario_captures": sum(1 for rec in report if rec["kind"] == "scenario"),
        },
    }
    if output:
        (output / "geometry.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
        (output / "report.json").write_text(json.dumps(metadata, indent=2), encoding="utf-8")
    print(f"PASS org visual matrix: {metadata['counts']['captures']} rendered captures across "
          f"{len(MATRIX)} matrix contexts + {len(DIALOG_ONLY_CONTEXTS)} dialog-only contexts, "
          f"mock API only, output={output}", flush=True)


if __name__ == "__main__":
    main()
