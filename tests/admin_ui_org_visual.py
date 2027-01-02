"""Organization portal visual acceptance matrix and base/head shell evidence.

Mock API only. Head captures the full organization portal matrix at the
established 1280x800 / 1920x1080 / 3440x1440 baselines, light/dark and
en/ru/zh-CN, plus the narrow contexts, audit tabs, key dialogs/drawers,
stage-6 organizations management, permission-driven org roles, expired-license
layout banner, disabled-org gate, login/MFA wording and flag-on product
settings. When DESKFORGE_VISUAL_BASE_DIST is provided, the PR base bundle
(DESKFORGE_VISUAL_BASE_DIST) is compared with the head bundle for flag-off
global consumers, the flag-on global admin shell/sidebar, admin MyInfo/MFA
warning and the login page with the same fixtures. The base bundle may predate
stage-6 organizations management (no Organizations menu) or already include the
organization portal and Organizations management UI.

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
    org_management_organizations_fixture,
    rich_peer_fixture,
)
from admin_ui_server_visual import CATALOG, NARROW, VIEWPORTS, visual_settings

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_TIMEOUT = 20000
expect.set_options(timeout=DEFAULT_TIMEOUT)

HEAD_SHA = "unknown"
BASE_SHA = "5360b95562c4edc4d3a1c4bd73e1e019305ed575"
BRANCH = "unknown"


def base_sha_from_dist(dist_path):
    if not dist_path:
        return None
    for parent in Path(dist_path).resolve().parents:
        if (parent / ".git").exists():
            try:
                sha = subprocess.run(["git", "-C", str(parent), "rev-parse", "HEAD"],
                                     capture_output=True, text=True, check=True).stdout.strip()
            except (OSError, subprocess.CalledProcessError):
                return None
            return sha or None
    return None


try:
    HEAD_SHA = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "HEAD"],
                              capture_output=True, text=True, check=True).stdout.strip()
    BRANCH = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "--abbrev-ref", "HEAD"],
                            capture_output=True, text=True, check=True).stdout.strip()
except (OSError, subprocess.CalledProcessError):
    pass

HEAD_DIST = str((ROOT / "admin-ui" / "dist").resolve())
BASE_DIST = (str(Path(os.environ["DESKFORGE_VISUAL_BASE_DIST"]).resolve())
             if os.environ.get("DESKFORGE_VISUAL_BASE_DIST") else None)
detected_base_sha = base_sha_from_dist(BASE_DIST)
if detected_base_sha:
    BASE_SHA = detected_base_sha
else:
    try:
        resolved_base = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "5360b955"],
                                       capture_output=True, text=True, check=True).stdout.strip()
        BASE_SHA = resolved_base or BASE_SHA
    except (OSError, subprocess.CalledProcessError):
        pass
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
    # Stage 6 organizations management, permission roles, gate/login/MFA and
    # org-enabled product settings.
    "OrganizationManagement", "OrganizationsHelp", "OrganizationsCreate",
    "OrganizationsCreateTitle", "OrganizationsEditTitle", "OrganizationsName",
    "OrganizationsNameHelp", "OrganizationsSeatLimit", "OrganizationsSeatLimitHelp",
    "OrganizationsStatusEnabled", "OrganizationsStatusDisabled", "OrganizationsUnlimited",
    "OrganizationsLoadFailed", "OrganizationsRefreshFailed", "OrganizationsEmptyTitle",
    "OrganizationsEmptyHelp", "OrganizationsDetailLoadFailed", "OrganizationsNotFound",
    "OrganizationsDisableTitle", "OrganizationsDisableConfirm", "OrganizationsDisableAction",
    "OrganizationsDefaultOrgWarning", "OrganizationsEnableTitle", "OrganizationsEnableConfirm",
    "OrganizationsEnableAction", "OrganizationsDeleteTitle", "OrganizationsDeleteConfirm",
    "OrganizationsDeleteTypeName", "OrganizationsDeleteAction", "OrganizationsSelectionCleared",
    "OrganizationsRequestFailed", "OrgUsersReadOnlyNotice",
    "OrgRoleAdmin", "OrgRoleAdminHelp", "OrgRoleOperator", "OrgRoleOperatorHelp",
    "OrgRoleAuditor", "OrgRoleAuditorHelp", "OrgRoleMember", "OrgRoleMemberHelp",
    "OrgContextDisabledHelp", "OrgContextManageOrganizations",
    "LoginOrganizationDisabled", "MFAOrgAdminRequired", "MFAOrgAdminPolicyOff",
    "MFAOrgAdminEnrollmentUnavailable", "MFAEnrollmentRequired",
    "MFAAdminRequired", "MFAAdminPolicyOff", "MFASecurityWarning",
    "MFAAccountNotEnabled", "MFAKeyRequired", "AccountInfo",
    "ProductRegistrationOrgClosed", "ProductRegistration", "ProductRegistrationHelp",
    "ProductOrgAdminMFA", "ProductOrgAdminMFAHelp",
)
ENGLISH_BUTTON_KEYS = (
    "Refresh", "Filter", "Reset", "Create", "Delete", "Edit", "Save", "Cancel", "Confirm",
    "Retry", "Logout",
)

STAGE6_FULL_MATRIX = [(w, h, lang, theme) for w, h in VIEWPORTS for lang in LANGS
                      for theme in ("light", "dark")]
STAGE6_NARROW_MATRIX = list(NARROW)
STAGE6_MANAGEMENT_MATRIX = STAGE6_FULL_MATRIX + STAGE6_NARROW_MATRIX

MANAGEMENT_LONG_NAME = (
    "Clinic Network 06 — North-West Regional Diagnostic and Outpatient Care Center"
    " — Long Organization Name"
)
OPERATOR_VIEWS = ["home", "users", "devices", "device-groups", "license"]
AUDITOR_VIEWS = ["home", "users", "devices", "device-groups", "audit", "license"]
NARROW_ROLE_VIEWS = {
    "org_operator": ["users", "devices", "device-groups"],
    "org_auditor": ["users", "devices", "device-groups", "audit"],
}
EXPIRED_VIEWS = ["home", "users", "user-edit", "devices", "device-groups", "audit", "license"]
NARROW_EXPIRED_VIEWS = ["users", "user-edit", "devices", "device-groups", "audit"]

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
    {"key": "my-info", "route": "/my/info", "root": ".profile-page", "title": "ProfileSettings"},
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
  const layerForm = layer ? layer.querySelector('form') : null;
  const layerInputs = layer ? Array.from(layer.querySelectorAll(
    'input, textarea, select, .el-select__wrapper'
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
      inputCount: layerInputs.length,
      inputMaxWidth: layerInputs.length
        ? Math.max(...layerInputs.map(el => el.getBoundingClientRect().width))
        : null,
      form: layerForm ? {
        bounds: rect(layerForm),
        width: layerForm.getBoundingClientRect().width,
        maxWidth: getComputedStyle(layerForm).maxWidth,
      } : null,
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
    licenseBanner: (() => {
      const el = firstVisible('.org-license-banner');
      if (!el) return null;
      const link = el.querySelector('.org-license-banner__link');
      return {
        bounds: rect(el),
        text: (el.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 300),
        linkText: link ? (link.innerText || '').trim() : null,
        linkHref: link ? link.getAttribute('href') : null,
      };
    })(),
    mfaWarning: (() => {
      const el = firstVisible('.mfa-warning');
      if (!el) return null;
      return {
        bounds: rect(el),
        text: (el.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 300),
      };
    })(),
    emptyState: (() => {
      const el = firstVisible(rootSelector ? `${rootSelector} .empty-state` : '.empty-state');
      if (!el) return null;
      return {
        bounds: rect(el),
        text: (el.innerText || '').replace(/\s+/g, ' ').trim().slice(0, 200),
      };
    })(),
    measures: { form: measureForm, formControl: measureFormControl },
    orgContext: {
      control: document.querySelectorAll('.org-context-control').length,
      switcher: Array.from(document.querySelectorAll('.org-switcher')).filter(visible).length,
      badge: Array.from(document.querySelectorAll('.org-badge')).filter(visible).length,
      switcherBounds: rect(firstVisible('.org-switcher')),
      badgeBounds: rect(firstVisible('.org-badge')),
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
                   dialog, width, height, lang, theme, root_selector, layer_selector=None,
                   variant=None):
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
        "variant": variant,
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
                       expect_footer=False, rows=None, expect_form=False, expect_banner=False,
                       expect_mfa_warning=False, expect_empty=False):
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
    if expect_banner:
        banner = record["licenseBanner"]
        require(banner is not None, f"{label}: missing layout license banner")
        bounds = banner["bounds"]
        require(bounds["width"] > 0 and
                bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: license banner escapes workspace {bounds}")
        require(banner.get("linkText") and banner.get("linkHref"),
                f"{label}: license banner link missing {banner}")
    if expect_mfa_warning:
        warning = record["mfaWarning"]
        require(warning is not None, f"{label}: missing MFA warning")
        bounds = warning["bounds"]
        require(bounds["width"] > 0 and
                bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: MFA warning escapes workspace {bounds}")
    if expect_empty:
        empty = record["emptyState"]
        require(empty is not None, f"{label}: missing empty state")
        bounds = empty["bounds"]
        require(bounds["width"] > 0 and
                bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: empty state escapes workspace {bounds}")
    mark(record, noPageOverflow=True, workspaceFill=True, headerAligned=expect_header,
         noPerViewMaxWidth=True, tableScroller=expect_table, boundedForm=expect_form,
         bannerChecked=expect_banner, mfaWarningChecked=expect_mfa_warning,
         emptyStateChecked=expect_empty)
    return record


def validate_preserved_measure_view(record, *, expected_max_width=760):
    """Validate the existing MyInfo 760px form measure (base/head preserved)."""
    label = record["label"]
    require(record["pageOverflowFlag"] is False,
            f"{label}: page horizontal overflow {record['document']}")
    workspace = record["workspace"]
    require(workspace is not None and workspace["mainOverflow"] <= 1,
            f"{label}: main horizontal overflow {workspace}")
    content = record["contentBounds"]
    require(content is not None and content["width"] > 0, f"{label}: missing content bounds")
    require(content["left"] >= workspace["contentLeft"] - 1 and
            content["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
            f"{label}: view escapes workspace content={content} workspace={workspace}")
    expected = min(expected_max_width, workspace["contentWidth"])
    require(abs(content["left"] - workspace["contentLeft"]) <= 2 and
            abs(content["width"] - expected) <= 2,
            f"{label}: preserved measure view width {content['width']} != {expected} "
            f"(max-width {record['contentMaxWidth']})")
    require(record["contentMaxWidth"] in (None, "", "none", f"{expected_max_width}px"),
            f"{label}: unexpected per-view max-width {record['contentMaxWidth']}")
    header = record["pageHeader"]
    if header is not None:
        bounds = header["bounds"]
        require(bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: page header escapes workspace {bounds}")
    mark(record, noPageOverflow=True, existingMeasurePreserved=True,
         preservedMaxWidth=record["contentMaxWidth"])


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


def validate_layer(record, *, title, max_width, expect_danger=None, bounded_form=False):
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
    if expect_danger is not None:
        is_danger = "app-dialog--danger" in (layer["classes"] or "").split()
        require(is_danger == expect_danger,
                f"{label}: dialog danger class mismatch ({layer['classes']})")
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
    if bounded_form:
        form = layer.get("form")
        require(form is not None, f"{label}: bounded dialog form missing")
        measures = record["measures"]
        measure_form = measures["form"] or 0
        measure_control = measures["formControl"] or 0
        body_width = body["bounds"]["width"]
        require(form["width"] <= min(measure_form, body_width) + 2,
                f"{label}: dialog form exceeds bounded measure {form['width']}")
        require(layer["inputCount"] > 0, f"{label}: dialog form controls not measured")
        require(layer["inputMaxWidth"] <= min(measure_control, body_width) + 2,
                f"{label}: dialog control exceeds bounded measure {layer['inputMaxWidth']}")
    mark(record, layerBounded=True, controlsUnclipped=True, layerReachable=True,
         dangerVariant=(None if expect_danger is None else (
             ("app-dialog--danger" in (layer["classes"] or "").split()) == expect_danger)),
         boundedDialogForm=bounded_form)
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
    raw_keys = sorted(set(re.findall(
        r"\b(?:Org[A-Z][A-Za-z]+|Organizations\b|Organizations[A-Z][A-Za-z]+|"
        r"Organization[A-Z][A-Za-z]+|AdminOrganizations|LoginOrganizationDisabled|"
        r"MFAOrgAdmin[A-Za-z]*|MFAEnrollmentRequired|ProductRegistrationOrgClosed|"
        r"ProductOrgAdminMFA[A-Za-z]*)\b", visible)))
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
    # Visual-only role coverage: keep the five default-org rows while showing
    # every stage-6 organization role label in the list.
    for member in state.members.get(2, []):
        if member.get("username") == "bob":
            member["org_role"] = "org_auditor"
        elif member.get("username") == "carol":
            member["org_role"] = "org_operator"
    return state


def management_fixture():
    rows = copy.deepcopy(org_management_organizations_fixture())
    for row in rows:
        if int(row["id"]) == 6:
            row["name"] = MANAGEMENT_LONG_NAME
    return rows


def management_state(**kwargs):
    organizations = kwargs.pop("organizations", None)
    if organizations is None:
        organizations = management_fixture()
    return OrgMockAPI("global_admin", organizations=organizations, **kwargs)


def visual_settings_org_enabled():
    data = copy.deepcopy(visual_settings())
    positions = [index for index, row in enumerate(data["settings"])
                 if row["name"] == "app.require-admin-mfa"]
    row = {
        "name": "app.require-org-admin-mfa", "value": False, "desired": False,
        "source": "env", "desired_source": "env", "fallback": False,
        "fallback_source": "env", "locked": False, "saved": False, "pending": False,
    }
    data["settings"].insert(positions[0] + 1 if positions else 0, row)
    return data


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


def menu_top_entries(page):
    return page.evaluate("""() => Array.from(document.querySelectorAll('.app-left .menus > li')).map(el => ({
        group: el.dataset.menuGroup || '',
        route: el.dataset.menuRoute || '',
        text: (el.innerText || '').replace(/\\s+/g, ' ').trim(),
    }))""")


def row_action_labels(page, row):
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
        expect(page.locator(".row-actions-menu:visible")).to_have_count(0)
    return labels


def management_ready(page, lang, *, rows=10, total=12):
    view = page.locator(".organizations")
    expect(view).to_be_visible()
    expect(view.locator(".page-header h1")).to_have_text(t(lang, "OrganizationManagement"))
    expect(view.locator(".page-header")).to_contain_text(t(lang, "OrganizationsHelp"))
    expect(view).to_have_attribute("aria-busy", "false")
    expect(view.locator(".el-table")).to_have_attribute("aria-busy", "false")
    expect(table_rows(view)).to_have_count(rows)
    if total is not None:
        expect(view.locator(".list-footer__count")).to_contain_text(str(total))
    return view


def assert_management_list_content(page, view, lang, width):
    expect(row_with(view, "#2")).to_contain_text("Acme Health")
    expect(row_with(view, "#2")).to_contain_text(t(lang, "OrganizationsStatusEnabled"))
    expect(row_with(view, "#2")).to_contain_text("5")
    expect(row_with(view, "#3")).to_contain_text("Beta Operations")
    expect(row_with(view, "#3")).to_contain_text(t(lang, "OrganizationsUnlimited"))
    expect(row_with(view, "#5")).to_contain_text("Disabled Clinic")
    expect(row_with(view, "#5")).to_contain_text(t(lang, "OrganizationsStatusDisabled"))
    expect(row_with(view, "#6")).to_contain_text("Clinic Network 06")
    expect(view.locator(".el-pagination")).to_be_visible()
    expect(view.locator(".el-pagination .btn-next")).to_be_visible()
    if width > 768:
        routes = page.locator(".app-left [data-menu-route]").evaluate_all(
            "els => els.map(el => el.dataset.menuRoute)")
        require("OrganizationList" in routes and
                routes.index("UserGroup") < routes.index("OrganizationList") <
                routes.index("UserAddressBookName"),
                f"management menu placement changed: {routes}")
        menu = page.locator(".app-left [data-menu-route='OrganizationList']")
        expect(menu).to_be_visible()
        expect(menu).to_contain_text(t(lang, "Organizations"))
        require("MenuOrganization" in page.locator(
            ".app-left [data-menu-group]").evaluate_all("els => els.map(el => el.dataset.menuGroup)"),
            "management global admin lost the organization portal menu section")


def run_management_dialogs(page, output, report, *, width, height, lang, theme, base_label):
    view = page.locator(".organizations")

    def capture_dialog(key, title, max_width, *, danger, bounded_form, dialog):
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="dialog",
            label=f"{base_label}-stage6-dialog-{key}", route="/admin/organizations",
            view="organizations", tab=None, dialog=f"organizations-{key}",
            variant="management", width=width, height=height, lang=lang, theme=theme,
            root_selector=".organizations", layer_selector=".el-dialog.app-dialog",
        )
        validate_workspace(record, expect_header=True, expect_table=True, rows=10,
                           expect_footer=True)
        validate_layer(record, title=title, max_width=max_width, expect_danger=danger,
                       bounded_form=bounded_form)
        assert_localized_ui(page, lang, record["label"])
        return dialog

    view.locator(".page-header").get_by_role(
        "button", name=t(lang, "OrganizationsCreate"), exact=True).click()
    dialog = visible_dialog(page, t(lang, "OrganizationsCreateTitle"))
    expect(form_item(dialog, t(lang, "OrganizationsName")).locator("input")).to_be_visible()
    expect(dialog).to_contain_text(t(lang, "OrganizationsNameHelp"))
    expect(form_item(dialog, t(lang, "OrganizationsSeatLimit")).locator("input")).to_be_visible()
    expect(dialog).to_contain_text(t(lang, "OrganizationsSeatLimitHelp"))
    capture_dialog("create", t(lang, "OrganizationsCreateTitle"), 560,
                   danger=False, bounded_form=True, dialog=dialog)
    close_dialog(page, dialog)

    click_row_action(page, row_with(view, "#2"), t(lang, "Edit"))
    dialog = visible_dialog(page, t(lang, "OrganizationsEditTitle"))
    expect(dialog.locator(".organizations__form")).to_be_visible()
    wait_dialog_settled(dialog)
    expect(form_item(dialog, t(lang, "OrganizationsName")).locator("input")).to_have_value(
        "Acme Health")
    expect(form_item(dialog, t(lang, "OrganizationsSeatLimit")).locator("input")).to_have_value("5")
    capture_dialog("edit", t(lang, "OrganizationsEditTitle"), 560,
                   danger=False, bounded_form=True, dialog=dialog)
    close_dialog(page, dialog)

    click_row_action(page, row_with(view, "#2"), t(lang, "OrganizationsDisableAction"))
    dialog = visible_dialog(page, t(lang, "OrganizationsDisableTitle"))
    expect(dialog).to_contain_text(
        t(lang, "OrganizationsDisableConfirm", {"name": "Acme Health", "id": 2}))
    expect(dialog).to_contain_text(t(lang, "OrganizationsDefaultOrgWarning"))
    footer = dialog.locator(".app-dialog__footer .el-button")
    expect(footer).to_have_count(2)
    expect(footer.first).to_have_text(t(lang, "Cancel"))
    expect(footer.last).to_have_text(t(lang, "OrganizationsDisableAction"))
    capture_dialog("disable", t(lang, "OrganizationsDisableTitle"), 520,
                   danger=True, bounded_form=False, dialog=dialog)
    close_dialog(page, dialog)

    click_row_action(page, row_with(view, "#5"), t(lang, "OrganizationsEnableAction"))
    dialog = visible_dialog(page, t(lang, "OrganizationsEnableTitle"))
    expect(dialog).to_contain_text(
        t(lang, "OrganizationsEnableConfirm", {"name": "Disabled Clinic", "id": 5}))
    footer = dialog.locator(".app-dialog__footer .el-button")
    expect(footer).to_have_count(2)
    expect(footer.last).to_have_text(t(lang, "OrganizationsEnableAction"))
    capture_dialog("enable", t(lang, "OrganizationsEnableTitle"), 520,
                   danger=False, bounded_form=False, dialog=dialog)
    close_dialog(page, dialog)

    click_row_action(page, row_with(view, "#5"), t(lang, "Delete"))
    dialog = visible_dialog(page, t(lang, "OrganizationsDeleteTitle"))
    expect(dialog).to_contain_text(
        t(lang, "OrganizationsDeleteConfirm", {"name": "Disabled Clinic", "id": 5}))
    delete_input = form_item(
        dialog, t(lang, "OrganizationsDeleteTypeName", {"name": "Disabled Clinic"})).locator("input")
    expect(delete_input).to_be_visible()
    delete_button = dialog.locator(".app-dialog__footer .el-button").last
    expect(delete_button).to_be_disabled()
    delete_input.fill("Disabled Clinic")
    expect(delete_button).to_be_enabled()
    capture_dialog("delete", t(lang, "OrganizationsDeleteTitle"), 520,
                   danger=True, bounded_form=True, dialog=dialog)
    close_dialog(page, dialog)


def check_management_screen(browser, width, height, lang, theme, output, report, *, dialogs=False):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = management_state()
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        goto(page, "/admin/organizations")
        view = management_ready(page, lang)
        assert_management_list_content(page, view, lang, width)
        assert_localized_ui(page, lang, f"stage6-{suffix}-organizations")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-organizations", route="/admin/organizations",
            view="organizations", tab=None, dialog=None, variant="management-list",
            width=width, height=height, lang=lang, theme=theme, root_selector=".organizations",
        )
        validate_workspace(record, expect_header=True, expect_table=True, rows=10,
                           expect_footer=True)
        exercise_table_scroll(page, ".organizations", record)
        if dialogs:
            run_management_dialogs(page, output, report, width=width, height=height,
                                   lang=lang, theme=theme, base_label=f"stage6-{suffix}")
        state.assert_query_policy()
        require(not errors, f"management {suffix} pageerror {errors}")
        print(f"PASS stage6 management screen {suffix} (dialogs={dialogs})", flush=True)


def wait_role_view(page, lang, view):
    if view == "home":
        return wait_home(page, lang)
    if view == "users":
        return wait_users(page, lang)
    if view == "devices":
        return wait_devices(page, lang)
    if view == "device-groups":
        return wait_device_groups(page, lang)
    if view == "audit":
        return wait_audit_tab(page, lang, "login")
    if view == "license":
        return wait_license(page, lang)
    raise AssertionError(f"unknown org role view {view}")


ROLE_ROUTES = {
    "home": "/org", "users": "/org/users", "user-edit": "/org/users/edit/102",
    "devices": "/org/devices", "device-groups": "/org/device-groups",
    "audit": "/org/audit?tab=login", "license": "/org/license",
}


def assert_role_view(page, actor, view, lang, label):
    if view == "home":
        home = page.locator(".org-home")
        expect(home.locator(".page-header").get_by_role(
            "link", name=t(lang, "OrgHomeAddMember"), exact=True)).to_have_count(0)
        if actor == "org_operator":
            expect(home.locator(".org-quick-link")).to_have_count(2)
            require(t(lang, "OrgHomeLinkAudit") not in home.locator(".org-quick-links").inner_text(),
                    f"{label}: operator home exposed audit quick link")
        else:
            expect(home.locator(".org-quick-link")).to_have_count(3)
            expect(home.locator(".org-quick-links")).to_contain_text(t(lang, "OrgHomeLinkAudit"))
    elif view == "users":
        users = page.locator(".org-users")
        notice = users.locator(".el-alert--info").filter(has_text=t(lang, "OrgUsersReadOnlyNotice"))
        expect(notice).to_have_count(1)
        expect(notice).to_have_attribute("role", "status")
        expect(users.locator(".page-header").get_by_role(
            "link", name=t(lang, "OrgUsersAddMember"), exact=True)).to_have_count(0)
        require(users.locator(".row-actions").count() == 0 and
                users.locator(".row-actions__trigger").count() == 0,
                f"{label}: read-only users rendered row actions")
        require(users.locator(".el-table__header-wrapper th").filter(
            has_text=t(lang, "Actions")).count() == 0,
            f"{label}: read-only users rendered an Actions column")
    elif view == "devices":
        devices = page.locator(".org-devices")
        buttons = devices.locator(".page-header button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())")
        require(buttons == [t(lang, "Refresh")],
                f"{label}: devices header actions changed: {buttons}")
        if actor == "org_operator":
            require(devices.locator("tbody tr .row-actions__trigger").count() == 3,
                    f"{label}: operator device row actions missing")
            labels = row_action_labels(page, row_with(devices, "clinic-laptop-01"))
            for expected in (t(lang, "OrgDeviceDetails"), t(lang, "DisableDevice"),
                             t(lang, "EnableDevice"), t(lang, "Assign"), t(lang, "Delete")):
                require(expected in labels,
                        f"{label}: operator device action {expected!r} missing: {labels}")
        else:
            require(devices.locator("tbody tr .row-actions__trigger").count() == 0,
                    f"{label}: auditor device rows exposed overflow actions")
            direct = devices.locator("tbody tr .row-actions > .el-button")
            expect(direct).to_have_count(3)
            labels = [" ".join(direct.nth(index).inner_text().split())
                      for index in range(direct.count())]
            require(labels == [t(lang, "OrgDeviceDetails")] * 3,
                    f"{label}: auditor device actions changed: {labels}")
    elif view == "device-groups":
        groups = page.locator(".org-device-groups")
        buttons = groups.locator(".page-header button").evaluate_all(
            "els => els.map(el => (el.innerText || '').trim())")
        if actor == "org_operator":
            require(buttons == [t(lang, "Refresh"), t(lang, "Create")],
                    f"{label}: operator device-group header actions changed: {buttons}")
            require(groups.locator(
                        "tbody tr .row-actions > .el-button:not(.row-actions__trigger)").count() == 3 and
                    groups.locator("tbody tr .row-actions__trigger").count() == 3,
                    f"{label}: operator device-group row actions missing")
            labels = row_action_labels(page, row_with(groups, "Field Laptops"))
            require(t(lang, "Delete") in labels,
                    f"{label}: operator device-group delete action missing: {labels}")
        else:
            require(buttons == [t(lang, "Refresh")],
                    f"{label}: auditor device-group header actions changed: {buttons}")
            require(groups.locator("tbody tr .row-actions > .el-button").count() == 0 and
                    groups.locator("tbody tr .row-actions__trigger").count() == 0,
                    f"{label}: auditor device-group rows rendered mutation actions")
    elif view == "audit":
        audit = page.locator(".org-audit")
        expect(audit.locator(".org-audit__notice")).to_contain_text(
            t(lang, "OrgAuditReadOnlyNotice"))
    elif view == "license":
        require(page.locator(".org-license").locator("input, select, textarea").count() == 0,
                f"{label}: license rendered editable controls")


def check_role_matrix(browser, actor, width, height, lang, theme, output, report, *, views):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state(actor)
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        for index, view in enumerate(views):
            route = ROLE_ROUTES[view]
            if index == 0:
                goto(page, route)
            else:
                spa(page, route)
            wait_role_view(page, lang, view)
            label = f"stage6-{suffix}-{actor}-{view}"
            assert_localized_ui(page, lang, label)
            assert_role_view(page, actor, view, lang, label)
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
                label=label, route=route, view=view, tab="login" if view == "audit" else None,
                dialog=None, variant=actor, width=width, height=height, lang=lang,
                theme=theme, root_selector={
                    "home": ".org-home", "users": ".org-users", "devices": ".org-devices",
                    "device-groups": ".org-device-groups", "audit": ".org-audit",
                    "license": ".org-license",
                }[view],
            )
            if view in ("users", "devices", "device-groups", "audit"):
                rows = 5 if view == "users" else 2 if view == "audit" else 3
                validate_workspace(record, expect_header=True, expect_filter=True,
                                   expect_table=True, rows=rows, expect_footer=True)
                exercise_table_scroll(page, {
                    "users": ".org-users", "devices": ".org-devices",
                    "device-groups": ".org-device-groups",
                    "audit": ".org-audit .el-tab-pane:visible",
                }[view], record)
            else:
                validate_workspace(record, expect_header=True)
        if width > 768:
            routes = page.locator(".app-left [data-menu-route]").evaluate_all(
                "els => els.map(el => el.dataset.menuRoute)")
            expected_org = (["OrgHome", "OrgUsers", "OrgDevices", "OrgDeviceGroups", "OrgLicense"]
                            if actor == "org_operator" else
                            ["OrgHome", "OrgUsers", "OrgDevices", "OrgDeviceGroups",
                             "OrgAudit", "OrgLicense"])
            require([name for name in routes if name.startswith("Org")] == expected_org,
                    f"{suffix} {actor}: org menu changed: {routes}")
            require("OrganizationList" not in routes and "AdminOrganizations" not in routes,
                    f"{suffix} {actor}: org role received global management menu: {routes}")
            expect(page.locator(".app-header .org-switcher")).to_have_count(0)
            expect(page.locator(".org-badge")).to_contain_text("Acme Health")
        assert_org_query_policy(state, f"role {actor} {suffix}")
        require(not errors, f"role {suffix} {actor} pageerror {errors}")
        print(f"PASS stage6 role {actor} {suffix} ({len(views)} views)", flush=True)


def assert_org_query_policy(state, label):
    state.assert_query_policy()
    org_requests = [req for req in state.requests if req["path"].startswith("org/")]
    require(all("org_id" not in req["query"] for req in org_requests),
            f"{label}: org principal sent org_id on an org request")
    require(not [req for req in state.requests if req["path"].startswith("organization/")],
            f"{label}: org principal called global organization management APIs")


def check_expired_matrix(browser, width, height, lang, theme, output, report, *, views,
                         actor="org_admin"):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state(actor, license_state="expired")
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        for index, view in enumerate(views):
            route = ROLE_ROUTES[view]
            if index == 0:
                goto(page, route)
            else:
                spa(page, route)
            label = f"stage6-{suffix}-expired-{view}"
            banner = page.locator(".org-license-banner")
            if view == "home":
                home = page.locator(".org-home")
                expect(home).to_be_visible()
                expect(home).to_have_attribute("aria-busy", "false")
                expect(home.locator(".org-stat-value")).to_have_count(6)
                expect(home.locator(".org-stat-value").last).to_have_text("3")
                expect(home.locator(".el-alert--error")).to_contain_text(
                    t(lang, "OrgHomeLicenseExpiredAlert"))
                expect(banner).to_have_count(0)
                root, root_selector = home, ".org-home"
                validate_kwargs = {"expect_header": True}
            elif view == "license":
                license_view = page.locator(".org-license")
                expect(license_view).to_be_visible()
                expect(license_view).to_have_attribute("aria-busy", "false")
                expect(license_view.locator(".org-quota-table tbody tr")).to_have_count(4)
                expect(license_view).to_contain_text(t(lang, "LicenseStateExpired"))
                expect(license_view).to_contain_text(t(lang, "LicenseWarningExpired"))
                expect(license_view.locator(".el-alert--error")).to_be_visible()
                expect(banner).to_have_count(0)
                root, root_selector = license_view, ".org-license"
                validate_kwargs = {"expect_header": True}
            else:
                if view == "users":
                    root = wait_users(page, lang)
                    root_selector = ".org-users"
                    validate_kwargs = {"expect_header": True, "expect_filter": True,
                                       "expect_table": True, "rows": 5, "expect_footer": True}
                elif view == "user-edit":
                    form = wait_user_form(page, lang, "OrgUserEdit", editing=True)
                    expect(page.locator(".org-user-form-page .el-alert--error")).to_have_count(0)
                    root = page.locator(".org-user-form-page")
                    root_selector = ".org-user-form-page"
                    validate_kwargs = {"expect_header": True, "expect_form": True}
                elif view == "devices":
                    root = wait_devices(page, lang)
                    root_selector = ".org-devices"
                    validate_kwargs = {"expect_header": True, "expect_filter": True,
                                       "expect_table": True, "rows": 3, "expect_footer": True}
                elif view == "device-groups":
                    root = wait_device_groups(page, lang)
                    root_selector = ".org-device-groups"
                    validate_kwargs = {"expect_header": True, "expect_filter": True,
                                       "expect_table": True, "rows": 3, "expect_footer": True}
                elif view == "audit":
                    root = wait_audit_tab(page, lang, "login")
                    root_selector = ".org-audit"
                    validate_kwargs = {"expect_header": True, "expect_filter": True,
                                       "expect_table": True, "rows": 2, "expect_footer": True}
                else:
                    raise AssertionError(f"unknown expired view {view}")
                expect(banner).to_be_visible()
                expect(banner).to_have_attribute("role", "alert")
                expect(banner).to_contain_text(t(lang, "OrgHomeLicenseExpiredAlert"))
                link = banner.locator(".org-license-banner__link")
                expect(link).to_have_text(t(lang, "OrgHomeOpenLicense"))
                href = link.get_attribute("href") or ""
                require("/org/license" in href, f"{label}: banner link lost license target: {href}")
                if actor == "org_admin":
                    require("org_id" not in href, f"{label}: org_admin banner link carried org_id: {href}")
                require(root.locator(".el-alert--error").count() == 0,
                        f"{label}: duplicate local expired alert remained")
            assert_localized_ui(page, lang, label)
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
                label=label, route=route, view=view, tab="login" if view == "audit" else None,
                dialog=None, variant="expired-license", width=width, height=height,
                lang=lang, theme=theme, root_selector=root_selector,
            )
            if view in ("users", "user-edit", "devices", "device-groups", "audit"):
                validate_kwargs["expect_banner"] = True
            validate_workspace(record, **validate_kwargs)
            if view in ("users", "devices", "device-groups", "audit"):
                exercise_table_scroll(page, root_selector, record)
        assert_org_query_policy(state, f"expired {suffix}")
        require(not errors, f"expired {suffix} pageerror {errors}")
        print(f"PASS stage6 expired banner {suffix} ({len(views)} views)", flush=True)


def check_gate_matrix(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = management_state()
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        goto(page, f"/org/users?org_id={ORG_DISABLED_ID}")
        gate = page.locator(".org-context-state")
        expect(gate).to_be_visible()
        expect(gate).to_have_attribute("data-state", "invalid")
        expect(gate).to_contain_text(t(lang, "OrgContextInvalidTitle"))
        expect(gate).to_contain_text(t(lang, "OrgContextDisabledHelp"))
        manage = gate.get_by_role("button", name=t(lang, "OrgContextManageOrganizations"), exact=True)
        expect(manage).to_be_visible()
        expect(gate.get_by_role("button", name=t(lang, "Retry"), exact=True)).to_be_visible()
        require(not state.requests_for("org/current"),
                f"gate {suffix}: known disabled organization called org/current")
        assert_localized_ui(page, lang, f"stage6-{suffix}-gate-disabled")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-gate-disabled", route=f"/org/users?org_id={ORG_DISABLED_ID}",
            view="gate-disabled", tab=None, dialog=None, variant="global_admin",
            width=width, height=height, lang=lang, theme=theme, root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)
        require(record["orgContext"]["control"] == 1 and record["orgContext"]["switcher"] == 1,
                f"gate {suffix}: unexpected org header controls {record['orgContext']}")
        state.assert_query_policy()
        require(not errors, f"gate {suffix} pageerror {errors}")
        print(f"PASS stage6 disabled-org gate {suffix}", flush=True)


def check_login_disabled_matrix(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state("org_admin")
    state.organizations[0]["status"] = 0
    with browser_page(browser, state, width, height, lang, theme, token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        card.locator('input[autocomplete="username"]').fill("org.admin")
        card.locator('input[autocomplete="current-password"]').fill("fixture-password")
        card.locator('button[type="submit"]').click()
        alert = card.locator(".login-alert")
        expect(alert).to_be_visible()
        expect(alert).to_have_attribute("role", "alert")
        expect(alert).to_contain_text(t(lang, "LoginOrganizationDisabled"))
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                f"login disabled {suffix}: rejection created a token")
        assert_localized_ui(page, lang, f"stage6-{suffix}-login-disabled-org")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-login-disabled-org", route="/login",
            view="login-disabled", tab=None, dialog=None, variant="disabled-org",
            width=width, height=height, lang=lang, theme=theme, root_selector=".login-card",
        )
        validate_simple(record)
        state.assert_query_policy()
        require(not errors, f"login disabled {suffix} pageerror {errors}")
        print(f"PASS stage6 login disabled-org alert {suffix}", flush=True)


def check_login_enrollment_matrix(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state("org_admin", login_enrollment_required=True)
    with browser_page(browser, state, width, height, lang, theme, token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        card.locator('input[autocomplete="username"]').fill("org.admin")
        card.locator('input[autocomplete="current-password"]').fill("fixture-password")
        card.locator('button[type="submit"]').click()
        alert = card.locator(".el-alert")
        expect(alert).to_be_visible()
        expect(alert).to_contain_text(t(lang, "MFAEnrollmentRequired"))
        expect(card.locator("img[alt='TOTP QR']")).to_be_visible()
        expect(form_item(card, t(lang, "MFAManualSecret")).locator("input")).to_have_value(
            "JBSWY3DPEHPK3PXP")
        expect(card.locator('input[autocomplete="one-time-code"]')).to_be_visible()
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                f"login enrollment {suffix}: challenge created a token")
        assert_localized_ui(page, lang, f"stage6-{suffix}-login-enroll")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-login-enroll", route="/login", view="login-enroll",
            tab=None, dialog=None, variant="org-admin-enrollment", width=width, height=height,
            lang=lang, theme=theme, root_selector=".login-card",
        )
        validate_simple(record)
        state.assert_query_policy()
        require(not errors, f"login enrollment {suffix} pageerror {errors}")
        print(f"PASS stage6 login org-admin enrollment {suffix}", flush=True)


def check_mfa_warning_matrix(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state("org_admin")
    state.set_mfa_status({"required": False, "enabled": True, "configured": True})
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        goto(page, "/org")
        wait_home(page, lang)
        warning = page.locator(".mfa-warning")
        expect(warning).to_be_visible()
        expect(warning).to_contain_text(t(lang, "MFASecurityWarning"))
        expect(warning).to_contain_text(t(lang, "MFAOrgAdminPolicyOff"))
        require(t(lang, "MFAAdminPolicyOff") not in warning.inner_text(),
                f"mfa warning {suffix}: org_admin used global administrator wording")
        assert_localized_ui(page, lang, f"stage6-{suffix}-mfa-warning")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-mfa-warning", route="/org", view="home", tab=None,
            dialog=None, variant="org_admin-mfa-warning", width=width, height=height,
            lang=lang, theme=theme, root_selector=".org-home",
        )
        validate_workspace(record, expect_header=True, expect_mfa_warning=True)
        state.assert_query_policy()
        require(not errors, f"mfa warning {suffix} pageerror {errors}")
        print(f"PASS stage6 org-admin MFA warning {suffix}", flush=True)


def check_myinfo_org_mfa_matrix(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    state = org_state("org_admin")
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        goto(page, "/my/info")
        profile = page.locator(".profile-page")
        expect(profile).to_be_visible()
        settings = page.locator(".mfa-settings")
        expect(settings).to_be_visible()
        expect(settings).to_contain_text(t(lang, "MFAOrgAdminRequired"))
        require(settings.get_by_role("button", name=t(lang, "MFADisable"), exact=True).count() == 0,
                f"myinfo {suffix}: required org_admin MFA exposed disable")
        expect(page.locator(".mfa-warning")).to_have_count(0)
        assert_localized_ui(page, lang, f"stage6-{suffix}-myinfo-mfa")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-myinfo-mfa", route="/my/info", view="my-info", tab=None,
            dialog=None, variant="org_admin-required", width=width, height=height,
            lang=lang, theme=theme, root_selector=".profile-page",
        )
        validate_preserved_measure_view(record)
        state.assert_query_policy()
        require(not errors, f"myinfo org_admin mfa {suffix} pageerror {errors}")
        print(f"PASS stage6 org-admin MyInfo MFA {suffix}", flush=True)


def check_product_settings_org_matrix(browser, width, height, lang, theme, output, report):
    suffix = f"{width}x{height}-{lang}-{theme}"
    data = visual_settings_org_enabled()
    state = OrgMockAPI("global_admin", override={"config/product_settings": data})
    with browser_page(browser, state, width, height, lang, theme) as (page, errors):
        goto(page, "/admin/server/config")
        root = page.locator(".server-config")
        expect(root).to_be_visible()
        editor = page.locator(".product-settings")
        expect(editor).to_be_visible()
        expect(editor).to_have_attribute("aria-busy", "false")
        editor.get_by_role("tab", name=t(lang, "ProductSecurity"), exact=False).click()
        panel = editor.locator('[role="tabpanel"]:visible')
        expect(panel).to_be_visible()
        expect(panel.locator(".setting-row")).to_have_count(6)
        expect(page.locator(".product-settings .setting-row")).to_have_count(len(data["settings"]))
        mfa_row = panel.locator(".setting-row").filter(
            has=page.locator("label.setting-label", has_text=t(lang, "ProductOrgAdminMFA")))
        expect(mfa_row).to_be_visible()
        expect(mfa_row).to_contain_text(t(lang, "ProductOrgAdminMFAHelp"))
        expect(mfa_row.get_by_role("switch", name=t(lang, "ProductOrgAdminMFA"))).to_have_count(1)
        registration_row = panel.locator(".setting-row").filter(
            has=page.locator("label.setting-label", has_text=t(lang, "ProductRegistration")))
        expect(registration_row).to_be_visible()
        expect(registration_row).to_contain_text(t(lang, "ProductRegistrationOrgClosed"))
        require(t(lang, "ProductRegistrationHelp") not in registration_row.inner_text(),
                f"product settings {suffix}: org-enabled registration showed flag-off help")
        assert_localized_ui(page, lang, f"stage6-{suffix}-product-settings-org")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
            label=f"stage6-{suffix}-product-settings-org", route="/admin/server/config",
            view="product-settings", tab=None, dialog=None, variant="flag-on",
            width=width, height=height, lang=lang, theme=theme, root_selector=".server-config",
        )
        validate_workspace(record, expect_header=True)
        state.assert_query_policy()
        require(not errors, f"product settings org {suffix} pageerror {errors}")
        print(f"PASS stage6 org-enabled product settings {suffix}", flush=True)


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
        expect(users).to_contain_text(t(lang, "OrgRoleAuditor"))
        expect(users).to_contain_text(t(lang, "OrgRoleOperator"))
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
        role_item = form_item(form, t(lang, "OrgUserRoleColumn"))
        expect(role_item).to_contain_text(t(lang, "OrgRoleMember"))
        expect(role_item.locator(".el-select__wrapper")).to_be_visible()
        expect(role_item).to_contain_text(t(lang, "OrgRoleMemberHelp"))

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
        rows = root.locator(".product-settings .setting-row")
        expect(rows).to_have_count(len(visual_settings()["settings"]))
        expect(root.get_by_text(t(lang, "ProductOrgAdminMFA"), exact=True)).to_have_count(0)
        registration_row = rows.filter(
            has=page.locator("label.setting-label", has_text=t(lang, "ProductRegistration")))
        expect(registration_row).to_have_count(1)
        registration_text = registration_row.text_content() or ""
        require(t(lang, "ProductRegistrationHelp") in registration_text,
                f"{spec['key']}: flag-off registration help missing")
        require(t(lang, "ProductRegistrationOrgClosed") not in registration_text,
                f"{spec['key']}: flag-off registration showed org closed help")
    elif key == "my-info":
        expect(root.locator(".page-header h1")).to_have_text(t(lang, spec["title"]))
        expect(root.locator(".mfa-settings")).to_be_visible()
        expect(root.locator(".mfa-settings")).to_contain_text(t(lang, "MFAAdminRequired"))
        expect(root.locator(".mfa-warning")).to_have_count(0)


def validate_global_record(record, spec, revision):
    label = record["label"]
    require(record["pageOverflowFlag"] is False, f"{label}: page horizontal overflow {record['document']}")
    workspace = record["workspace"]
    require(workspace is not None and workspace["mainOverflow"] <= 1,
            f"{label}: main horizontal overflow {workspace}")
    content = record["contentBounds"]
    require(content is not None and content["width"] > 0, f"{label}: missing global view bounds")
    if spec is not None and spec.get("key") == "my-info":
        expected = min(760, workspace["contentWidth"])
        require(abs(content["left"] - workspace["contentLeft"]) <= 2 and
                abs(content["width"] - expected) <= 2 and
                record["contentMaxWidth"] == "760px",
                f"{label}: preserved MyInfo 760px measure changed content={content} "
                f"max-width={record['contentMaxWidth']}")
    else:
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
            "OrgHome" not in record["sidebar"]["routes"] and
            "OrganizationList" not in record["sidebar"]["routes"] and
            "AdminOrganizations" not in record["sidebar"]["groups"],
            f"{label}: flag-off rendered organization or organizations menu {record['sidebar']}")
    require(record["tagStrip"]["visible"] and record["tagStrip"]["count"] >= 1 and
            record["tagStrip"]["bounds"]["width"] > 0,
            f"{label}: tag strip missing {record['tagStrip']}")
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
                    if spec["key"] != "my-info":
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
        require(base["tagStrip"]["visible"] and head["tagStrip"]["visible"],
                f"{label}: tag strip presence differs base={base['tagStrip']} head={head['tagStrip']}")
        require(base["tagStrip"]["count"] == head["tagStrip"]["count"],
                f"{label}: tag strip count differs base={base['tagStrip']} head={head['tagStrip']}")
        tag_height_delta = (head["tagStrip"]["bounds"]["height"] -
                            base["tagStrip"]["bounds"]["height"])
        require(abs(tag_height_delta) <= 2,
                f"{label}: tag strip height changed by {tag_height_delta}")
        top_delta = head["workspace"]["bounds"]["top"] - base["workspace"]["bounds"]["top"]
        require(abs(top_delta) <= 2,
                f"{label}: global main top shifted unexpectedly by {top_delta}")
        require(base["sidebar"]["groups"] == head["sidebar"]["groups"] and
                base["sidebar"]["routes"] == head["sidebar"]["routes"],
                f"{label}: flag-off menu routes changed base={base['sidebar']} head={head['sidebar']}")
        require(base["orgContext"] == head["orgContext"],
                f"{label}: flag-off org header controls changed")
        comparisons.append({
            "type": "flag_off_global",
            "label": label,
            "route": head["route"],
            "width": head["viewport"]["width"],
            "lang": head["lang"],
            "theme": head["theme"],
            "horizontalDeltas": deltas,
            "mainTopDelta": round(top_delta, 2),
            "tagStripHeightDelta": round(tag_height_delta, 2),
            "tagStripEqual": True,
            "menuRoutesEqual": True,
            "orgControlsHidden": True,
            "tagStripBase": base["tagStrip"],
            "tagStripHead": head["tagStrip"],
        })


def require_rect_deltas(label, name, base_rect, head_rect, *, left_width_only=False):
    require((base_rect is None) == (head_rect is None),
            f"{label}: {name} presence differs base={base_rect} head={head_rect}")
    if base_rect is None:
        return {"left": 0.0, "width": 0.0}
    dx = head_rect["left"] - base_rect["left"]
    dw = head_rect["width"] - base_rect["width"]
    require(abs(dx) <= 2 and abs(dw) <= 2,
            f"{label}: non-intentional {name} horizontal geometry shift base={base_rect} head={head_rect}")
    if not left_width_only:
        dt = head_rect.get("top", 0) - base_rect.get("top", 0)
        dh = head_rect.get("height", 0) - base_rect.get("height", 0)
        require(abs(dt) <= 2 and abs(dh) <= 2,
                f"{label}: non-intentional {name} vertical geometry shift base={base_rect} head={head_rect}")
        return {"left": round(dx, 2), "width": round(dw, 2),
                "top": round(dt, 2), "height": round(dh, 2)}
    return {"left": round(dx, 2), "width": round(dw, 2)}


def run_admin_mfa_comparison(browser, revision, output, report):
    prefix = prefix_for(revision)
    dist = HEAD_DIST if revision == "head" else BASE_DIST
    for width, height, lang, theme in GLOBAL_CONTEXTS:
        suffix = f"{width}x{height}-{lang}-{theme}"
        state = global_state()
        state.set_mfa_status({"required": False, "enabled": True, "configured": True},
                             subject="admin")
        with browser_page(browser, state, width, height, lang, theme) as (page, errors):
            goto(page, "/dashboard", revision=revision)
            global_ready(page, {"key": "dashboard", "route": "/dashboard",
                                "root": ".dashboard", "title": "Dashboard"}, lang)
            warning = page.locator(".mfa-warning")
            expect(warning).to_be_visible()
            expect(warning).to_contain_text(t(lang, "MFASecurityWarning"))
            expect(warning).to_contain_text(t(lang, "MFAAdminPolicyOff"))
            if lang in ("ru", "zh-CN") and revision == "head":
                assert_localized_ui(page, lang, f"global-admin-mfa-{suffix}")
            record = record_capture(
                page, output, report, revision=revision, dist_path=dist, kind="global-mfa",
                label=f"{suffix}-admin-mfa-warning", route="/dashboard",
                view="admin-mfa-warning", tab=None, dialog=None, variant=revision,
                width=width, height=height, lang=lang, theme=theme, root_selector=".dashboard",
            )
            validate_global_record(record, None, revision)
            require(record["mfaWarning"] is not None,
                    f"admin mfa warning {revision} {suffix}: warning not measured")
            require(record["mfaWarning"]["text"] and
                    t(lang, "MFAAdminPolicyOff") in record["mfaWarning"]["text"],
                    f"admin mfa warning {revision} {suffix}: text changed "
                    f"{record['mfaWarning']['text']}")
            require(not errors, f"admin mfa warning {revision} {suffix}: pageerror {errors}")
            print(f"PASS global admin MFA warning {revision} {suffix}", flush=True)


def compare_admin_mfa_records(report, comparisons):
    index = {}
    for record in report:
        if record["kind"] != "global-mfa":
            continue
        index[(record["label"], record["revision"])] = record
    for label in sorted({key for key, _ in index
                         if (key, "base") in index and (key, "head") in index}):
        base = index[(label, "base")]
        head = index[(label, "head")]
        deltas = {}
        for name, getter in [
            ("content", lambda r: r["contentBounds"]),
            ("workspace", lambda r: {"left": r["workspace"]["contentLeft"],
                                     "width": r["workspace"]["contentWidth"]}),
            ("sidebar", lambda r: r["sidebar"]["bounds"]),
            ("mfaWarning", lambda r: r["mfaWarning"]["bounds"] if r["mfaWarning"] else None),
        ]:
            deltas[name] = require_rect_deltas(label, name, getter(base), getter(head),
                                               left_width_only=True)
        top_delta = head["workspace"]["bounds"]["top"] - base["workspace"]["bounds"]["top"]
        require(abs(top_delta) <= 2,
                f"{label}: admin MFA dashboard main top delta {top_delta}")
        require(base["pageOverflowFlag"] is False and head["pageOverflowFlag"] is False,
                f"{label}: admin MFA page overflow differs")
        require(base["mfaWarning"]["text"] == head["mfaWarning"]["text"],
                f"{label}: admin MFA warning wording changed base={base['mfaWarning']['text']} "
                f"head={head['mfaWarning']['text']}")
        require(base["sidebar"]["groups"] == head["sidebar"]["groups"] and
                base["sidebar"]["routes"] == head["sidebar"]["routes"],
                f"{label}: flag-off admin MFA menu routes changed")
        comparisons.append({
            "type": "admin_mfa_warning",
            "label": label,
            "horizontalDeltas": deltas,
            "mainTopDelta": round(top_delta, 2),
            "warningTextEqual": True,
            "menuRoutesEqual": True,
        })
        print(f"PASS compare admin MFA warning base/head {label}", flush=True)


def validate_flagon_shell_record(record, revision):
    label = record["label"]
    require(record["pageOverflowFlag"] is False,
            f"{label}: page horizontal overflow {record['document']}")
    workspace = record["workspace"]
    require(workspace is not None and workspace["mainOverflow"] <= 1,
            f"{label}: main horizontal overflow {workspace}")
    content = record["contentBounds"]
    require(content is not None and content["width"] > 0,
            f"{label}: missing flag-on shell view bounds")
    require(abs(content["left"] - workspace["contentLeft"]) <= 2 and
            abs(content["width"] - workspace["contentWidth"]) <= 2,
            f"{label}: flag-on view does not fill workspace content={content} workspace={workspace}")
    if record["pageHeader"] is not None:
        bounds = record["pageHeader"]["bounds"]
        require(bounds["left"] >= workspace["contentLeft"] - 1 and
                bounds["right"] <= workspace["contentLeft"] + workspace["contentWidth"] + 1,
                f"{label}: flag-on page header escapes workspace {bounds}")
    context = record["orgContext"]
    if record["viewport"]["width"] > 768:
        require(context["switcher"] >= 1,
                f"{label}: flag-on global admin switcher missing {context}")
    sidebar = record["sidebar"]
    routes = sidebar["routes"]
    groups = sidebar["groups"]
    require("MenuOrganization" in groups and "OrgHome" in routes and
            "OrgUsers" in routes and "OrgDevices" in routes,
            f"{label}: flag-on org portal menu missing {sidebar}")
    if revision == "head":
        require("OrganizationList" in routes,
                f"{label}: head flag-on Organizations menu route missing {routes}")
        require(routes.index("UserGroup") < routes.index("OrganizationList") <
                routes.index("UserAddressBookName"),
                f"{label}: Organizations menu placement changed {routes}")
    elif "OrganizationList" in routes:
        # The single-child AdminOrganizations section collapses to its
        # OrganizationList menu item, so the menu group is not always present.
        require(routes.index("UserGroup") < routes.index("OrganizationList") <
                routes.index("UserAddressBookName"),
                f"{label}: base Organizations menu placement changed {routes}")
    else:
        require("AdminOrganizations" not in groups,
                f"{label}: base rendered AdminOrganizations group without Organizations menu {sidebar}")
    mark(record, noPageOverflow=True, workspaceFill=True, flagOnOrgMenu=True,
         organizationsMenuPresent="OrganizationList" in routes)


def run_flagon_shell_revision(browser, revision, output, report):
    prefix = prefix_for(revision)
    dist = HEAD_DIST if revision == "head" else BASE_DIST
    for width, height, lang, theme in GLOBAL_CONTEXTS:
        suffix = f"{width}x{height}-{lang}-{theme}"
        state = global_state()
        state.set_actor("global_admin")
        with browser_page(browser, state, width, height, lang, theme) as (page, errors):
            goto(page, "/dashboard", revision=revision)
            global_ready(page, {"key": "dashboard", "route": "/dashboard",
                                "root": ".dashboard", "title": "Dashboard"}, lang)
            routes = page.locator(".app-left [data-menu-route]").evaluate_all(
                "els => els.map(el => el.dataset.menuRoute)")
            groups = page.locator(".app-left [data-menu-group]").evaluate_all(
                "els => els.map(el => el.dataset.menuGroup)")
            require("OrgHome" in routes and "MenuOrganization" in groups,
                    f"flag-on shell {revision} {suffix}: org portal menu missing "
                    f"routes={routes} groups={groups}")
            organizations_menu = "OrganizationList" in routes
            if revision == "head":
                require(organizations_menu,
                        f"flag-on shell head {suffix}: Organizations menu route missing {routes}")
            if revision == "head" or organizations_menu:
                menu = page.locator(".app-left [data-menu-route='OrganizationList']")
                expect(menu).to_have_count(1)
                if width > 768:
                    expect(menu).to_be_visible()
                label = menu.evaluate("el => (el.textContent || '').replace(/\\s+/g, ' ').trim()")
                require(label == t(lang, "Organizations"),
                        f"flag-on shell {revision} {suffix}: Organizations menu label "
                        f"{label!r} != {t(lang, 'Organizations')!r}")
            if lang in ("ru", "zh-CN") and revision == "head":
                assert_localized_ui(page, lang, f"flag-on-shell-{suffix}")
            record = record_capture(
                page, output, report, revision=revision, dist_path=dist, kind="global-shell",
                label=f"{suffix}-shell-flagon", route="/dashboard", view="shell", tab=None,
                dialog=None, variant=revision, width=width, height=height, lang=lang,
                theme=theme, root_selector=".dashboard",
            )
            validate_flagon_shell_record(record, revision)
            state.assert_query_policy()
            require(not errors, f"flag-on shell {revision} {suffix}: pageerror {errors}")
            print(f"PASS flag-on shell {revision} {suffix}", flush=True)


def compare_flagon_shell_records(report, comparisons):
    index = {}
    for record in report:
        if record["kind"] != "global-shell":
            continue
        index[(record["label"], record["revision"])] = record
    for label in sorted({key for key, _ in index
                         if (key, "base") in index and (key, "head") in index}):
        base = index[(label, "base")]
        head = index[(label, "head")]
        deltas = {}
        for name, getter in [
            ("content", lambda r: r["contentBounds"]),
            ("workspace", lambda r: {"left": r["workspace"]["contentLeft"],
                                     "width": r["workspace"]["contentWidth"]}),
            ("sidebar", lambda r: r["sidebar"]["bounds"]),
            ("switcher", lambda r: r["orgContext"].get("switcherBounds")),
        ]:
            deltas[name] = require_rect_deltas(label, name, getter(base), getter(head),
                                               left_width_only=True)
        top_delta = head["workspace"]["bounds"]["top"] - base["workspace"]["bounds"]["top"]
        require(abs(top_delta) <= 2,
                f"{label}: flag-on shell main top delta {top_delta}")
        require(base["pageOverflowFlag"] is False and head["pageOverflowFlag"] is False,
                f"{label}: flag-on shell page overflow differs")
        base_routes = list(base["sidebar"]["routes"])
        head_routes = list(head["sidebar"]["routes"])
        require("OrganizationList" in head_routes,
                f"{label}: flag-on head Organizations menu route missing head={head_routes}")
        base_has_organizations_menu = "OrganizationList" in base_routes
        if base_has_organizations_menu:
            require(base_routes == head_routes,
                    f"{label}: flag-on menu routes differ with base Organizations menu present: "
                    f"base={base_routes} head={head_routes}")
            require(base_routes.index("UserGroup") < base_routes.index("OrganizationList") <
                    base_routes.index("UserAddressBookName"),
                    f"{label}: base flag-on Organizations menu placement changed {base_routes}")
            intentional_difference = (
                "none: base bundle already includes the Organizations section; menu routes match"
            )
        else:
            require(base_routes == [route for route in head_routes
                                    if route != "OrganizationList"],
                    f"{label}: flag-on menu route diff beyond Organizations: "
                    f"base={base_routes} head={head_routes}")
            intentional_difference = (
                "head adds OrganizationList (Organizations section) after "
                "UsersAndGroups; all other menu routes and geometry match"
            )
        require(head_routes.index("UserGroup") < head_routes.index("OrganizationList") <
                head_routes.index("UserAddressBookName"),
                f"{label}: flag-on Organizations menu placement changed")
        require(base["sidebar"]["groups"] == head["sidebar"]["groups"],
                f"{label}: flag-on sidebar sections changed base={base['sidebar']['groups']} "
                f"head={head['sidebar']['groups']}")
        comparisons.append({
            "type": "flag_on_shell",
            "label": label,
            "horizontalDeltas": deltas,
            "mainTopDelta": round(top_delta, 2),
            "intentionalDifference": intentional_difference,
            "menuRoutesEqualExceptOrganizations": True,
        })
        print(f"PASS compare flag-on shell base/head {label}", flush=True)


def run_login_global_revision(browser, revision, output, report):
    prefix = prefix_for(revision)
    dist = HEAD_DIST if revision == "head" else BASE_DIST
    for width, height, lang, theme in GLOBAL_CONTEXTS:
        suffix = f"{width}x{height}-{lang}-{theme}"
        state = global_state()
        with browser_page(browser, state, width, height, lang, theme, token=None) as (page, errors):
            goto(page, "/login", revision=revision)
            card = login_card(page)
            expect(card.locator('input[autocomplete="username"]')).to_be_visible()
            expect(card.locator('input[autocomplete="current-password"]')).to_be_visible()
            expect(page.locator(".app-main")).to_have_count(0)
            require(page.evaluate("localStorage.getItem('access_token')") is None,
                    f"login global {revision} {suffix}: unexpected token")
            if lang in ("ru", "zh-CN") and revision == "head":
                assert_localized_ui(page, lang, f"global-login-{suffix}")
            record = record_capture(
                page, output, report, revision=revision, dist_path=dist, kind="global-login",
                label=f"{suffix}-login", route="/login", view="login", tab=None,
                dialog=None, variant=revision, width=width, height=height, lang=lang,
                theme=theme, root_selector=".login-card",
            )
            validate_simple(record)
            require(not errors, f"global login {revision} {suffix}: pageerror {errors}")
            print(f"PASS global login page {revision} {suffix}", flush=True)


def compare_login_records(report, comparisons):
    index = {}
    for record in report:
        if record["kind"] != "global-login":
            continue
        index[(record["label"], record["revision"])] = record
    for label in sorted({key for key, _ in index
                         if (key, "base") in index and (key, "head") in index}):
        base = index[(label, "base")]
        head = index[(label, "head")]
        deltas = require_rect_deltas(label, "loginCard", base["contentBounds"],
                                     head["contentBounds"])
        require(base["pageOverflowFlag"] is False and head["pageOverflowFlag"] is False,
                f"{label}: login page overflow differs")
        require(base["document"]["scrollHeight"] == head["document"]["scrollHeight"],
                f"{label}: login page document height changed "
                f"base={base['document']} head={head['document']}")
        comparisons.append({
            "type": "login_page",
            "label": label,
            "contentDeltas": deltas,
            "pageOverflowFlag": False,
            "documentHeightEqual": True,
        })
        print(f"PASS compare login page base/head {label}", flush=True)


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
        ("org_admin", "/org"), ("org_operator", "/org"), ("org_auditor", "/org"),
        ("org_member", "/my/info"),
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
        before_org = len([req for req in state.requests if req["path"].startswith("org/")])
        before_current = len(state.requests_for("org/current"))
        goto(page, "/org/users")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "select")
        expect(gate).to_contain_text(t("en", "OrgContextSelectTitle"))
        expect(gate).to_contain_text(t("en", "OrgContextSelectHelp"))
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
        require(len([req for req in state.requests if req["path"].startswith("org/")]) == before_org,
                "selection gate called an org data endpoint")
        expect(page.locator(".login-card")).to_have_count(0)

        for raw, expected_help in (("abc", "OrgContextInvalidHelp"), ("99", "OrgContextInvalidHelp")):
            spa(page, f"/org/users?org_id={raw}")
            expect(gate).to_have_attribute("data-state", "invalid")
            expect(gate).to_contain_text(t("en", "OrgContextInvalidTitle"))
            expect(gate).to_contain_text(t("en", expected_help))
            expect(gate.get_by_role("button", name=t("en", "OrgContextManageOrganizations"),
                                    exact=True)).to_have_count(0)
            if raw == "abc":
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
        expect(gate).to_contain_text(t("en", "OrgContextDisabledHelp"))
        manage = gate.get_by_role("button", name=t("en", "OrgContextManageOrganizations"),
                                  exact=True)
        expect(manage).to_be_visible()
        require(len(state.requests_for("org/current")) == before_current,
                "known disabled organization gate called org/current")
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-gate-disabled-org-1280x800-en-light",
            route=f"/org/users?org_id={ORG_DISABLED_ID}", view="gate-disabled-org",
            tab=None, dialog=None, width=1280, height=800, lang="en", theme="light",
            root_selector=".org-context-state",
        )
        validate_workspace(record, expect_header=False)
        require(not state.requests_for("logout"), "gate signed out unexpectedly")
        manage.click()
        wait_path(page, "/admin/organizations")
        _, query, _ = hash_route(page)
        require("org_id" not in query, f"management link kept org_id: {query}")
        management_ready(page, "en", rows=5, total=5)
        require(len(state.requests_for("org/current")) == before_current,
                "management link triggered org context data")

        state.fail["org/current"] = (403, "NoAccess")
        spa(page, "/org/users?org_id=2")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenTitle"))
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenHelp"))
        expect(gate.get_by_role("button", name=t("en", "OrgContextManageOrganizations"),
                                exact=True)).to_have_count(0)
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
            "states": ["select", "invalid-abc", "invalid-unknown", "disabled-with-manage-link",
                       "forbidden"],
            "management_link": "/admin/organizations", "session_retained": True,
        })

    disabled = org_state("org_admin")
    disabled.organizations[0]["status"] = 0
    with browser_page(browser, disabled, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/org")
        gate = page.locator(".org-context-state")
        expect(gate).to_have_attribute("data-state", "forbidden")
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenTitle"))
        expect(gate).to_contain_text(t("en", "OrgContextForbiddenHelp"))
        expect(gate.get_by_role("button", name=t("en", "OrgContextManageOrganizations"),
                                exact=True)).to_have_count(0)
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
                          "state": "forbidden", "session_retained": True,
                          "management_link": None})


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
            expect(page.locator(".org-license-banner")).to_have_count(0)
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
            banner = page.locator(".org-license-banner")
            expect(banner).to_be_visible()
            expect(banner).to_have_attribute("role", "alert")
            expect(banner).to_contain_text(t(lang, "OrgHomeLicenseExpiredAlert"))
            link = banner.locator(".org-license-banner__link")
            expect(link).to_have_text(t(lang, "OrgHomeOpenLicense"))
            href = link.get_attribute("href") or ""
            require("/org/license" in href and "org_id" not in href,
                    f"expired users banner link changed: {href}")
            expect(users.locator(".el-alert--error")).to_have_count(0)
            assert_localized_ui(page, lang, f"expired-users-{suffix}")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-expired-users-{suffix}", route="/org/users", view="users",
                tab=None, dialog=None, width=width, height=height, lang=lang, theme=theme,
                root_selector=".org-users",
            )
            validate_workspace(record, expect_filter=True, expect_table=True, rows=5,
                               expect_footer=True, expect_banner=True)
            exercise_table_scroll(page, ".org-users", record)

            spa(page, "/org/devices")
            devices = wait_devices(page, lang)
            expect(banner).to_be_visible()
            expect(table_rows(devices)).to_have_count(3)
            require(devices.locator(".el-alert--error").count() == 0,
                    f"{suffix}: devices kept a local expired alert")

            if (width, height, lang, theme) == (1280, 800, "en", "light"):
                spa(page, "/org/license")
                license_view = page.locator(".org-license")
                expect(license_view).to_be_visible()
                expect(license_view).to_have_attribute("aria-busy", "false")
                expect(license_view).to_contain_text(t(lang, "LicenseStateExpired"))
                expect(license_view).to_contain_text(t(lang, "LicenseWarningExpired"))
                expect(page.locator(".org-license-banner")).to_have_count(0)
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

    state = org_state("global_admin", license_state="expired")
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/org/devices?org_id=2")
        devices = wait_devices(page, "en")
        expect(table_rows(devices)).to_have_count(3)
        banner = page.locator(".org-license-banner")
        expect(banner).to_be_visible()
        link = banner.locator(".org-license-banner__link")
        href = link.get_attribute("href") or ""
        require("/org/license" in href and "org_id=2" in href,
                f"global admin expired banner link lost org_id: {href}")
        link.click()
        wait_path(page, "/org/license", {"org_id": "2"})
        license_view = page.locator(".org-license")
        expect(license_view).to_contain_text(t("en", "LicenseStateExpired"))
        expect(page.locator(".org-license-banner")).to_have_count(0)
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-expired-global-admin-license-link-1280x800-en-light",
            route="/org/license?org_id=2", view="license", tab=None, dialog=None,
            width=1280, height=800, lang="en", theme="light", root_selector=".org-license",
        )
        validate_workspace(record, expect_header=True)
        state.assert_query_policy()
        require(not errors, f"expired global admin link pageerror {errors}")
    scenarios.append({
        "name": "expired_license_banner", "passed": True, "contexts": captures,
        "layout_banner_views": ["users", "user-edit", "devices", "device-groups", "audit"],
        "own_presentation_views": ["home", "license"],
        "admin_banner_link_org_id_preserved": True,
    })


def run_flag_off_scenario(browser, revision, output, report, scenarios):
    prefix = prefix_for(revision)
    dist = HEAD_DIST if revision == "head" else BASE_DIST
    state = global_state()
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/", revision=revision)
        wait_path(page, "/dashboard")
        expect(page.locator(".dashboard")).to_be_visible()
        expect(page.locator(".app-left [data-menu-group='MenuOrganization']")).to_have_count(0)
        expect(page.locator(".app-left [data-menu-route='OrganizationList']")).to_have_count(0)
        expect(page.locator(".org-switcher")).to_have_count(0)
        expect(page.locator(".org-badge")).to_have_count(0)
        groups = page.locator(".app-left [data-menu-group]").evaluate_all(
            "els => els.map(el => el.dataset.menuGroup)")
        routes = page.locator(".app-left [data-menu-route]").evaluate_all(
            "els => els.map(el => el.dataset.menuRoute)")
        require("MenuOrganization" not in groups and "AdminOrganizations" not in groups,
                f"{revision} flag-off menu contains organization sections: {groups}")
        require("OrgHome" not in routes and "OrganizationList" not in routes,
                f"{revision} flag-off menu contains organization routes: {routes}")
        tag_strip_visible = page.locator(".header-tags").is_visible()

        for route, label in (
            ("/org/users", "flag-off-org-route"),
            ("/admin/organizations", "flag-off-organizations-route"),
        ):
            goto(page, route, revision=revision)
            expect(page.locator(".not-found-page")).to_be_visible()
            expect(page.locator(".not-found-page")).to_contain_text("404")
            record = record_capture(
                page, output, report, revision=revision, dist_path=dist, kind="scenario",
                label=f"{revision}-{label}-404-1280x800-en-light",
                route=route, view=label, tab=None, dialog=None,
                width=1280, height=800, lang="en", theme="light",
                root_selector=".not-found-page",
            )
            validate_simple(record)
        require(not [req for req in state.requests
                     if req["path"].startswith("org/") or
                     req["path"].startswith("organization/")],
                f"{revision} flag-off actor called organization endpoints")
        state.assert_query_policy()
        require(not errors, f"{revision} flag-off scenario pageerror {errors}")
        scenarios.append({
            "name": "flag_off_landing_and_unavailable_org_routes", "revision": revision,
            "passed": True, "landing": "/dashboard", "org_route": "404",
            "organizations_route": "404", "org_menu": False, "organizations_menu": False,
            "org_switcher": False, "org_route_calls": 0,
            "tag_strip_visible": tag_strip_visible,
        })


def run_management_states(browser, output, report, scenarios):
    contexts = (("en", "light"), ("ru", "dark"), ("zh-CN", "light"))
    for lang, theme in contexts:
        suffix = f"1280x800-{lang}-{theme}"

        state = management_state(organizations=[])
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/admin/organizations")
            view = page.locator(".organizations")
            expect(view).to_be_visible()
            expect(view).to_have_attribute("aria-busy", "false")
            empty = view.locator(".empty-state")
            expect(empty).to_be_visible()
            expect(empty).to_contain_text(t(lang, "OrganizationsEmptyTitle"))
            expect(empty).to_contain_text(t(lang, "OrganizationsEmptyHelp"))
            expect(empty.get_by_role("button", name=t(lang, "OrganizationsCreate"),
                                     exact=True)).to_be_visible()
            assert_localized_ui(page, lang, f"stage6-{suffix}-organizations-empty")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
                label=f"stage6-{suffix}-organizations-empty", route="/admin/organizations",
                view="organizations", tab=None, dialog=None, variant="management-empty",
                width=1280, height=800, lang=lang, theme=theme, root_selector=".organizations",
            )
            validate_workspace(record, expect_header=True, expect_table=True, rows=0,
                               expect_footer=True, expect_empty=True)
            state.assert_query_policy()
            require(not errors, f"management empty {suffix} pageerror {errors}")

        state = management_state(fail={"organization/list": (500, "list failed")})
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/admin/organizations")
            view = page.locator(".organizations")
            expect(view).to_be_visible()
            alert = view.locator(".organizations__error .el-alert--error")
            expect(alert).to_be_visible()
            expect(alert).to_have_attribute("role", "alert")
            expect(alert).to_contain_text(t(lang, "OrganizationsLoadFailed"))
            expect(alert).to_contain_text(t(lang, "OrganizationsRequestFailed"))
            expect(view.locator(".organizations__error").get_by_role(
                "button", name=t(lang, "Retry"), exact=True)).to_be_visible()
            assert_localized_ui(page, lang, f"stage6-{suffix}-organizations-error")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
                label=f"stage6-{suffix}-organizations-error", route="/admin/organizations",
                view="organizations", tab=None, dialog=None, variant="management-error",
                width=1280, height=800, lang=lang, theme=theme, root_selector=".organizations",
            )
            validate_workspace(record, expect_header=True)
            state.assert_query_policy()
            require(not errors, f"management error {suffix} pageerror {errors}")

        state = management_state()
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/admin/organizations")
            view = management_ready(page, lang)
            state.fail["organization/list"] = (500, "refresh failed")
            view.locator(".page-header").get_by_role(
                "button", name=t(lang, "Refresh"), exact=True).click()
            stale = view.locator(".organizations__error .el-alert--warning")
            expect(stale).to_be_visible()
            expect(stale).to_contain_text(t(lang, "OrganizationsRefreshFailed"))
            expect(table_rows(view)).to_have_count(10)
            assert_localized_ui(page, lang, f"stage6-{suffix}-organizations-stale")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
                label=f"stage6-{suffix}-organizations-stale", route="/admin/organizations",
                view="organizations", tab=None, dialog=None, variant="management-stale",
                width=1280, height=800, lang=lang, theme=theme, root_selector=".organizations",
            )
            validate_workspace(record, expect_header=True, expect_table=True, rows=10,
                               expect_footer=True)
            state.assert_query_policy()
            require(not errors, f"management stale {suffix} pageerror {errors}")

        state = management_state()
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/admin/organizations")
            view = management_ready(page, lang)
            view.locator(".page-header").get_by_role(
                "button", name=t(lang, "OrganizationsCreate"), exact=True).click()
            dialog = visible_dialog(page, t(lang, "OrganizationsCreateTitle"))
            dialog.locator(".app-dialog__footer .el-button").last.click()
            expect(form_item(dialog, t(lang, "OrganizationsName")).locator(
                ".el-form-item__error")).to_contain_text(t(lang, "OrganizationsNameRequired"))
            assert_localized_ui(page, lang, f"stage6-{suffix}-create-validation")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="dialog",
                label=f"stage6-{suffix}-dialog-organizations-create-validation",
                route="/admin/organizations", view="organizations", tab=None,
                dialog="organizations-create-validation", variant="management",
                width=1280, height=800, lang=lang, theme=theme,
                root_selector=".organizations", layer_selector=".el-dialog.app-dialog",
            )
            validate_workspace(record, expect_header=True, expect_table=True, rows=10,
                               expect_footer=True)
            validate_layer(record, title=t(lang, "OrganizationsCreateTitle"), max_width=560,
                           expect_danger=False, bounded_form=True)
            close_dialog(page, dialog)
            state.assert_query_policy()
            require(not errors, f"management create validation {suffix} pageerror {errors}")

        state = management_state()
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/admin/organizations")
            view = management_ready(page, lang)
            state.fail["organization/detail/2"] = (500, "detail failed")
            click_row_action(page, row_with(view, "#2"), t(lang, "Edit"))
            dialog = visible_dialog(page, t(lang, "OrganizationsEditTitle"))
            error_alert = dialog.locator(".el-alert--error")
            expect(error_alert).to_be_visible()
            expect(error_alert).to_contain_text(t(lang, "OrganizationsDetailLoadFailed"))
            expect(dialog.get_by_role("button", name=t(lang, "Retry"), exact=True)).to_be_visible()
            assert_localized_ui(page, lang, f"stage6-{suffix}-edit-error")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="dialog",
                label=f"stage6-{suffix}-dialog-organizations-edit-error",
                route="/admin/organizations", view="organizations", tab=None,
                dialog="organizations-edit-error", variant="management",
                width=1280, height=800, lang=lang, theme=theme,
                root_selector=".organizations", layer_selector=".el-dialog.app-dialog",
            )
            validate_workspace(record, expect_header=True, expect_table=True, rows=10,
                               expect_footer=True)
            validate_layer(record, title=t(lang, "OrganizationsEditTitle"), max_width=560,
                           expect_danger=False, bounded_form=False)
            close_dialog(page, dialog)
            state.assert_query_policy()
            require(not errors, f"management edit error {suffix} pageerror {errors}")

        if (lang, theme) == ("en", "light"):
            state = management_state()
            with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
                goto(page, "/admin/organizations")
                view = management_ready(page, lang)
                view.locator(".el-pagination .btn-next").click()
                wait_path(page, "/admin/organizations", {"page": "2", "page_size": "10"})
                expect(table_rows(view)).to_have_count(2)
                expect(table_rows(view).filter(has_text="#13")).to_contain_text(
                    t(lang, "OrganizationsStatusDisabled"))
                assert_localized_ui(page, lang, "stage6-management-page2")
                record = record_capture(
                    page, output, report, revision="head", dist_path=HEAD_DIST, kind="stage6",
                    label=f"stage6-{suffix}-organizations-page2", route="/admin/organizations",
                    view="organizations", tab=None, dialog=None, variant="management-page2",
                    width=1280, height=800, lang=lang, theme=theme,
                    root_selector=".organizations",
                )
                validate_workspace(record, expect_header=True, expect_table=True, rows=2,
                                   expect_footer=True)
                state.assert_query_policy()
                require(not errors, f"management page2 {suffix} pageerror {errors}")
    scenarios.append({
        "name": "organizations_management_states", "passed": True,
        "contexts": [f"1280x800-{lang}-{theme}" for lang, theme in contexts],
        "states": ["empty", "initial-error-retry", "stale-refresh", "create-validation",
                   "edit-detail-error", "page-2-pagination"],
    })


def run_role_scenarios(browser, output, report, scenarios):
    contexts = (("en", "light"), ("ru", "dark"), ("zh-CN", "light"))
    for lang, theme in contexts:
        suffix = f"1280x800-{lang}-{theme}"
        state = org_state("org_admin")
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/org/users/edit/102")
            form = wait_user_form(page, lang, "OrgUserEdit", editing=True)
            role_item = form_item(form, t(lang, "OrgUserRoleColumn"))
            wrapper = role_item.locator(".el-select__wrapper")
            expect(wrapper).to_be_visible()
            wrapper.click()
            dropdown = page.locator(".el-select-dropdown:visible")
            expect(dropdown).to_be_visible()
            options = dropdown.locator(".el-select-dropdown__item")
            expect(options).to_have_count(4)
            labels = [" ".join(options.nth(index).inner_text().split())
                      for index in range(options.count())]
            expected = [t(lang, key) for key in
                        ("OrgRoleAdmin", "OrgRoleOperator", "OrgRoleAuditor", "OrgRoleMember")]
            require(labels == expected,
                    f"role select {suffix}: options changed {labels} != {expected}")
            box = dropdown.bounding_box()
            require(box is not None and box["x"] >= 0 and box["y"] >= 0 and
                    box["x"] + box["width"] <= 1280 + 1 and
                    box["y"] + box["height"] <= 800 + 1,
                    f"role select {suffix}: dropdown escaped viewport {box}")
            option = options.filter(has_text=re.compile(
                r"^\s*" + re.escape(t(lang, "OrgRoleOperator")) + r"\s*$")).first
            option.click()
            expect(page.locator(".el-select-dropdown:visible")).to_have_count(0)
            expect(role_item).to_contain_text(t(lang, "OrgRoleOperatorHelp"))
            assert_localized_ui(page, lang, f"role-select-{suffix}")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-role-select-{suffix}", route="/org/users/edit/102",
                view="user-edit", tab=None, dialog=None, variant="role-select",
                width=1280, height=800, lang=lang, theme=theme,
                root_selector=".org-user-form-page",
            )
            validate_workspace(record, expect_header=True, expect_form=True)
            assert_org_query_policy(state, f"role select {suffix}")
            require(not errors, f"role select {suffix} pageerror {errors}")

        state = org_state("org_admin")
        state.principal["org_permissions"] = [
            name for name in state.principal.get("org_permissions", [])
            if name != "org.roles.assign"
        ]
        state.principal.pop("org_assignable_roles", None)
        with browser_page(browser, state, 1280, 800, lang, theme) as (page, errors):
            goto(page, "/org/users/edit/102")
            form = wait_user_form(page, lang, "OrgUserEdit", editing=True)
            role_item = form_item(form, t(lang, "OrgUserRoleColumn"))
            expect(role_item.locator(".org-user-form__role-value")).to_have_text(
                t(lang, "OrgRoleMember"))
            expect(role_item.locator(".el-select__wrapper")).to_have_count(0)
            expect(role_item).to_contain_text(t(lang, "OrgRoleMemberHelp"))
            assert_localized_ui(page, lang, f"role-readonly-{suffix}")
            record = record_capture(
                page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
                label=f"scenario-role-readonly-{suffix}", route="/org/users/edit/102",
                view="user-edit", tab=None, dialog=None, variant="role-less-assign",
                width=1280, height=800, lang=lang, theme=theme,
                root_selector=".org-user-form-page",
            )
            validate_workspace(record, expect_header=True, expect_form=True)
            assert_org_query_policy(state, f"role readonly {suffix}")
            require(not errors, f"role readonly {suffix} pageerror {errors}")
    scenarios.append({
        "name": "org_role_select_and_readonly_fallback", "passed": True,
        "contexts": [f"1280x800-{lang}-{theme}" for lang, theme in contexts],
        "assignable_roles": ["org_admin", "org_operator", "org_auditor", "org_member"],
        "select_help_updates": True, "missing_roles_assign_shows_value": True,
    })


def run_stage6_feature_scenarios(browser, output, report, scenarios):
    # Disabled-org login rejection is inline, persistent and clears on edited resubmit.
    state = org_state("org_admin")
    state.organizations[0]["status"] = 0
    with browser_page(browser, state, 1280, 800, "en", "light", token=None) as (page, errors):
        goto(page, "/login")
        card = login_card(page)
        card.locator('input[autocomplete="username"]').fill("org.admin")
        card.locator('input[autocomplete="current-password"]').fill("fixture-password")
        card.locator('button[type="submit"]').click()
        alert = card.locator(".login-alert")
        expect(alert).to_be_visible()
        expect(alert).to_contain_text(t("en", "LoginOrganizationDisabled"))
        require(alert.get_attribute("role") == "alert",
                "disabled-org login alert is not an alert")
        card.locator('input[autocomplete="current-password"]').fill("changed")
        expect(card.locator(".login-alert")).to_have_count(0)
        require(page.evaluate("localStorage.getItem('access_token')") is None,
                "disabled-org login created a token")
        state.assert_query_policy()
        require(not errors, f"login disabled edit-clear pageerror {errors}")

    # org_admin not-enrolled warning appears once on org pages and links to MyInfo.
    state = org_state("org_admin")
    state.set_mfa_status({"required": True, "enabled": False, "configured": True})
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/org")
        wait_home(page, "en")
        warning = page.locator(".mfa-warning")
        expect(warning).to_be_visible()
        expect(warning).to_contain_text(t("en", "MFASecurityWarning"))
        expect(warning).to_contain_text(t("en", "MFAAccountNotEnabled"))
        account_link = warning.get_by_role("link", name=t("en", "AccountInfo"), exact=True)
        expect(account_link).to_be_visible()
        require("#/my/info" in (account_link.get_attribute("href") or ""),
                "MFA warning AccountInfo link lost MyInfo target")
        spa(page, "/org/users")
        wait_users(page, "en")
        expect(page.locator(".mfa-warning")).to_have_count(1)
        expect(page.locator(".mfa-warning")).to_contain_text(t("en", "MFAAccountNotEnabled"))
        record = record_capture(
            page, output, report, revision="head", dist_path=HEAD_DIST, kind="scenario",
            label="scenario-mfa-not-enrolled-users-1280x800-en-light",
            route="/org/users", view="users", tab=None, dialog=None,
            variant="org_admin-mfa-not-enrolled", width=1280, height=800, lang="en",
            theme="light", root_selector=".org-users",
        )
        validate_workspace(record, expect_header=True, expect_filter=True, expect_table=True,
                           rows=5, expect_footer=True, expect_mfa_warning=True)
        state.assert_query_policy()
        require(not errors, f"org_admin not-enrolled warning pageerror {errors}")

    # Flag-off product settings stays on the historical rows/help and hides the org row.
    state = OrgMockAPI("flag_off_admin",
                       override={"config/product_settings": visual_settings()})
    with browser_page(browser, state, 1280, 800, "en", "light") as (page, errors):
        goto(page, "/admin/server/config")
        editor = page.locator(".product-settings")
        expect(editor).to_be_visible()
        expect(editor).to_have_attribute("aria-busy", "false")
        editor.get_by_role("tab", name=t("en", "ProductSecurity"), exact=False).click()
        panel = editor.locator('[role="tabpanel"]:visible')
        expect(panel).to_be_visible()
        expect(panel.locator(".setting-row")).to_have_count(5)
        expect(panel.get_by_role("switch", name=t("en", "ProductOrgAdminMFA"))).to_have_count(0)
        registration_row = panel.locator(".setting-row").filter(
            has=page.locator("label.setting-label", has_text=t("en", "ProductRegistration")))
        expect(registration_row).to_contain_text(t("en", "ProductRegistrationHelp"))
        require(t("en", "ProductRegistrationOrgClosed") not in registration_row.inner_text(),
                "flag-off product settings showed org-closed registration help")
        state.assert_query_policy()
        require(not errors, f"flag-off product settings scenario pageerror {errors}")
    scenarios.append({
        "name": "stage6_login_and_mfa_text", "passed": True,
        "login_disabled_clears_on_edit": True,
        "mfa_warning_single_on_org_pages": True,
        "flag_off_product_settings_rows": 5,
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

        for width, height, lang, theme in STAGE6_MANAGEMENT_MATRIX:
            check_management_screen(
                browser, width, height, lang, theme, output, report,
                dialogs=((width, height, lang, theme) in DIALOG_MATRIX),
            )

        for width, height, lang, theme in STAGE6_FULL_MATRIX:
            check_role_matrix(browser, "org_operator", width, height, lang, theme,
                              output, report, views=OPERATOR_VIEWS)
            check_role_matrix(browser, "org_auditor", width, height, lang, theme,
                              output, report, views=AUDITOR_VIEWS)
            check_expired_matrix(browser, width, height, lang, theme, output, report,
                                 views=EXPIRED_VIEWS, actor="org_admin")
        for width, height, lang, theme in STAGE6_NARROW_MATRIX:
            check_role_matrix(browser, "org_operator", width, height, lang, theme,
                              output, report,
                              views=NARROW_ROLE_VIEWS["org_operator"])
            check_role_matrix(browser, "org_auditor", width, height, lang, theme,
                              output, report,
                              views=NARROW_ROLE_VIEWS["org_auditor"])
            check_expired_matrix(browser, width, height, lang, theme, output, report,
                                 views=NARROW_EXPIRED_VIEWS, actor="org_admin")

        for width, height, lang, theme in STAGE6_MANAGEMENT_MATRIX:
            check_gate_matrix(browser, width, height, lang, theme, output, report)

        for width, height, lang, theme in STAGE6_FULL_MATRIX:
            check_login_disabled_matrix(browser, width, height, lang, theme, output, report)
            check_login_enrollment_matrix(browser, width, height, lang, theme, output, report)
            check_mfa_warning_matrix(browser, width, height, lang, theme, output, report)
            check_myinfo_org_mfa_matrix(browser, width, height, lang, theme, output, report)
            check_product_settings_org_matrix(browser, width, height, lang, theme,
                                              output, report)

        for revision in revisions:
            run_global_revision(browser, revision, output, report)
            run_admin_mfa_comparison(browser, revision, output, report)
            run_flagon_shell_revision(browser, revision, output, report)
            run_login_global_revision(browser, revision, output, report)
            run_flag_off_scenario(browser, revision, output, report, scenarios)
        if BASE_DIST:
            compare_global_records(report, comparisons)
            compare_admin_mfa_records(report, comparisons)
            compare_flagon_shell_records(report, comparisons)
            compare_login_records(report, comparisons)

        run_auth_scenarios(browser, output, report, scenarios)
        print("PASS visual auth scenarios", flush=True)
        run_tag_scenario(browser, output, report, scenarios)
        print("PASS visual tag navigation scenario", flush=True)
        run_gate_scenarios(browser, output, report, scenarios)
        print("PASS visual context gate scenarios", flush=True)
        run_expired_scenarios(browser, output, report, scenarios)
        print("PASS visual expired license scenarios", flush=True)
        run_management_states(browser, output, report, scenarios)
        print("PASS visual management state scenarios", flush=True)
        run_role_scenarios(browser, output, report, scenarios)
        print("PASS visual role select scenarios", flush=True)
        run_stage6_feature_scenarios(browser, output, report, scenarios)
        print("PASS visual stage6 feature scenarios", flush=True)

    base_shell_records = [record for record in report
                          if record["kind"] == "global-shell" and record["revision"] == "base"]
    if base_shell_records:
        presence = {record["assertions"].get(
            "organizationsMenuPresent",
            "OrganizationList" in record["sidebar"]["routes"])
            for record in base_shell_records}
        require(len(presence) == 1,
                f"base global shell records disagree on Organizations menu presence: {presence}")
        base_has_organizations_menu = presence.pop()
    else:
        base_has_organizations_menu = None

    if not BASE_DIST:
        base_bundle = (
            "not captured (DESKFORGE_VISUAL_BASE_DIST is not set; no base/head comparison)"
        )
    elif base_has_organizations_menu:
        base_bundle = (
            f"PR base bundle {BASE_SHA} (includes the organization portal and "
            "Organizations management UI)"
        )
    else:
        base_bundle = (
            f"PR base bundle {BASE_SHA} (pre-stage-6: organization portal present, "
            "no Organizations management UI)"
        )

    intentional_differences = []
    if BASE_DIST and base_has_organizations_menu is False:
        intentional_differences.append({
            "id": "organizations-menu-section-flag-on",
            "description": (
                "Head adds the global Organizations section/route (OrganizationList) in the sidebar "
                "after Users and groups and before Address Book for global admins when organizations "
                f"are enabled. The base bundle ({BASE_SHA}) has the organization portal section only. "
                "Workspace/content/sidebar/switcher geometry is unchanged; flag-off renders the "
                "Organizations section in neither bundle."
            ),
        })
    if not BASE_DIST:
        stage6_description = (
            "The stage-6 feature matrices (Organizations management list/dialogs/states, "
            "permission-driven role controls/read-only views/role labels/assignable role select, "
            "layout expired-license banner extension and move from Users/UserEdit, disabled-org "
            "gate management link/help, login disabled-org inline alert, org-admin MFA "
            "warning/MyInfo wording/login enrollment wording, and flag-on product settings row "
            "plus org-closed registration help) are captured head-only across the full matrix and "
            "states; no base bundle was compared in this run."
        )
    elif base_has_organizations_menu:
        stage6_description = (
            f"The base bundle ({BASE_SHA}) already includes the Organizations management UI, "
            "so stage-6 feature surfaces are not base/head differences. The stage-6 management/"
            "role/expired-banner/gate/login/MFA/product-settings matrices are captured head-only "
            "across the full matrix and states; base/head comparisons cover the shared flag-off "
            "consumers, flag-on shell, admin MFA and login."
        )
    else:
        stage6_description = (
            f"The base bundle ({BASE_SHA}) predates stage-6 surfaces: Organizations management "
            "list/dialogs/states, permission-driven role controls/read-only views/role labels/assignable "
            "role select, layout expired-license banner extension and move from Users/UserEdit, "
            "disabled-org gate management link/help, login disabled-org inline alert, org-admin MFA "
            "warning/MyInfo wording/login enrollment wording, and flag-on product settings row plus "
            "org-closed registration help. These were verified head-only across the full matrix and "
            "states; base/head covers the shared flag-off consumers, flag-on shell, admin MFA and login."
        )
    intentional_differences.append({
        "id": "stage6-feature-surfaces-head-only",
        "description": stage6_description,
    })
    if BASE_DIST:
        flag_off_description = (
            "Flag-off global views, server config product settings (34 rows, ProductRegistrationHelp, "
            "no app.require-org-admin-mfa row), admin MyInfo/MFA settings and admin warning keep the "
            "same geometry and wording in base and head; both show the existing tag strip. "
            "Flag-off has no Organizations/org menu, switcher, badge or routes (/org/users and "
            "/admin/organizations render 404 without org API calls)."
        )
    else:
        flag_off_description = (
            "Flag-off global views, server config product settings (34 rows, ProductRegistrationHelp, "
            "no app.require-org-admin-mfa row), admin MyInfo/MFA settings and admin warning were "
            "verified on head with the existing tag strip; flag-off has no Organizations/org menu, "
            "switcher, badge or routes (/org/users and /admin/organizations render 404 without org "
            "API calls). No base bundle was compared in this run."
        )
    intentional_differences.append({
        "id": "flag-off-shared-unchanged",
        "description": flag_off_description,
    })

    if not BASE_DIST:
        flagon_shell_invariant = (
            "flag-on head renders the Organizations menu route after Users and groups with "
            "expected sidebar/workspace geometry; base/head shell comparison not run"
        )
    elif base_has_organizations_menu:
        flagon_shell_invariant = (
            "flag-on base/head both render the Organizations menu route after Users and groups "
            "with identical menu routes/sidebar sections and matching geometry"
        )
    else:
        flagon_shell_invariant = (
            "flag-on head adds only the Organizations menu route after Users and groups; "
            "sidebar/workspace geometry matches base"
        )

    if not BASE_DIST:
        base_limitation = (
            "No base bundle was compared (DESKFORGE_VISUAL_BASE_DIST not set): head captures "
            "cover the full matrix and base/head comparisons are absent."
        )
    elif base_has_organizations_menu:
        base_limitation = (
            f"Base bundle {BASE_SHA} already includes the organization portal and Organizations "
            "management UI: base/head comparisons cover shared flag-off global consumers, flag-on "
            "global admin shell/sidebar, admin MyInfo/MFA warning and login page; the stage-6 "
            "feature matrices are head-only."
        )
    else:
        base_limitation = (
            f"Base bundle {BASE_SHA} predates the Organizations management UI: base/head "
            "comparisons cover shared flag-off global consumers, flag-on global admin shell/sidebar, "
            "admin MyInfo/MFA warning and login page; stage-6 feature surfaces are head-only."
        )

    metadata = {
        "head": {
            "sha": HEAD_SHA, "branch": BRANCH, "dist": HEAD_DIST,
            "bundle": "stage 6 admin UI (organization management, permission roles, MFA/registration, expired banner)",
        },
        "base": {
            "sha": BASE_SHA, "dist": BASE_DIST,
            "bundle": base_bundle,
            "has_organizations_menu": base_has_organizations_menu,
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
            "stage6": {
                "full_matrix": [list(item) for item in STAGE6_FULL_MATRIX],
                "narrow_matrix": [list(item) for item in STAGE6_NARROW_MATRIX],
                "management_dialog_contexts": [list(item) for item in sorted(DIALOG_MATRIX)],
                "management_dialogs": [
                    "organizations-create", "organizations-edit", "organizations-disable",
                    "organizations-enable", "organizations-delete",
                ],
                "role_views": {
                    "org_admin": [view[0] if isinstance(view, tuple) else view for view in [
                        "home", "users", "user-add", "user-edit", "license",
                        "audit-login", "audit-connections", "audit-files", "audit-server",
                        "devices", "device-groups",
                    ]],
                    "org_operator": OPERATOR_VIEWS,
                    "org_auditor": AUDITOR_VIEWS,
                    "narrow": NARROW_ROLE_VIEWS,
                },
                "expired_views": EXPIRED_VIEWS,
                "narrow_expired_views": NARROW_EXPIRED_VIEWS,
                "gate_contexts": [list(item) for item in STAGE6_MANAGEMENT_MATRIX],
                "login_disabled_contexts": [list(item) for item in STAGE6_FULL_MATRIX],
                "login_enrollment_contexts": [list(item) for item in STAGE6_FULL_MATRIX],
                "mfa_warning_contexts": [list(item) for item in STAGE6_FULL_MATRIX],
                "myinfo_org_admin_mfa_contexts": [list(item) for item in STAGE6_FULL_MATRIX],
                "product_settings_org_contexts": [list(item) for item in STAGE6_FULL_MATRIX],
                "base_head": {
                    "flag_off_global_views": [view["key"] for view in GLOBAL_VIEWS],
                    "flag_on_shell_contexts": [list(item) for item in GLOBAL_CONTEXTS],
                    "admin_mfa_contexts": [list(item) for item in GLOBAL_CONTEXTS],
                    "login_contexts": [list(item) for item in GLOBAL_CONTEXTS],
                },
            },
            "scenarios": [entry["name"] for entry in scenarios],
        },
        "scope": {
            "org_matrix": "head full matrix: 3 viewports x 2 themes x 3 locales + narrow",
            "stage6_management": (
                "list/create/edit/disable/enable/delete across 18 full contexts + 3 narrow; "
                "dialogs at 1280 locale x theme, narrow 390/768/640 and 1920/3440 samples; "
                "empty/error/stale/create-validation/edit-error states and page 2 pagination"
            ),
            "stage6_roles": (
                "org_operator and org_auditor permission variants across the full matrix; "
                "org_admin role labels/assignable role select; narrow read-only views"
            ),
            "stage6_expired_banner": (
                "expired license layout banner on users/user-edit/devices/device-groups/audit, "
                "own presentation on home/license, full matrix + narrow key views"
            ),
            "stage6_gate_login_mfa_product_settings": (
                "disabled-org gate with management link, login disabled-org inline alert, "
                "org-admin enrollment challenge, org-admin MFA warning, org_admin MyInfo MFA "
                "settings and flag-on product settings row/org-closed help across the full matrix"
            ),
            "base_global_consumers": (
                "base+head with identical fixtures: flag-off global views, admin MFA warning, "
                "flag-on global admin shell/sidebar, login page"
                if BASE_DIST else "head only (no base dist)"
            ),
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
            "MyInfo preserves its existing 760px form measure unchanged in base and head (UI-15 existing cap, not a new stage-6 cap)",
            "page header aligned to workspace; header actions not clipped",
            "forms bounded to --measure-form and controls to --measure-form-control",
            "management dialogs bounded to 520/560px, forms/controls bounded, controls unclipped",
            "filter bars, tables and footers stay inside workspace; wide tables scroll in data region",
            "dialogs/drawers stay horizontally inside viewport, bounded width, scrollable when tall",
            "key dialogs/drawers render translated titles and meaningful controls",
            "ru/zh-CN UI chrome localized; no raw English UI phrases, buttons or i18n keys leaked",
            "audit has four read-only tabs, representative rows and raw fallback labels",
            "flag-off base/head render no organization/organizations menu/switcher/badge/routes",
            flagon_shell_invariant,
            "base/head global geometry, admin MyInfo/MFA warning and login page geometry match",
            "management list/dialogs/states, read-only role controls, expired banner, gate link, login/MFA wording and flag-on settings verified",
            "keyboard dialog focus containment/restoration and table scroll containment checked in scenarios",
            "auth landing/deep-link query, tag navigation, org context gates and expired banner assertions",
        ],
        "intentional_differences": intentional_differences,
        "localization_policy": {
            "checked": (
                "ru/zh-CN UI chrome must not show raw English UI phrases, English action buttons "
                "or i18n keys; stage-6 management/role/gate/login/MFA/registration strings included"
            ),
            "raw_backend_values_allowed": [
                "organization and user names (including long organization names)",
                "usernames and emails", "hostnames, aliases, notes and UUIDs",
                "device group names", "raw audit action/result/context fallback values",
                "file names and paths", "stored unknown organization role values",
            ],
        },
        "limitations": [
            "Mock API only (Playwright route interception); no live Go/Rust services or native HBBS/HBBR.",
            "Chromium only (channel from DESKFORGE_TEST_BROWSER_CHANNEL or bundled Chromium); no WebKit/Firefox.",
            "Screenshots are full-page PNGs with geometry assertions, not pixel-diff visual baselines.",
            base_limitation,
            "Global, shell, admin MFA and login base/head comparisons use representative contexts spanning all viewports, locales, themes and narrow widths, not the full cartesian product; existing visual scripts cover the full matrices for shared views.",
            "Management/list and role/expired/gate/login/MFA/product settings matrices use the full 18-cell matrix plus narrow contexts; management dialogs use the existing dialog matrix (1280 locale x theme, narrow 390/768/640 and 1920/3440 samples), not every dialog at every full-matrix cell.",
            "Management empty/error/stale/validation states are captured at 1280x800 in en/ru/zh-CN.",
            "Screenshots use deterministic mock fixtures; real data volume/pagination extremes (10k organizations) are covered by behavior tests, not this visual matrix.",
            "MyInfo keeps its pre-existing 760px (shared form measure) page max-width in both base and head; stage-6 changes only the MFA wording there.",
        ],
        "comparisons": comparisons,
        "scenarios": scenarios,
        "counts": {
            "captures": len(report),
            "screenshots": sum(1 for _ in report) if output else 0,
            "org_captures": sum(1 for rec in report if rec["kind"] in ("org", "dialog")),
            "stage6_captures": sum(1 for rec in report if rec["kind"] == "stage6"),
            "dialog_captures": sum(1 for rec in report if rec["kind"] == "dialog"),
            "global_captures": sum(1 for rec in report
                                   if rec["kind"] in ("global", "global-mfa",
                                                      "global-shell", "global-login")),
            "global_flag_off_captures": sum(1 for rec in report
                                            if rec["kind"] in ("global", "global-mfa")),
            "global_shell_captures": sum(1 for rec in report if rec["kind"] == "global-shell"),
            "global_login_captures": sum(1 for rec in report if rec["kind"] == "global-login"),
            "scenario_captures": sum(1 for rec in report if rec["kind"] == "scenario"),
            "base_captures": sum(1 for rec in report if rec["revision"] == "base"),
            "head_captures": sum(1 for rec in report if rec["revision"] == "head"),
            "comparison_entries": len(comparisons),
        },
    }
    if output:
        (output / "geometry.json").write_text(json.dumps(report, indent=2), encoding="utf-8")
        (output / "report.json").write_text(json.dumps(metadata, indent=2), encoding="utf-8")
    print(f"PASS org visual matrix: {metadata['counts']['captures']} rendered captures across "
          f"{len(MATRIX)} org matrix contexts + {len(STAGE6_MANAGEMENT_MATRIX)} stage-6 contexts + "
          f"{len(DIALOG_ONLY_CONTEXTS)} dialog-only contexts, mock API only, output={output}",
          flush=True)


if __name__ == "__main__":
    main()
