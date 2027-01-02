"""Shared Admin UI API fixtures, with native HBBS/HBBR wire-format samples."""
import copy
import json
from urllib.parse import parse_qs, urlsplit


# Native help formats from server/src/{rendezvous,relay}_server.rs.
ID_HELP = (
    "relay-servers(rs) <separated by ,>\n"
    "reload-geo(rg)\n"
    "ip-blocker(ib) [<ip>|<number>] [-]\n"
    "ip-changes(ic) [<id>|<number>] [-]\n"
    "always-use-relay(aur) [Y|N]\n"
    "test-geo(tg) <ip1> <ip2>\n"
    "must-login(ml) [Y|N]\n"
    "peer-counts\n"
)
RELAY_HELP = (
    "blacklist-add(ba) <ip>\n"
    "blacklist-remove(br) <ip>\n"
    "blacklist(b) <ip>\n"
    "blocklist-add(Ba) <ip>\n"
    "blocklist-remove(Br) <ip>\n"
    "blocklist(B) <ip>\n"
    "downgrade-threshold(dt) [value]\n"
    "downgrade-start-check(t) [value(second)]\n"
    "limit-speed(ls) [value(Mb/s)]\n"
    "total-bandwidth(tb) [value(Mb/s)]\n"
    "single-bandwidth(sb) [value(Mb/s)]\n"
    "usage(u)\n"
)
USAGE_ROW = "192.0.2.10: 30s 12.50MB 128kb/s 41kb/s 52kb/s\n"


def command_help(target):
    return {"21115": ID_HELP, "21117": RELAY_HELP}[target]


def command_request(route):
    payload = route.request.post_data_json
    cmd, target = payload["cmd"], payload["target"]
    id_commands = ("rsc", "rs", "aur", "ml")
    relay_commands = ("u", "blocklist", "blacklist", "blocklist-add", "blocklist-remove",
                      "blacklist-add", "blacklist-remove")
    if (route.request.method != "POST" or target not in ("21115", "21117") or
            (cmd in id_commands and target != "21115") or
            (cmd in relay_commands and target != "21117")):
        raise AssertionError(f"unexpected native command request: {payload}")
    return payload


def command_responses(target):
    return {
        "h": command_help(target),
        "rsc": json.dumps({"servers": ["relay.example:21117"], "locked": False}),
        "rs": "",
        "aur": "ALWAYS_USE_RELAY: false\n",
        "ml": "MUST_LOGIN: false\n",
        "u": USAGE_ROW,
        "blocklist": "",
        "blacklist": "",
    }


def peer_fixture():
    return {
        "list": [
            {"id": str(123456780 + i), "row_id": i + 1, "hostname": f"peer-{i}",
             "last_online_time": 990, "group_id": 0, "os": "Linux"}
            for i in range(3)
        ],
        "total": 3, "snapshot_at": 1000, "presence_window_seconds": 60,
    }



# Rich All Devices rows for the table acceptance matrix. The rows cover every
# owner/group/registration/status combination once; fixed instants keep the
# localized display-time assertions deterministic rather than clock-relative.
RICH_PEER_USERS = [
    {"id": 1, "username": "admin", "nickname": "Administrator", "is_admin": True, "status": 1, "group_id": 1},
    {"id": 2, "username": "avery.long.operator.username.for.layout",
     "nickname": "Long owner", "is_admin": False, "status": 1, "group_id": 1},
    {"id": 3, "username": "dana", "nickname": "Dana", "is_admin": False, "status": 1, "group_id": 2},
]
RICH_DEVICE_GROUPS = [
    {"id": 1, "name": "Workstations"},
    {"id": 2, "name": "Field Engineering - EMEA Workstations and Test Laptops"},
]
RICH_QUARANTINE_REASON_EN = (
    "duplicate_guid_matches_multiple_hbbs_registrations_requires_operator_resolution"
)
RICH_QUARANTINE_REASON_RU = (
    "дубликат GUID совпадает с несколькими регистрациями HBBS и требует решения администратора"
)
RICH_QUARANTINE_REASON_ZH = (
    "重复的 GUID 与多个 HBBS 注册匹配，需要管理员先解决冲突后再分配设备"
)


def rich_peer_fixture():
    """Fresh All Devices payload exercising every table tag/date/empty state."""
    row_template = {
        "cpu": "Intel Xeon W-2145", "memory": "32 GB", "last_online_ip": "192.0.2.10",
        "uuid": "d2f1c0de-1111-2222-3333-444455556666", "version": "1.4.2",
        "alias": "", "note": "",
        "created_at": "2026-01-10 09:00:00", "updated_at": "2026-01-10 09:01:00",
        "guid": None, "presence": "offline",
    }
    rows = [
        {
            "row_id": 1, "id": "123456780",
            "hostname": "DESKTOP-LONG-HOSTNAME-FOR-LAYOUT-CHECK-01",
            "os": "Windows 11 Enterprise 24H2 (build 26100.2894, x86_64)",
            "username": "CORP\\alexey.kuznetsov.device",
            "user_id": 2, "assignment_state": 2, "group_id": 2,
            "match_state": 1, "quarantine_reason": "",
            "hbbs_status": 0, "hbbs_status_at": 1768035600,
            "last_online_time": 960, "last_hbbs_seen": 1768035600,
            "last_sysinfo_at": 1768039200,
            "guid": "0123456789abcdef0123456789abcdef", "presence": "online",
            "alias": "Design workstation alias long enough to truncate cleanly",
            "note": "Primary workstation; long note value must stay inside the cell.",
        },
        {
            "row_id": 2, "id": "123456781", "hostname": "lab-desktop-02",
            "os": "Ubuntu 24.04 LTS", "username": "dana",
            "user_id": 1, "assignment_state": 1, "group_id": 1,
            "match_state": 2, "quarantine_reason": "duplicate-guid",
            "hbbs_status": 1, "hbbs_status_at": 1768035600,
            "last_online_time": 990, "last_hbbs_seen": 1768032000,
            "last_sysinfo_at": 0,
            "created_at": "2026-01-02 09:00:00",
            "updated_at": "2026-01-10 09:00:00",
        },
        {
            "row_id": 3, "id": "123456782", "hostname": "", "os": "",
            "username": "", "user_id": 0, "assignment_state": 0, "group_id": 42,
            "match_state": 0, "quarantine_reason": "",
            "hbbs_status": None, "hbbs_status_at": 0,
            "last_online_time": 0, "last_hbbs_seen": 0, "last_sysinfo_at": 0,
            "created_at": "2026-01-02 09:00:00", "updated_at": "2026-01-02 09:00:00",
            "presence": "unknown",
        },
        {
            "row_id": 4, "id": "123456783", "hostname": "gone-device",
            "os": "macOS 15.2", "username": "former.user",
            "user_id": 0, "assignment_state": 1, "group_id": 0,
            "match_state": 3, "quarantine_reason": "",
            "hbbs_status": 0, "hbbs_status_at": 0,
            "last_online_time": 0, "last_hbbs_seen": 1768035600,
            "last_sysinfo_at": 1768039200,
            "created_at": "2026-01-10 09:00:00",
            "updated_at": "2026-01-10 10:00:00",
        },
        {
            "row_id": 5, "id": "123456784", "hostname": "vpn-gateway-unknown-owner",
            "os": "Linux 6.8", "username": "svc-backup",
            "user_id": 999, "assignment_state": 1, "group_id": 2,
            "match_state": 2, "quarantine_reason": RICH_QUARANTINE_REASON_EN,
            "hbbs_status": None, "hbbs_status_at": 1768035600,
            "last_online_time": 960, "last_hbbs_seen": 1768032000,
            "last_sysinfo_at": 1768039200,
            "created_at": "2026-01-02 09:00:00", "updated_at": "2026-01-10 09:00:00",
            "presence": "online",
        },
        {
            "row_id": 6, "id": "123456785",
            "hostname": "очень-длинное-имя-хоста-рабочей-станции-для-проверки-макета-06",
            "os": "Операционная система с длинным названием для проверки переполнения",
            "username": "длинное.имя.пользователя.устройства",
            "user_id": 1, "assignment_state": 2, "group_id": 2,
            "match_state": 2, "quarantine_reason": RICH_QUARANTINE_REASON_RU,
            "hbbs_status": 1, "hbbs_status_at": 1768035600,
            "last_online_time": 961, "last_hbbs_seen": 1768035600,
            "last_sysinfo_at": 1768039200,
            "created_at": "2026-01-10 09:00:00", "updated_at": "2026-01-10 09:01:00",
        },
        {
            "row_id": 7, "id": "123456786",
            "hostname": "中文主机名称测试设备工作站零七", "os": "中文操作系统版本测试",
            "username": "用户名称测试",
            "user_id": 2, "assignment_state": 2, "group_id": 1,
            "match_state": 2, "quarantine_reason": RICH_QUARANTINE_REASON_ZH,
            "hbbs_status": 0, "hbbs_status_at": 1768035600,
            "last_online_time": 1768035600, "last_hbbs_seen": 1768035600,
            "last_sysinfo_at": 1768039200,
            "created_at": "2026-01-10 09:00:00", "updated_at": "2026-01-10 09:01:00",
            "presence": "online",
        },
        {
            "row_id": 8, "id": "", "hostname": "",
            "os": "Debian GNU/Linux 12 (bookworm) x86_64 with a long descriptive suffix",
            "username": "layout.test.user",
            "user_id": 1, "assignment_state": 2, "group_id": 42,
            "match_state": 1, "quarantine_reason": "",
            "hbbs_status": 0, "hbbs_status_at": 1768035600,
            "last_online_time": 1768035600, "last_hbbs_seen": 0,
            "last_sysinfo_at": 0, "guid": "",
            "created_at": "2026-01-10 09:00:00", "updated_at": "2026-01-10 09:01:00",
        },
    ]
    return copy.deepcopy({
        "list": [{**row_template, **row} for row in rows],
        "total": len(rows), "page": 1, "page_size": 20,
        "snapshot_at": 1000, "presence_window_seconds": 60,
    })


def metrics_fixture():
    """Admin metrics snapshot with both counter rows and server sections."""
    return copy.deepcopy({
        "timestamp": "2026-01-10T09:00:00Z",
        "api": {
            "version": "1.6.0-test",
            "uptime_seconds": 90061,
            "rate_limit_denials": [
                {"class": "public", "scope": "ip", "count": 12},
                {"class": "user", "scope": "global", "count": 3},
            ],
            "body_limit_rejections": 2,
            "banned_sources": 1,
            "database": {
                "max_open_connections": 25, "open_connections": 4, "in_use": 1,
                "idle": 3, "wait_count": 0, "wait_duration_ms": 0,
                "max_idle_closed": 1, "max_idle_time_closed": 0, "max_lifetime_closed": 0,
            },
        },
        "id_server": {"available": True, "port": 21115,
                      "metrics": {"peer_count": 8, "online_peers": 3}},
        "relay_server": {"available": False, "port": 21117,
                         "error": "hbbr metrics unavailable"},
    })

def product_fixture(id_server="old.example", generation="generation-1", organizations_enabled=False):
    def setting(name, value, locked=False):
        return {"name": name, "value": value, "desired": value, "source": "deployment" if locked else "env",
                "desired_source": "deployment" if locked else "env", "fallback": value,
                "fallback_source": "env", "locked": locked, "saved": False, "pending": False}
    settings = [
        setting("admin.title", "DeskForge"),
        setting("app.web-client", 1),
        setting("app.show-swagger", 1),
        setting("rustdesk.id-server", id_server),
        setting("rustdesk.ws-proxy", True),
        setting("rustdesk.ws-host", ""),
        setting("rustdesk.public-api-server", "https://desk.example", True),
        setting("proxy.enable", False),
        setting("proxy.host", "http://proxy.example:3128"),
        setting("ldap.enable", False),
        setting("ldap.bind-password", False),
        setting("ldap.user.filter", "(objectClass=person)"),
        setting("ldap.user.username", "uid"),
    ]
    # The flag-on server catalog exposes the organization-admin MFA switch and
    # the registration row whose effective help becomes ProductRegistrationOrgClosed.
    # Flag-off payloads stay byte-compatible with the historical fixture.
    if organizations_enabled is True:
        settings.extend([
            setting("app.register", False),
            setting("app.require-org-admin-mfa", False),
        ])
    return {
        "settings": settings,
        "generation": generation, "restart_available": True, "domain": "",
    }


# Mirrors api/model/user.go RouteNamesForRole for the browser role scenarios.
SELF_SERVICE_ROUTE_NAMES = [
    "MyTagList", "MyAddressBookList", "MyInfo", "MyAddressBookCollection",
    "MyPeer", "MyShareRecordList", "MyLoginLog",
]
OPERATOR_ROUTE_NAMES = SELF_SERVICE_ROUTE_NAMES + [
    "DashboardHome", "Peer", "DeviceGroup", "UserAddressBookName", "UserAddressBook",
    "UserTag", "DeviceToken", "ServerMetrics", "LoginLog",
]
AUDITOR_ROUTE_NAMES = SELF_SERVICE_ROUTE_NAMES + [
    "DashboardHome", "LoginLog", "AuditConn", "AuditFile", "ShareRecord", "ServerMetrics",
]


def mock_sidebar_api(route, *, swagger=0, route_names=None, web_client=0, role=None,
                     organizations_enabled=None, organization_id=None, org_role=None,
                     user_id=None, username=None, token=None):
    # All requests are intercepted in this isolated browser context only.
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    current_user = {
        "id": 1 if user_id is None else user_id,
        "username": "sidebar-test" if username is None else username,
        "token": "sidebar-test-token" if token is None else token,
        "route_names": ["*"] if route_names is None else route_names,
        "role": role or ("admin" if route_names is None else "self-service"),
    }
    # Flag-off payloads keep the exact legacy shape; org context keys are only
    # attached when organizations are explicitly enabled.
    if organizations_enabled is True:
        current_user["organizations_enabled"] = True
        if organization_id is not None:
            current_user["organization_id"] = organization_id
        if org_role:
            current_user["org_role"] = org_role
    fixtures = {
        "user/current": current_user,
        "config/admin": {"title": "DeskForge"},
        "config/app": {"web_client": web_client, "show_swagger": swagger},
        "config/server": {},
        "config/all": {"id_server": "old.example", "key": "public-key"},
        "config/product_settings": product_fixture(organizations_enabled=organizations_enabled is True),
        "user/2fa": {"enabled": True, "required": True, "configured": True},
        "dashboard/stats": dict.fromkeys(("total_peers", "online_peers", "offline_peers",
                                         "unknown_peers", "total_users", "total_groups",
                                         "recent_logins", "total_logins"), 0),
        "dashboard/health": {"active_connections": 0, "usage": []},
        "login_log/list": {"list": [], "total": 0},
        "user/list": {"list": [], "total": 0},
        "device_group/list": {"list": [], "total": 0},
        "peer/list": peer_fixture(),
        "my/login_log/list": {"list": [], "total": 0},
        "audit_conn/list": {"list": [{
            "id": 1, "peer_id": "123456789", "from_peer": "987654321", "from_name": "peer-a",
            "ip": "192.0.2.10", "type": 0, "uuid": "audit-uuid",
            "created_at": 1767590400, "close_time": 1767590500,
        }], "total": 1},
        "audit_file/list": {"list": [{
            "id": 1, "peer_id": "123456789", "from_peer": "987654321", "from_name": "peer-a",
            "ip": "192.0.2.10", "type": 0, "num": 1, "path": "/tmp/a.txt", "uuid": "file-uuid",
            "created_at": 1767590400, "is_file": True, "fileInfo": {"files": [["a.txt", 10]]},
        }], "total": 1},
        "share_record/list": {"list": [{
            "id": 1, "user_id": 1, "peer_id": "123456789",
            "created_at": 1767590400, "expires_at": 0, "expire": 0,
        }], "total": 1},
    }
    if path not in fixtures:
        route.fulfill(status=404, json={"code": 404, "message": "Unexpected test API"})
        return
    route.fulfill(json={"code": 0, "data": fixtures[path]})


# Access Control / Device Tokens surface fixtures. Shapes follow the committed
# controllers and models: service.AccessPolicyView, service.AccessReport,
# model.UserGroupRuleList, model.DeviceGroupGrantList and
# model.DeviceApiTokenSafeList.
ACCESS_USERS = [
    {"id": 1, "username": "admin", "nickname": "Administrator", "role": "admin", "status": 1, "group_id": 1},
    {"id": 2, "username": "alex", "nickname": "Alex", "role": "self-service", "status": 1, "group_id": 1},
    {"id": 3, "username": "dana", "nickname": "Dana", "role": "self-service", "status": 1, "group_id": 2},
]
ACCESS_GROUPS = [
    {"id": 1, "name": "Engineering"},
    {"id": 2, "name": "Support"},
    {"id": 3, "name": "Operations"},
]
ACCESS_DEVICE_GROUPS = [
    {"id": 1, "name": "Workstations"},
    {"id": 2, "name": "Lab"},
]
ACCESS_POLICY = {
    "unassigned": "logged_in", "switch_bypass": True,
    "require_deployment": True, "configured": True,
}
ACCESS_RULES = {
    "list": [
        {"id": 1, "from_group_id": 1, "to_group_id": 2,
         "created_at": "2026-01-05 10:00:00", "updated_at": "2026-01-05 10:00:00"},
        {"id": 2, "from_group_id": 2, "to_group_id": 2,
         "created_at": "2026-01-06 11:30:00", "updated_at": "2026-01-06 11:30:00"},
    ],
    "total": 2, "page": 1, "page_size": 10,
}
ACCESS_GRANTS = {
    "list": [
        {"id": 1, "device_group_id": 1, "grantee_type": "user", "grantee_id": 2,
         "created_at": "2026-01-07 08:15:00", "updated_at": "2026-01-07 08:15:00"},
        {"id": 2, "device_group_id": 2, "grantee_type": "group", "grantee_id": 3,
         "created_at": "2026-01-08 09:45:00", "updated_at": "2026-01-08 09:45:00"},
    ],
    "total": 2, "page": 1, "page_size": 10,
}
ACCESS_REPORT = {
    "must_login": True, "unassigned": "logged_in", "configured": True,
    "counts": {"total": 12, "assigned_verified": 5, "assigned_unverified": 2,
               "group_assigned": 3, "unassigned": 2, "hbbs_disabled": 1},
    "unverified": {
        "list": [
            {"row_id": 7, "id": "123456789", "guid": "d2f1c0de-1111-2222-3333-444455556666",
             "user_id": 2,
             "before": "pre-ACL: login-derived owner could connect",
             "after": "denied until an administrator reviews and verifies the assignment"},
        ],
        "page": 1, "page_size": 20, "total": 1,
    },
}
DEVICE_TOKENS = {
    "list": [
        {"id": 3, "name": "CI deploy token", "scopes": "devices:read,devices:write",
         "created_by_user_id": 1, "expires_at": 0, "revoked_at": 0, "last_used_at": 1767590400,
         "created_at": "2026-01-02 09:00:00", "updated_at": "2026-01-02 09:00:00"},
        {"id": 2, "name": "Expired bootstrap", "scopes": "devices:read",
         "created_by_user_id": 2, "expires_at": 1600000000, "revoked_at": 0, "last_used_at": 0,
         "created_at": "2025-12-20 12:00:00", "updated_at": "2025-12-20 12:00:00"},
        {"id": 1, "name": "Old operator token", "scopes": "devices:write",
         "created_by_user_id": 2, "expires_at": 0, "revoked_at": 1700000000, "last_used_at": 1700000100,
         "created_at": "2025-11-01 10:00:00", "updated_at": "2025-11-01 10:00:00"},
    ],
    "total": 3, "page": 1, "page_size": 10,
}


def access_api_fixtures():
    """Fresh Access Control / Device Tokens payloads for one mocked context."""
    return copy.deepcopy({
        "user/list": {"list": ACCESS_USERS, "total": len(ACCESS_USERS)},
        "group/list": {"list": ACCESS_GROUPS, "total": len(ACCESS_GROUPS)},
        "device_group/list": {"list": ACCESS_DEVICE_GROUPS, "total": len(ACCESS_DEVICE_GROUPS)},
        "access/policy": ACCESS_POLICY,
        "access/user_group_rule/list": ACCESS_RULES,
        "access/device_group_grant/list": ACCESS_GRANTS,
        "access/report": ACCESS_REPORT,
        "device_token/list": DEVICE_TOKENS,
    })


def mock_access_api(route, *, override=None, fail=None):
    """Admin API mock for the Access Control and Device Tokens pages.

    override replaces individual payloads (relative API path -> data) and fail
    maps a path to (status, message) for the exceptional states. Everything
    else, including the application startup requests, uses mock_sidebar_api.
    """
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    fail = fail or {}
    if path in fail:
        status, message = fail[path]
        route.fulfill(status=status, json={"code": status, "message": message, "data": None})
        return
    fixtures = access_api_fixtures()
    fixtures.update(override or {})
    if path in fixtures:
        route.fulfill(json={"code": 0, "data": fixtures[path]})
        return
    mock_sidebar_api(route)

RICH_LOGIN_LOGS = [
    {"id": 1, "user_id": 1, "client": "webadmin", "device_id": "123456780",
     "uuid": "d2f1c0de-1111-2222-3333-444455556666", "ip": "192.0.2.10",
     "type": "account", "platform": "linux", "user_token_id": 0, "is_deleted": 0,
     "created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z"},
    {"id": 2, "user_id": 2, "client": "app", "device_id": "123456781",
     "uuid": "d2f1c0de-1111-2222-3333-444455556667", "ip": "192.0.2.11",
     "type": "oauth", "platform": "windows", "user_token_id": 0, "is_deleted": 0,
     "created_at": "2026-01-09 08:30:00", "updated_at": "2026-01-09 08:30:00"},
]
SHARE_RECORDS = [
    {"id": 1, "user_id": 1, "peer_id": "123456780", "expire": 3600,
     "expires_at": 1768039200, "created_at": "2026-01-10T09:00:00Z",
     "updated_at": "2026-01-10T09:00:00Z"},
    {"id": 2, "user_id": 2, "peer_id": "123456781", "expire": 0,
     "expires_at": None, "created_at": "2026-01-10T09:00:00Z",
     "updated_at": "2026-01-10T09:00:00Z"},
]
DOCTOR_REPORT = {
    "generated_at": "2026-01-10T09:00:00Z",
    "build": {"version": "1.6.0-test", "commit": "4754c3c", "beta": False, "uptime": "2h30m"},
    "schema": {"expected": 310, "current": 310, "current_known": True},
    "environment": [{"name": "SECRET_ENCRYPTION_KEY", "purpose": "Encrypts stored credentials at rest", "set": True},
                    {"name": "STUN", "purpose": "Optional STUN endpoint for WebRTC", "set": False}],
    "features": [], "deployment": [], "summary": {"errors": 0, "warnings": 0, "infos": 0},
}
def doctor_report_fixture(): return copy.deepcopy(DOCTOR_REPORT)
USER_TOKENS = [
    {"id": 1, "user_id": 1, "device_uuid": "d2f1c0de-1111-2222-3333-444455556666",
     "device_id": "123456780", "token": "abcd****wxyz", "expired_at": 1900000000,
     "created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z"},
    {"id": 2, "user_id": 2, "device_uuid": "d2f1c0de-1111-2222-3333-444455556667",
     "device_id": "123456781", "token": "efgh****ijkl", "expired_at": 1600000000,
     "created_at": "2026-01-02T09:00:00Z", "updated_at": "2026-01-02T09:00:00Z"},
]


def table_api_fixtures():
    """Fresh payloads for All Devices, dashboard, metrics, tokens and shares."""
    return copy.deepcopy({
        "config/app": {"web_client": 1, "show_swagger": 0},
        "config/all": {"id_server": "old.example", "key": "public-key"},
        "user/list": {"list": RICH_PEER_USERS, "total": len(RICH_PEER_USERS)},
        "device_group/list": {"list": RICH_DEVICE_GROUPS, "total": len(RICH_DEVICE_GROUPS)},
        "group/list": {"list": [], "total": 0},
        "peer/list": rich_peer_fixture(),
        "peer/simpleData": rich_peer_fixture(),
        "my/peer/list": rich_peer_fixture(),
        "dashboard/stats": {
            "snapshot_at": 1000, "presence_window_seconds": 60,
            "total_users": 3, "total_peers": 8, "online_peers": 3,
            "offline_peers": 4, "unknown_peers": 1, "total_groups": 2,
            "recent_logins": 1, "total_logins": 2,
        },
        "dashboard/health": {"active_connections": 0, "usage": []},
        "login_log/list": {"list": RICH_LOGIN_LOGS, "total": len(RICH_LOGIN_LOGS),
                           "page": 1, "page_size": 20},
        "my/login_log/list": {"list": [], "total": 0},
        "device_token/list": DEVICE_TOKENS,
        "share_record/list": {"list": SHARE_RECORDS, "total": len(SHARE_RECORDS),
                              "page": 1, "page_size": 10},
        "my/share_record/list": {"list": SHARE_RECORDS, "total": len(SHARE_RECORDS),
                                 "page": 1, "page_size": 10},
        "user_token/list": {"list": USER_TOKENS, "total": len(USER_TOKENS),
                            "page": 1, "page_size": 10},
        "metrics": metrics_fixture(),
        "config/doctor": doctor_report_fixture(),
    })


def mock_table_api(route, *, override=None, fail=None):
    """Admin API mock for the table acceptance matrix and clock guard.

    override replaces individual payloads (relative API path -> data) and fail
    maps a path to (status, message). Everything else, including startup
    requests, falls through to mock_sidebar_api.
    """
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    fail = fail or {}
    if path in fail:
        status, message = fail[path]
        route.fulfill(status=status, json={"code": status, "message": message, "data": None})
        return
    fixtures = table_api_fixtures()
    fixtures.update(override or {})
    if path in fixtures:
        route.fulfill(json={"code": 0, "data": fixtures[path]})
        return
    mock_sidebar_api(route, web_client=1)


# --- organization portal fixtures ------------------------------------------

ORG_TEST_TOKEN = "org-test-token"
ORG_DEFAULT_ID = 2
ORG_SECONDARY_ID = 3
ORG_DUPLICATE_ID = 4
ORG_DISABLED_ID = 5
ORG_EXTRA_ID = 6
ORG_ADMIN_USER_ID = 101
ORG_MEMBER_USER_ID = 102
ORG_OPERATOR_USER_ID = 105
ORG_SECONDARY_ADMIN_ID = 106
ORG_AUDITOR_USER_ID = 107
GLOBAL_ADMIN_USER_ID = 1

# Display locale tags and backend catalog filenames stay paired here.
LOCALE_FILES = {"en": "en.json", "ru": "ru.json", "zh-CN": "zh_CN.json"}
LOCALE_TAGS = {"en": "en-US", "ru": "ru-RU", "zh-CN": "zh-CN"}

ORG_PORTAL_ROUTE_NAMES = [
    "OrgHome", "OrgUsers", "OrgUserAdd", "OrgUserEdit",
    "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups",
]
ORG_ADMIN_ROUTE_NAMES = SELF_SERVICE_ROUTE_NAMES + ORG_PORTAL_ROUTE_NAMES
ORG_OPERATOR_ROUTE_NAMES = SELF_SERVICE_ROUTE_NAMES + [
    "OrgHome", "OrgUsers", "OrgLicense", "OrgDevices", "OrgDeviceGroups",
]
ORG_AUDITOR_ROUTE_NAMES = SELF_SERVICE_ROUTE_NAMES + [
    "OrgHome", "OrgUsers", "OrgLicense", "OrgAudit", "OrgDevices", "OrgDeviceGroups",
]
ORG_MEMBER_ROUTE_NAMES = list(SELF_SERVICE_ROUTE_NAMES)

# Mirrors api/model/organization_permissions.go canonical order.
ORG_ALL_PERMISSIONS = [
    "org.read", "org.license.read", "org.users.read", "org.users.create",
    "org.users.update", "org.users.delete", "org.users.password_reset", "org.roles.assign",
    "org.devices.read", "org.devices.update", "org.devices.assign", "org.devices.delete",
    "org.groups.read", "org.groups.manage", "org.audit.read",
]
ORG_OPERATOR_PERMISSIONS = [
    "org.read", "org.license.read", "org.users.read", "org.devices.read",
    "org.devices.update", "org.devices.assign", "org.devices.delete",
    "org.groups.read", "org.groups.manage",
]
ORG_AUDITOR_PERMISSIONS = [
    "org.read", "org.license.read", "org.users.read", "org.devices.read",
    "org.groups.read", "org.audit.read",
]
ORG_MEMBER_PERMISSIONS = []
ORG_ROLES = ["org_admin", "org_operator", "org_auditor", "org_member"]

ORG_ACTOR_DEFINITIONS = {
    "org_admin": {
        "id": ORG_ADMIN_USER_ID, "username": "org.admin", "role": "self-service",
        "route_names": ORG_ADMIN_ROUTE_NAMES, "organizations_enabled": True,
        "organization_id": ORG_DEFAULT_ID, "org_role": "org_admin",
        "org_permissions": list(ORG_ALL_PERMISSIONS),
        "org_assignable_roles": list(ORG_ROLES),
    },
    "org_operator": {
        "id": ORG_OPERATOR_USER_ID, "username": "org.operator", "role": "self-service",
        "route_names": ORG_OPERATOR_ROUTE_NAMES, "organizations_enabled": True,
        "organization_id": ORG_DEFAULT_ID, "org_role": "org_operator",
        "org_permissions": list(ORG_OPERATOR_PERMISSIONS),
    },
    "org_auditor": {
        "id": ORG_AUDITOR_USER_ID, "username": "org.auditor", "role": "self-service",
        "route_names": ORG_AUDITOR_ROUTE_NAMES, "organizations_enabled": True,
        "organization_id": ORG_DEFAULT_ID, "org_role": "org_auditor",
        "org_permissions": list(ORG_AUDITOR_PERMISSIONS),
    },
    "org_member": {
        "id": ORG_MEMBER_USER_ID, "username": "alice", "role": "self-service",
        "route_names": ORG_MEMBER_ROUTE_NAMES, "organizations_enabled": True,
        "organization_id": ORG_DEFAULT_ID, "org_role": "org_member",
    },
    "global_admin": {
        "id": GLOBAL_ADMIN_USER_ID, "username": "global.admin", "role": "admin",
        "route_names": ["*"], "organizations_enabled": True,
        "org_assignable_roles": list(ORG_ROLES),
    },
    "operator": {
        "id": 2, "username": "operator", "role": "operator",
        "route_names": OPERATOR_ROUTE_NAMES, "organizations_enabled": True,
    },
    "auditor": {
        "id": 3, "username": "auditor", "role": "auditor",
        "route_names": AUDITOR_ROUTE_NAMES, "organizations_enabled": True,
    },
    "flag_off_admin": {
        "id": GLOBAL_ADMIN_USER_ID, "username": "global.admin", "role": "admin",
        "route_names": ["*"],
    },
    "flag_off_self_service": {
        "id": ORG_MEMBER_USER_ID, "username": "alice", "role": "self-service",
        "route_names": ORG_MEMBER_ROUTE_NAMES,
    },
}
# Both flag-off self-service/org-admin accounts keep the legacy self-service
# route projection and omit the organization context fields entirely.
ORG_ACTOR_DEFINITIONS["flag_off_org_admin"] = dict(ORG_ACTOR_DEFINITIONS["flag_off_self_service"])


def org_actor_principal(actor="org_admin", *, token=ORG_TEST_TOKEN, **overrides):
    """Login/current payload for one organization actor matrix entry."""
    definition = ORG_ACTOR_DEFINITIONS[actor]
    principal = {
        "id": definition["id"],
        "username": definition["username"],
        "token": token,
        "role": definition["role"],
        "route_names": list(definition["route_names"]),
    }
    if definition.get("organizations_enabled") is True:
        principal["organizations_enabled"] = True
        if definition.get("organization_id") is not None:
            principal["organization_id"] = definition["organization_id"]
        if definition.get("org_role"):
            principal["org_role"] = definition["org_role"]
        if definition.get("org_permissions"):
            principal["org_permissions"] = list(definition["org_permissions"])
        if definition.get("org_assignable_roles"):
            principal["org_assignable_roles"] = list(definition["org_assignable_roles"])
    principal.update(overrides)
    return principal


ORG_LICENSE_NOW = 1768035600
ORG_GRANTED_FEATURES = ["audit", "device_groups", "multi_user", "web_client"]
ORG_DENIED_FEATURES = [
    "address_book", "api_tokens", "concurrent_relay_limit", "custom_client_builder",
    "ldap", "relay_bandwidth_limit", "sso",
]


def org_license_fixture(state="valid"):
    """Complete own-organization license projection for each UI state."""
    state = str(state).replace("-", "_")
    base = {
        "profile": "self_hosted",
        "enforced": True,
        "state": "valid",
        "state_reason": "license_valid",
        "pro": True,
        "features": list(ORG_GRANTED_FEATURES),
        "denied_features": list(ORG_DENIED_FEATURES),
        "quotas": {"users": 10, "managed_devices": 10, "assignments": 5, "address_book_entries": 20},
        "usage": {"users": 5, "managed_devices": 3, "assignments": 3, "address_book_entries": 2},
        "over_quota": [],
        "expires_at": ORG_LICENSE_NOW + 10 * 86400,
        "grace_until": 0,
        "warnings": [{"code": "license_expiring", "severity": "warning", "days_left": 10}],
        "grace_period_seconds": 14 * 86400,
        "now": ORG_LICENSE_NOW,
        "seat_limit": 5,
        "seats_used": 4,
    }
    if state == "valid":
        return copy.deepcopy(base)
    if state == "grace":
        base.update(
            state="grace", state_reason="grace_period",
            expires_at=ORG_LICENSE_NOW - 86400,
            grace_until=ORG_LICENSE_NOW + 3 * 86400,
            warnings=[{"code": "license_grace", "severity": "warning", "days_left": 3}],
        )
        return copy.deepcopy(base)
    if state == "expired":
        base.update(
            state="expired", state_reason="license_expired", pro=False,
            features=[], denied_features=list(ORG_GRANTED_FEATURES + ORG_DENIED_FEATURES),
            expires_at=ORG_LICENSE_NOW - 5 * 86400,
            grace_until=ORG_LICENSE_NOW - 86400,
            warnings=[{"code": "license_expired", "severity": "error"}],
        )
        return copy.deepcopy(base)
    if state == "over_quota":
        base.update(
            quotas={"users": 4, "managed_devices": 2, "assignments": 5, "address_book_entries": 20},
            over_quota=["users", "managed_devices"],
            warnings=[],
            seat_limit=3,
            seats_used=4,
        )
        return copy.deepcopy(base)
    raise ValueError(f"unknown organization license state: {state}")


def org_organizations_fixture():
    return copy.deepcopy([
        {"id": ORG_DEFAULT_ID, "name": "Acme Health", "status": 1, "seat_limit": 5,
         "created_at": "2026-01-01T09:00:00Z", "updated_at": "2026-01-01T09:00:00Z"},
        {"id": ORG_SECONDARY_ID, "name": "Beta Operations", "status": 1, "seat_limit": 0,
         "created_at": "2026-01-01T09:05:00Z", "updated_at": "2026-01-01T09:05:00Z"},
        {"id": ORG_DUPLICATE_ID, "name": "Acme Health", "status": 1, "seat_limit": 2,
         "created_at": "2026-01-01T09:10:00Z", "updated_at": "2026-01-01T09:10:00Z"},
        {"id": ORG_DISABLED_ID, "name": "Disabled Clinic", "status": 0, "seat_limit": 0,
         "created_at": "2026-01-01T09:15:00Z", "updated_at": "2026-01-01T09:15:00Z"},
        {"id": ORG_EXTRA_ID, "name": "Gamma Labs", "status": 1, "seat_limit": 10,
         "created_at": "2026-01-01T09:20:00Z", "updated_at": "2026-01-01T09:20:00Z"},
    ])


def org_management_organizations_fixture():
    """Twelve organizations (enabled/disabled) for management-screen pagination."""
    rows = org_organizations_fixture()
    for index in range(7, 14):
        rows.append({
            "id": index, "name": f"Clinic Network {index:02d}",
            "status": 0 if index in (8, 11, 13) else 1,
            "seat_limit": 0 if index == 7 else index % 5,
            "created_at": f"2026-01-01T09:{index:02d}:00Z",
            "updated_at": f"2026-01-02T09:{index:02d}:00Z",
        })
    return copy.deepcopy(rows)


def _org_member(org_id, user_id, username, nickname, org_role="org_member",
                group_id=0, status=1, remark=""):
    return {
        "id": user_id,
        "username": username,
        "email": f"{username}@org{org_id}.test",
        "nickname": nickname,
        "avatar": "",
        "group_id": group_id,
        "role": "self-service",
        "organization_id": org_id,
        "org_role": org_role,
        "status": status,
        "remark": remark,
        "created_at": "2026-01-02T09:00:00Z",
        "updated_at": "2026-01-10T09:00:00Z",
    }


def org_members_fixture(org_id=ORG_DEFAULT_ID):
    if org_id == ORG_DEFAULT_ID:
        return [
            _org_member(org_id, ORG_ADMIN_USER_ID, "org.admin", "Organization Admin",
                        "org_admin", 0, 1, "Primary organization administrator"),
            _org_member(org_id, ORG_MEMBER_USER_ID, "alice", "Alice", "org_member", 11, 1),
            _org_member(org_id, 103, "bob", "Bob", "org_member", 99, 2, "Suspended for review"),
            _org_member(org_id, 104, "carol", "Carol", "org_member", 0, 1),
            _org_member(org_id, ORG_SECONDARY_ADMIN_ID, "ops.admin", "Operations Admin",
                        "org_admin", 12, 1),
        ]
    if org_id == ORG_SECONDARY_ID:
        return [
            _org_member(org_id, 301, "beta.admin", "Beta Admin", "org_admin", 31, 1),
            _org_member(org_id, 302, "beta.user", "Beta User", "org_member", 32, 1),
        ]
    if org_id == ORG_DUPLICATE_ID:
        return [_org_member(org_id, 401, "dup.admin", "Duplicate Org Admin", "org_admin", 0, 1)]
    if org_id == ORG_EXTRA_ID:
        return [_org_member(org_id, 601, "gamma.admin", "Gamma Admin", "org_admin", 61, 1)]
    return []


def _org_group(org_id, group_id, name, group_type=1):
    return {
        "id": group_id, "organization_id": org_id, "name": name, "type": group_type,
        "created_at": "2026-01-02T09:00:00Z", "updated_at": "2026-01-02T09:00:00Z",
    }


def org_groups_fixture(org_id=ORG_DEFAULT_ID):
    if org_id == ORG_DEFAULT_ID:
        return [
            _org_group(org_id, 11, "Clinical Ops"),
            _org_group(org_id, 12, "Field Team"),
            _org_group(org_id, 13, "Night Shift"),
        ]
    if org_id == ORG_SECONDARY_ID:
        return [_org_group(org_id, 31, "Beta Default"), _org_group(org_id, 32, "Beta Ops")]
    if org_id == ORG_DUPLICATE_ID:
        return [_org_group(org_id, 41, "Duplicate Org Group")]
    if org_id == ORG_DISABLED_ID:
        return [
            _org_group(org_id, 51, "Default Group"),
            _org_group(org_id, 52, "Share Group", 2),
        ]
    if org_id == ORG_EXTRA_ID:
        return [_org_group(org_id, 61, "Gamma Team")]
    return []


def _org_device_group(org_id, group_id, name):
    return {
        "id": group_id, "organization_id": org_id, "name": name,
        "created_at": "2026-01-03T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z",
    }


def org_device_groups_fixture(org_id=ORG_DEFAULT_ID):
    if org_id == ORG_DEFAULT_ID:
        return [
            _org_device_group(org_id, 21, "Field Laptops"),
            _org_device_group(org_id, 22, "Clinic Desktops"),
            _org_device_group(org_id, 23, "Lab Terminals"),
        ]
    if org_id == ORG_SECONDARY_ID:
        return [_org_device_group(org_id, 33, "Beta Devices")]
    if org_id == ORG_DUPLICATE_ID:
        return [_org_device_group(org_id, 44, "Duplicate Devices")]
    if org_id == ORG_EXTRA_ID:
        return [_org_device_group(org_id, 66, "Gamma Devices")]
    return []


def _org_peer(org_id, **values):
    row = {
        "row_id": 0, "id": "", "organization_id": org_id,
        "hostname": "", "alias": "", "username": "", "user_id": 0, "group_id": 0,
        "assignment_state": 0, "match_state": 0, "quarantine_reason": "",
        "hbbs_status": None, "hbbs_status_at": 0,
        "last_online_time": 0, "last_online_ip": "", "last_hbbs_seen": 0,
        "last_sysinfo_at": 0, "uuid": "", "guid": "", "os": "", "version": "",
        "cpu": "", "memory": "", "note": "",
        "created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z",
        "presence": "unknown",
    }
    row.update(values)
    return row


def org_peers_fixture(org_id=ORG_DEFAULT_ID):
    if org_id == ORG_DEFAULT_ID:
        return [
            _org_peer(
                org_id, row_id=1, id="123456780", hostname="clinic-laptop-01",
                alias="Reception laptop", username="alice", user_id=102, group_id=21,
                assignment_state=2, match_state=1, hbbs_status=0, hbbs_status_at=1768035600,
                last_online_time=1768035200, last_online_ip="192.0.2.10",
                last_hbbs_seen=1768035600, last_sysinfo_at=1768035200,
                uuid="d2f1c0de-1111-2222-3333-444455556666",
                guid="0123456789abcdef0123456789abcdef", os="Windows 11", version="1.4.2",
                cpu="Intel i7", memory="16 GB", note="Primary reception workstation",
                presence="online",
            ),
            _org_peer(
                org_id, row_id=2, id="123456781", hostname="field-tablet-02",
                alias="Field tablet", username="carol", user_id=104, group_id=22,
                assignment_state=1, match_state=1, hbbs_status=1, hbbs_status_at=1768035600,
                last_online_time=1768000000, last_online_ip="192.0.2.11",
                last_hbbs_seen=1768030000, uuid="d2f1c0de-1111-2222-3333-444455556667",
                guid="1123456789abcdef0123456789abcdef", os="Android 15", version="1.4.1",
                presence="offline",
            ),
            _org_peer(
                org_id, row_id=3, id="123456782", hostname="quarantined-03",
                match_state=2, quarantine_reason="duplicate_guid", last_hbbs_seen=1768032000,
                note="Quarantined registration", presence="unknown",
            ),
            _org_peer(
                org_id, row_id=4, id="123456783", hostname="gone-04",
                username="former.user", match_state=3, note="Registration history",
                presence="unknown",
            ),
            _org_peer(
                org_id, row_id=5, id="123456784", hostname="unknown-owner-05",
                alias="Unknown owner device", username="legacy.owner", user_id=999,
                group_id=99, assignment_state=2, match_state=1,
                last_online_time=1768035500, last_online_ip="192.0.2.15",
                last_hbbs_seen=1768035600, uuid="d2f1c0de-1111-2222-3333-444455556669",
                guid="2123456789abcdef0123456789abcdef", presence="online",
            ),
        ]
    if org_id == ORG_SECONDARY_ID:
        return [
            _org_peer(
                org_id, row_id=11, id="223456780", hostname="beta-laptop-01",
                username="beta.user", user_id=302, group_id=33, assignment_state=2,
                match_state=1, hbbs_status=0, hbbs_status_at=1768035600,
                last_online_time=1768035200, last_online_ip="198.51.100.10",
                uuid="e2f1c0de-1111-2222-3333-444455556666",
                guid="3123456789abcdef0123456789abcdef", presence="online",
            ),
        ]
    return []


def org_login_logs_fixture():
    return [
        {"id": 1, "organization_id": ORG_DEFAULT_ID, "user_id": ORG_MEMBER_USER_ID,
         "client": "webadmin", "device_id": "123456780",
         "uuid": "d2f1c0de-1111-2222-3333-444455556666", "ip": "192.0.2.10",
         "type": "account", "platform": "linux", "user_token_id": 0, "is_deleted": 0,
         "created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z"},
        {"id": 2, "organization_id": ORG_DEFAULT_ID, "user_id": 999,
         "client": "app", "device_id": "123456789", "uuid": "",
         "ip": "192.0.2.12", "type": "oauth", "platform": "windows",
         "user_token_id": 0, "is_deleted": 0,
         "created_at": "2026-01-09T08:30:00Z", "updated_at": "2026-01-09T08:30:00Z"},
    ]


def org_audit_conns_fixture():
    return [
        {"id": 1, "organization_id": ORG_DEFAULT_ID, "action": "close", "conn_id": 17,
         "peer_id": "123456780", "from_peer": "987654321", "from_name": "peer-a",
         "ip": "192.0.2.10", "session_id": "sess-1", "type": 0,
         "uuid": "audit-uuid", "source": "client", "nonce": "", "conn_audit_ref": "",
         "created_at": "2026-01-10 09:00:00", "created_at_unix": 1768035600,
         "close_time": 1768037400, "updated_at": "2026-01-10 09:30:00"},
        {"id": 2, "organization_id": ORG_DEFAULT_ID, "action": "close", "conn_id": 18,
         "peer_id": "123456781", "from_peer": "123456780", "from_name": "clinic-laptop-01",
         "ip": "192.0.2.11", "session_id": "sess-2", "type": 1,
         "uuid": "audit-uuid-2", "source": "client", "nonce": "", "conn_audit_ref": "",
         "created_at": "2026-01-09 12:00:00", "created_at_unix": 1767949200,
         "close_time": 1767951000, "updated_at": "2026-01-09 12:10:00"},
    ]


def org_audit_files_fixture():
    return [
        {"id": 1, "organization_id": ORG_DEFAULT_ID, "from_peer": "987654321",
         "peer_id": "123456780", "from_name": "peer-a", "type": 1, "num": 2,
         "path": "/shared", "uuid": "file-uuid", "ip": "192.0.2.10",
         "info": json.dumps({"files": [["report.pdf", 2048], ["scan.png", 512]]}),
         "is_file": False, "conn_id": 17, "source": "client",
         "created_at": "2026-01-10T09:00:00Z", "updated_at": "2026-01-10T09:00:00Z"},
        {"id": 2, "organization_id": ORG_DEFAULT_ID, "from_peer": "123456780",
         "peer_id": "123456781", "from_name": "clinic-laptop-01", "type": 0, "num": 1,
         "path": "/downloads", "uuid": "file-uuid-2", "ip": "192.0.2.11",
         "info": json.dumps({"files": [["single.bin", 4096]]}),
         "is_file": True, "conn_id": 18, "source": "client",
         "created_at": "2026-01-09T12:00:00Z", "updated_at": "2026-01-09T12:00:00Z"},
    ]


def org_server_audit_fixture():
    return [
        {"id": 1, "organization_id": ORG_DEFAULT_ID, "operator_user_id": GLOBAL_ADMIN_USER_ID,
         "operator_name": "global.admin", "action": "peer_delete", "object_id": "123456780",
         "object_guid": "0123456789abcdef0123456789abcdef", "result": "success",
         "context": "reason=ok count=1", "created_at": "2026-01-10T09:00:00Z",
         "updated_at": "2026-01-10T09:00:00Z"},
        {"id": 2, "organization_id": ORG_DEFAULT_ID, "operator_user_id": 0,
         "operator_name": "", "action": "organization_select", "object_id": "2",
         "result": "success", "context": "organization_id=2 seat_limit=5",
         "created_at": "2026-01-10T08:30:00Z", "updated_at": "2026-01-10T08:30:00Z"},
        {"id": 3, "organization_id": ORG_DEFAULT_ID, "operator_user_id": ORG_ADMIN_USER_ID,
         "operator_name": "", "action": "organization_user_create", "object_id": "107",
         "result": "failure", "context": "reason=seat_limit field=username",
         "created_at": "2026-01-09T15:00:00Z", "updated_at": "2026-01-09T15:00:00Z"},
        {"id": 4, "organization_id": ORG_DEFAULT_ID, "operator_user_id": ORG_MEMBER_USER_ID,
         "operator_name": "alice", "action": "future_action", "object_id": "dev-x",
         "result": "future_result", "context": "custom=value boundary",
         "created_at": "2026-01-08T12:00:00Z", "updated_at": "2026-01-08T12:00:00Z"},
        {"id": 5, "organization_id": ORG_DEFAULT_ID, "operator_user_id": ORG_MEMBER_USER_ID,
         "operator_name": "alice", "action": "peer_assign", "object_id": "1",
         "object_guid": "0123456789abcdef0123456789abcdef", "result": "partial",
         "context": "", "created_at": "2026-01-07T12:00:00Z",
         "updated_at": "2026-01-07T12:00:00Z"},
    ]


def _positive_int(value):
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value if value > 0 else None
    if isinstance(value, str) and value.strip().isdigit():
        parsed = int(value.strip())
        return parsed if parsed > 0 else None
    return None


def _non_negative_int(value):
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value if value >= 0 else None
    if isinstance(value, str) and value.strip().isdigit():
        return int(value.strip())
    return None


def _page_slice(rows, query, default_size=10):
    page = _positive_int(query.get("page")) or 1
    requested = _positive_int(query.get("page_size")) or default_size
    size = min(requested, 10000)
    start = (page - 1) * size
    return page, size, rows[start:start + size]


class OrgMockAPI:
    """Stateful mock for the exact organization portal and auth endpoints.

    ``state = OrgMockAPI(actor="org_admin")`` is callable as a Playwright route
    handler. Mutations update in-memory lists so a refetch reflects the change.
    ``fail[path]`` injects an envelope error ``(code, message)`` (HTTP 200 by
    default, matching the Go Fail envelope) and ``override[path]`` replaces a
    successful payload. Every request is recorded and query-policy violations
    (missing/extra org_id) are collected for assert_query_policy().
    """

    def __init__(self, actor="org_admin", *, license_state="valid",
                 organizations=None, organization_page_cap=None,
                 login_requires_mfa=False, login_enrollment_required=False,
                 mfa_code="123456", mfa_status=None, disabled_login_users=None,
                 login_password="fixture-password", need_captcha=False,
                 login_ops=None, allow_register=False, auto_oidc=False,
                 oidc_auth_url="https://idp.example.test/authorize?state=org-oidc-state",
                 oidc_auth_code="org-oidc-state", fail=None, override=None,
                 token=ORG_TEST_TOKEN):
        self.token = token
        self.principal = {}
        self.mfa_statuses = {
            "admin": {"enabled": True, "required": True, "configured": True},
            "org_admin": {"enabled": True, "required": True, "configured": True},
            "org_operator": {"enabled": False, "required": False, "configured": True},
            "org_auditor": {"enabled": False, "required": False, "configured": True},
            "org_member": {"enabled": False, "required": False, "configured": True},
            "other": {"enabled": False, "required": False, "configured": True},
        }
        self.set_actor(actor)
        if isinstance(mfa_status, dict) and mfa_status:
            if any(isinstance(value, dict) for value in mfa_status.values()):
                for subject, value in mfa_status.items():
                    if isinstance(value, dict):
                        self.set_mfa_status(value, subject=subject)
            else:
                self.set_mfa_status(mfa_status)
        self.organizations = copy.deepcopy(
            organizations if organizations is not None else org_organizations_fixture())
        self.organization_page_cap = organization_page_cap
        self.members = {}
        self.groups = {}
        self.device_groups = {}
        self.peers = {}
        for org in self.organizations:
            org_id = int(org["id"])
            self.members[org_id] = org_members_fixture(org_id)
            self.groups[org_id] = org_groups_fixture(org_id)
            self.device_groups[org_id] = org_device_groups_fixture(org_id)
            self.peers[org_id] = org_peers_fixture(org_id)
        self.licenses = {}
        for org in self.organizations:
            self.licenses[int(org["id"])] = self._license_for_org(org, license_state)
        self.login_logs = org_login_logs_fixture()
        self.audit_conns = org_audit_conns_fixture()
        self.audit_files = org_audit_files_fixture()
        self.server_audits = org_server_audit_fixture()
        self.audit_events = []
        self.login_requires_mfa = login_requires_mfa
        self.login_enrollment_required = login_enrollment_required
        self.login_enrollment_completed = False
        self.login_enrollment_challenge = "org-mfa-enrollment"
        self.login_enrollment_proof = "org-enrollment-proof"
        self.mfa_code = mfa_code
        self.login_challenge = "org-mfa-challenge"
        self.login_password = login_password
        self.disabled_login_users = set(disabled_login_users or [])
        self.need_captcha = need_captcha
        self.login_ops = list(login_ops or [])
        self.allow_register = allow_register
        self.auto_oidc = auto_oidc
        self.oidc_auth_url = oidc_auth_url
        self.oidc_auth_code = oidc_auth_code
        self.fail = {}
        self.override = {}
        self.fail.update(self._normalize_map(fail))
        self.override.update(self._normalize_map(override))
        self.requests = []
        self.violations = []
        self.peer_delete_result = "deleted"
        self.peer_delete_reason = ""

    @staticmethod
    def _normalize_map(values):
        result = {}
        for key, value in (values or {}).items():
            normalized = key.replace("/api/admin/", "").strip("/")
            result[normalized] = value
        return result

    def _license_for_org(self, org, state):
        license_data = org_license_fixture(state)
        if str(state).replace("-", "_") != "over_quota":
            license_data["seat_limit"] = int(org.get("seat_limit") or 0)
            license_data["seats_used"] = sum(
                1 for member in self.members.get(int(org["id"]), [])
                if member.get("status") == 1 and member.get("role") == "self-service")
            email_usage = sum(1 for member in self.members.get(int(org["id"]), []))
            if email_usage:
                license_data["usage"]["users"] = email_usage
        return license_data

    def _mfa_subject_key(self):
        principal = self.principal
        if principal.get("role") == "admin":
            return "admin"
        if principal.get("organizations_enabled") is True and principal.get("role") == "self-service":
            role = principal.get("org_role")
            if role in ("org_admin", "org_operator", "org_auditor", "org_member"):
                return role
        return "other"

    def set_mfa_status(self, status, *, subject=None):
        key = subject if subject is not None else self._mfa_subject_key()
        current = dict(self.mfa_statuses.get(key, self.mfa_statuses["other"]))
        current.update(status or {})
        self.mfa_statuses[key] = current

    def _mfa_status_for_current(self):
        key = self._mfa_subject_key()
        return copy.deepcopy(self.mfa_statuses.get(key, self.mfa_statuses["other"]))

    def set_actor(self, actor, *, token=None):
        if token is not None:
            self.token = token
        self.actor = actor
        self.principal = org_actor_principal(actor, token=self.token)

    def set_license(self, state, org_id=None):
        if org_id is None:
            for org in self.organizations:
                self.licenses[int(org["id"])] = self._license_for_org(org, state)
            return
        org = self._find_org(org_id)
        if org:
            self.licenses[int(org["id"])] = self._license_for_org(org, state)

    def inject_fail(self, path, code, message, *, status=200):
        self.fail[self._normalize_map({path: None}).popitem()[0]] = (code, message, status)

    def clear_fail(self, path):
        self.fail.pop(self._normalize_map({path: None}).popitem()[0], None)

    def assert_query_policy(self):
        if self.violations:
            raise AssertionError("organization query policy violations: " + "; ".join(self.violations))

    def requests_for(self, path, method=None):
        return [
            entry for entry in self.requests
            if entry["path"] == path and (method is None or entry["method"] == method)
        ]

    def _is_global_admin(self):
        return (self.principal.get("role") == "admin" and
                self.principal.get("organizations_enabled") is True)

    def _organizations_enabled(self):
        return self.principal.get("organizations_enabled") is True

    def _org_permissions(self):
        if not self._organizations_enabled():
            return []
        principal = self.principal
        if isinstance(principal.get("org_permissions"), list):
            return [value for value in principal["org_permissions"] if isinstance(value, str)]
        role = principal.get("org_role")
        if role == "org_admin":
            return list(ORG_ALL_PERMISSIONS)
        if role == "org_operator":
            return list(ORG_OPERATOR_PERMISSIONS)
        if role == "org_auditor":
            return list(ORG_AUDITOR_PERMISSIONS)
        return []

    def _is_org_principal(self):
        return (self._organizations_enabled() and
                self.principal.get("role") == "self-service" and
                self.principal.get("org_role") in ORG_ROLES and
                _positive_int(self.principal.get("organization_id")) is not None and
                bool(self._org_permissions()))

    def _can_org_permission(self, permission):
        if self._is_global_admin():
            return True
        return self._organizations_enabled() and permission in self._org_permissions()

    @staticmethod
    def _required_org_permission(rel, method):
        if rel in ("org/current", "org/dashboard"):
            return "org.read"
        if rel == "org/license":
            return "org.license.read"
        if rel == "org/users":
            return "org.users.read"
        if rel.startswith("org/users/detail/"):
            return "org.users.read"
        if rel == "org/users/create":
            return "org.users.create"
        if rel in ("org/users/update", "org/users/status"):
            return "org.users.update"
        if rel == "org/users/delete":
            return "org.users.delete"
        if rel == "org/users/changePwd":
            return "org.users.password_reset"
        if rel in ("org/group/list", "org/device_group/list") or rel.startswith("org/device_group/detail/"):
            return "org.groups.read"
        if rel in ("org/device_group/create", "org/device_group/update", "org/device_group/delete"):
            return "org.groups.manage"
        if rel == "org/peer/list" or rel.startswith("org/peer/detail/"):
            return "org.devices.read"
        if rel == "org/peer/status":
            return "org.devices.update"
        if rel == "org/peer/assign":
            return "org.devices.assign"
        if rel == "org/peer/delete":
            return "org.devices.delete"
        if rel in ("org/login_log/list", "org/audit_conn/list",
                   "org/audit_file/list", "org/server_audit/list"):
            return "org.audit.read"
        return None

    def _find_org(self, org_id):
        for org in self.organizations:
            if int(org["id"]) == int(org_id):
                return org
        return None

    @staticmethod
    def _trimmed_org_name(value):
        return value.strip() if isinstance(value, str) else ""

    @staticmethod
    def _is_valid_seat_limit(value):
        return isinstance(value, int) and not isinstance(value, bool) and value >= 0

    def _record_organization_audit(self, action, org_id, object_id, context=""):
        now = "2026-01-10T10:00:00Z"
        entry = {
            "id": max([int(row.get("id") or 0) for row in self.server_audits] + [0]) + 1,
            "organization_id": int(org_id),
            "operator_user_id": self.principal.get("id") or GLOBAL_ADMIN_USER_ID,
            "operator_name": self.principal.get("username") or "global.admin",
            "action": action,
            "object_id": str(object_id),
            "result": "success",
            "context": context,
            "created_at": now,
            "updated_at": now,
        }
        self.server_audits.append(entry)
        self.audit_events.append({
            "action": action,
            "organization_id": int(org_id),
            "object_id": str(object_id),
            "context": context,
        })

    def _dispatch_organization_management(self, route, method, rel, query, body):
        if not self._is_global_admin():
            self.violations.append(
                f"{rel} called by non-global {self.principal.get('role')}/{self.principal.get('org_role')}")
            return self._error(route, 403, "NoAccess")
        if rel == "organization/list" and method == "GET":
            return self._success(route, self._list_organizations(query))
        if rel.startswith("organization/detail/") and method == "GET":
            org_id = _positive_int(rel.rsplit("/", 1)[-1])
            org = self._find_org(org_id) if org_id is not None else None
            if org is None:
                return self._error(route, 101, "Item not found.")
            return self._success(route, copy.deepcopy(org))
        if rel == "organization/create" and method == "POST":
            data = body if isinstance(body, dict) else {}
            name = self._trimmed_org_name(data.get("name"))
            if not name:
                return self._error(route, 101, "organization name is required")
            if len(name) > 128:
                return self._error(route, 101, "organization name must be at most 128 characters")
            seat_limit = data.get("seat_limit", 0)
            if not self._is_valid_seat_limit(seat_limit):
                return self._error(route, 101, "seat_limit must not be negative")
            now = "2026-01-10T10:00:00Z"
            new_id = max([int(org["id"]) for org in self.organizations] + [1]) + 1
            created = {
                "id": new_id, "name": name, "status": 1, "seat_limit": seat_limit,
                "created_at": now, "updated_at": now,
            }
            self.organizations.append(created)
            self.members[new_id] = []
            self.groups[new_id] = [
                _org_group(new_id, new_id * 100 + 1, "Default Group"),
                _org_group(new_id, new_id * 100 + 2, "Share Group", 2),
            ]
            self.device_groups[new_id] = []
            self.peers[new_id] = []
            self.licenses[new_id] = self._license_for_org(created, "valid")
            self._record_organization_audit(
                "organization_create", new_id, new_id, f"seat_limit={seat_limit}")
            return self._success(route, copy.deepcopy(created))
        if rel == "organization/update" and method == "POST":
            data = body if isinstance(body, dict) else {}
            org_id = data.get("id")
            if isinstance(org_id, bool) or not isinstance(org_id, int) or org_id <= 0:
                return self._error(route, 101, "organization id is required")
            org = self._find_org(org_id)
            if org is None:
                return self._error(route, 101, "Item not found.")
            updates = {}
            if "name" in data and data.get("name") is not None:
                name = self._trimmed_org_name(data.get("name"))
                if not name:
                    return self._error(route, 101, "organization name is required")
                if len(name) > 128:
                    return self._error(route, 101, "organization name must be at most 128 characters")
                updates["name"] = name
            if "seat_limit" in data and data.get("seat_limit") is not None:
                seat_limit = data.get("seat_limit")
                if not self._is_valid_seat_limit(seat_limit):
                    return self._error(route, 101, "seat_limit must not be negative")
                updates["seat_limit"] = seat_limit
            if "status" in data and data.get("status") is not None:
                status = data.get("status")
                if isinstance(status, bool) or status not in (0, 1):
                    return self._error(route, 101, "organization status must be 0 or 1")
                updates["status"] = int(status)
            if not updates:
                return self._error(route, 101, "no organization fields to update")
            org.update(updates)
            org["updated_at"] = "2026-01-10T10:00:00Z"
            summary = " ".join(f"{key}={value}" for key, value in sorted(updates.items()))
            self._record_organization_audit("organization_update", org_id, org_id, summary)
            return self._success(route, copy.deepcopy(org))
        if rel == "organization/disable" and method == "POST":
            data = body if isinstance(body, dict) else {}
            org_id = data.get("id")
            if isinstance(org_id, bool) or not isinstance(org_id, int) or org_id <= 0:
                return self._error(route, 101, "organization id is required")
            org = self._find_org(org_id)
            if org is None:
                return self._error(route, 101, "Item not found.")
            org["status"] = 0
            org["updated_at"] = "2026-01-10T10:00:00Z"
            self._record_organization_audit("organization_disable", org_id, org_id, "status=disabled")
            return self._success(route, copy.deepcopy(org))
        if rel == "organization/delete" and method == "POST":
            data = body if isinstance(body, dict) else {}
            org_id = data.get("id")
            if isinstance(org_id, bool) or not isinstance(org_id, int) or org_id <= 0:
                return self._error(route, 101, "organization id is required")
            org = self._find_org(org_id)
            if org is None:
                return self._error(route, 101, "Item not found.")
            if org.get("status") != 0:
                return self._error(route, 101, "organization must be disabled before deletion")
            lowest_id = min(int(entry["id"]) for entry in self.organizations)
            if int(org["id"]) == lowest_id:
                return self._error(route, 101, "default organization cannot be deleted")
            groups = self.groups.get(org_id) or []
            group_types = [group.get("type") for group in groups]
            if (self.members.get(org_id) or self.peers.get(org_id) or
                    self.device_groups.get(org_id) or len(groups) != 2 or
                    group_types.count(1) != 1 or group_types.count(2) != 1):
                return self._error(route, 101, "organization is not empty")
            self.organizations = [entry for entry in self.organizations if int(entry["id"]) != org_id]
            for store in (self.members, self.groups, self.device_groups, self.peers, self.licenses):
                store.pop(org_id, None)
            self._record_organization_audit("organization_delete", 0, org_id)
            return self._success(route, None)
        return self._error(route, 404, "Unexpected test API", status=404)

    def _success(self, route, data):
        route.fulfill(json={"code": 0, "data": data})

    def _error(self, route, code, message, *, status=200):
        route.fulfill(status=status, json={"code": int(code), "message": message, "data": None})

    def _apply_failure(self, route, rel):
        failure = self.fail.get(rel)
        if failure is None:
            return False
        if callable(failure):
            failure = failure(self, route)
            if failure is None:
                return False
        if isinstance(failure, dict):
            code = failure.get("code", 500)
            message = failure.get("message", "")
            status = failure.get("status", 200)
        elif len(failure) >= 3:
            code, message, status = failure[0], failure[1], failure[2]
        else:
            code, message = failure[0], failure[1]
            status = 200
        self._error(route, code, message, status=status)
        return True

    def _login_payload(self):
        payload = copy.deepcopy(self.principal)
        payload.setdefault("token", self.token)
        return payload

    def _dashboard(self, org_id):
        members = self.members.get(org_id, [])
        peers = self.peers.get(org_id, [])
        groups = self.groups.get(org_id, [])
        device_groups = self.device_groups.get(org_id, [])
        return {
            "organization_id": org_id,
            "total_users": len(members),
            "enabled_users": sum(1 for m in members if m.get("status") == 1),
            "disabled_users": sum(1 for m in members if m.get("status") != 1),
            "total_groups": len(groups),
            "total_device_groups": len(device_groups),
            "total_devices": sum(1 for p in peers if p.get("match_state") == 1),
        }

    def _check_non_org_query(self, rel, query):
        if "org_id" in query:
            self.violations.append(f"{rel} must not send org_id")

    def _resolve_org_scope(self, route, rel, query):
        if not self._organizations_enabled():
            self.violations.append(f"organization endpoint {rel} called while disabled")
            self._error(route, 404, "Not found", status=404)
            return None
        if self._is_global_admin():
            raw = query.get("org_id")
            org_id = _positive_int(raw)
            if org_id is None:
                self.violations.append(f"global admin {rel} is missing org_id")
                self._error(route, 403, "NoAccess")
                return None
            org = self._find_org(org_id)
            if not org or org.get("status") != 1:
                self.violations.append(f"global admin {rel} requested disabled/unknown org {org_id}")
                self._error(route, 403, "NoAccess")
                return None
            return org_id
        if self._is_org_principal():
            if "org_id" in query:
                self.violations.append(f"{self.principal.get('org_role')} {rel} sent org_id")
            org_id = _positive_int(self.principal.get("organization_id"))
            org = self._find_org(org_id) if org_id is not None else None
            if not org or org.get("status") != 1:
                self._error(route, 403, "NoAccess")
                return None
            return org_id
        self.violations.append(
            f"unexpected organization request {rel} for role {self.principal.get('role')}/{self.principal.get('org_role')}")
        self._error(route, 403, "NoAccess")
        return None

    def _list_organizations(self, query):
        total = len(self.organizations)
        page = _positive_int(query.get("page")) or 1
        requested = _positive_int(query.get("page_size")) or 10
        size = min(requested, 10000)
        if self.organization_page_cap:
            size = min(size, int(self.organization_page_cap))
        start = (page - 1) * size
        rows = copy.deepcopy(self.organizations[start:start + size])
        return {"list": rows, "total": total, "page": page, "page_size": size}

    def _org_dispatch(self, route, method, rel, query, body, org_id):
        members = self.members.setdefault(org_id, [])
        groups = self.groups.setdefault(org_id, [])
        device_groups = self.device_groups.setdefault(org_id, [])
        peers = self.peers.setdefault(org_id, [])
        now = "2026-01-10T10:00:00Z"

        if rel == "org/current":
            org = self._find_org(org_id)
            return self._success(route, copy.deepcopy(org))
        if rel == "org/dashboard":
            return self._success(route, self._dashboard(org_id))
        if rel == "org/license":
            return self._success(route, copy.deepcopy(self.licenses.get(org_id) or org_license_fixture()))
        if rel == "org/users" and method == "GET":
            rows = list(members)
            username = (query.get("username") or "").strip().lower()
            email = (query.get("email") or "").strip().lower()
            if username:
                rows = [row for row in rows if username in (row.get("username") or "").lower()]
            if email:
                rows = [row for row in rows if email in (row.get("email") or "").lower()]
            sort_by = query.get("sort_by") or "username"
            if sort_by not in ("username", "nickname", "created_at"):
                sort_by = "username"
            rows.sort(key=lambda row: (str(row.get(sort_by) or ""), row.get("id") or 0),
                      reverse=query.get("sort_order") == "desc")
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        if rel.startswith("org/users/detail/"):
            user_id = _positive_int(rel.rsplit("/", 1)[-1])
            member = next((row for row in members if row.get("id") == user_id), None)
            if member is None:
                return self._error(route, 101, "Item not found.")
            return self._success(route, copy.deepcopy(member))
        if rel == "org/users/create" and method == "POST":
            data = body or {}
            username = str(data.get("username") or "")
            email = str(data.get("email") or "")
            if username and any(row.get("username") == username for row in members):
                return self._error(route, 101, "username already exists")
            if email and any(row.get("email") == email for row in members):
                return self._error(route, 101, "email already exists")
            existing_ids = [int(row.get("id") or 0) for row in members]
            new_id = (max(existing_ids) + 1) if existing_ids else (org_id * 100 + 1)
            members.append({
                "id": new_id, "username": username, "email": email,
                "nickname": str(data.get("nickname") or ""), "avatar": "",
                "group_id": _non_negative_int(data.get("group_id")) or 0,
                "role": "self-service", "organization_id": org_id,
                "org_role": data.get("org_role") or "org_member",
                "status": _non_negative_int(data.get("status")) or 1,
                "remark": str(data.get("remark") or ""),
                "created_at": now, "updated_at": now,
            })
            return self._success(route, None)
        if rel == "org/users/update" and method == "POST":
            data = body or {}
            user_id = _positive_int(data.get("id"))
            member = next((row for row in members if row.get("id") == user_id), None)
            if member is None:
                return self._error(route, 101, "Item not found.")
            for key in ("username", "email", "nickname", "remark", "org_role"):
                if key in data:
                    member[key] = data[key]
            if "group_id" in data:
                member["group_id"] = _non_negative_int(data.get("group_id")) or 0
            member["updated_at"] = now
            return self._success(route, None)
        if rel == "org/users/status" and method == "POST":
            data = body or {}
            member = next((row for row in members if row.get("id") == _positive_int(data.get("id"))), None)
            if member is None:
                return self._error(route, 101, "Item not found.")
            member["status"] = _non_negative_int(data.get("status")) or 1
            member["updated_at"] = now
            return self._success(route, None)
        if rel == "org/users/delete" and method == "POST":
            data = body or {}
            member = next((row for row in members if row.get("id") == _positive_int(data.get("id"))), None)
            if member is None:
                return self._error(route, 101, "Item not found.")
            if data.get("permanent") is True:
                members.remove(member)
            else:
                member["status"] = 2
                member["updated_at"] = now
            return self._success(route, None)
        if rel == "org/users/changePwd" and method == "POST":
            data = body or {}
            member = next((row for row in members if row.get("id") == _positive_int(data.get("id"))), None)
            if member is None:
                return self._error(route, 101, "Item not found.")
            member["updated_at"] = now
            return self._success(route, None)
        if rel == "org/group/list" and method == "GET":
            rows = list(groups)
            name = (query.get("name") or "").strip().lower()
            if name:
                rows = [row for row in rows if name in (row.get("name") or "").lower()]
            rows.sort(key=lambda row: (str(row.get("name") or ""), row.get("id") or 0),
                      reverse=query.get("sort_order") == "desc")
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        if rel == "org/device_group/list" and method == "GET":
            rows = list(device_groups)
            name = (query.get("name") or "").strip().lower()
            if name:
                rows = [row for row in rows if name in (row.get("name") or "").lower()]
            rows.sort(key=lambda row: (str(row.get("name") or ""), row.get("id") or 0),
                      reverse=query.get("sort_order") == "desc")
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        if rel.startswith("org/device_group/detail/"):
            group_id = _positive_int(rel.rsplit("/", 1)[-1])
            group = next((row for row in device_groups if row.get("id") == group_id), None)
            if group is None:
                return self._error(route, 101, "Item not found.")
            return self._success(route, copy.deepcopy(group))
        if rel == "org/device_group/create" and method == "POST":
            data = body or {}
            new_id = max([int(row.get("id") or 0) for row in device_groups] + [org_id * 10]) + 1
            device_groups.append({
                "id": new_id, "organization_id": org_id, "name": data.get("name") or "",
                "created_at": now, "updated_at": now,
            })
            return self._success(route, None)
        if rel == "org/device_group/update" and method == "POST":
            data = body or {}
            group = next((row for row in device_groups
                          if row.get("id") == _positive_int(data.get("id"))), None)
            if group is None:
                return self._error(route, 101, "Item not found.")
            if "name" in data:
                group["name"] = data.get("name") or ""
            group["updated_at"] = now
            return self._success(route, None)
        if rel == "org/device_group/delete" and method == "POST":
            data = body or {}
            group_id = _positive_int(data.get("id"))
            group = next((row for row in device_groups if row.get("id") == group_id), None)
            if group is None:
                return self._error(route, 101, "Item not found.")
            device_groups.remove(group)
            for peer in peers:
                if peer.get("group_id") == group_id:
                    peer["group_id"] = 0
            return self._success(route, None)
        if rel == "org/peer/list" and method == "GET":
            # Mirror model.PeerCatalogScope: the default catalog contains
            # matched registrations only; other states need an explicit filter.
            catalog_match = (
                _non_negative_int(query.get("match_state"))
                if query.get("match_state") is not None
                else 1
            )
            rows = []
            for peer in peers:
                if catalog_match is None or peer.get("match_state") != catalog_match:
                    continue
                if query.get("id") and query["id"] not in str(peer.get("id") or ""):
                    continue
                if query.get("hostname") and query["hostname"].lower() not in (peer.get("hostname") or "").lower():
                    continue
                if query.get("alias") and query["alias"].lower() not in (peer.get("alias") or "").lower():
                    continue
                if query.get("username") and query["username"].lower() not in (peer.get("username") or "").lower():
                    continue
                if query.get("ip") and query["ip"] not in str(peer.get("last_online_ip") or ""):
                    continue
                if query.get("uuids") and query["uuids"] != (peer.get("uuid") or ""):
                    continue
                if query.get("presence") and query["presence"] != (peer.get("presence") or "unknown"):
                    continue
                if query.get("assignment_state") is not None:
                    expected = _non_negative_int(query.get("assignment_state"))
                    if expected is not None and peer.get("assignment_state") != expected:
                        continue
                if query.get("group_id") is not None:
                    expected = _non_negative_int(query.get("group_id"))
                    if expected is not None and int(peer.get("group_id") or 0) != expected:
                        continue
                rows.append(peer)
            sort_by = query.get("sort_by") or ""
            if sort_by in ("id", "hostname", "last_online_time", "created_at"):
                rows.sort(key=lambda row: (str(row.get(sort_by) or ""), row.get("row_id") or 0),
                          reverse=query.get("sort_order") == "desc")
            else:
                rows.sort(key=lambda row: row.get("row_id") or 0)
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
                "snapshot_at": 1768035600, "presence_window_seconds": 60,
            })
        if rel.startswith("org/peer/detail/"):
            row_id = _positive_int(rel.rsplit("/", 1)[-1])
            peer = next((row for row in peers if row.get("row_id") == row_id), None)
            if peer is None:
                return self._error(route, 101, "Item not found.")
            detail = copy.deepcopy(peer)
            detail["presence_snapshot_at"] = 1768035600
            return self._success(route, detail)
        if rel == "org/peer/status" and method == "POST":
            data = body or {}
            peer = next((row for row in peers if row.get("row_id") == _positive_int(data.get("row_id"))), None)
            if peer is None or peer.get("match_state") != 1:
                return self._error(route, 101, "Item not found.")
            peer["hbbs_status"] = int(data.get("status", 0))
            peer["hbbs_status_at"] = 1768035600
            return self._success(route, None)
        if rel == "org/peer/assign" and method == "POST":
            data = body or {}
            peer = next((row for row in peers if row.get("row_id") == _positive_int(data.get("row_id"))), None)
            if peer is None or peer.get("match_state") != 1:
                return self._error(route, 101, "Item not found.")
            if "user_id" in data:
                user_id = _non_negative_int(data.get("user_id")) or 0
                if user_id > 0 and not any(
                        member.get("id") == user_id and member.get("status") == 1
                        and member.get("role") == "self-service" for member in members):
                    return self._error(route, 101, "Item not found.")
                peer["user_id"] = user_id
                peer["assignment_state"] = 0 if user_id == 0 else 2
            if "group_id" in data:
                group_id = _non_negative_int(data.get("group_id")) or 0
                if group_id > 0 and not any(row.get("id") == group_id for row in device_groups):
                    return self._error(route, 101, "Item not found.")
                peer["group_id"] = group_id
            return self._success(route, {
                "row_id": peer.get("row_id"), "user_id": peer.get("user_id") or 0,
                "group_id": peer.get("group_id") or 0,
                "assignment_state": peer.get("assignment_state") or 0,
            })
        if rel == "org/peer/delete" and method == "POST":
            data = body or {}
            peer = next((row for row in peers if row.get("row_id") == _positive_int(data.get("row_id"))), None)
            if peer is None:
                return self._error(route, 101, "Item not found.")
            if self.peer_delete_result == "deleted":
                peer.update({
                    "match_state": 3, "user_id": 0, "group_id": 0, "assignment_state": 0,
                    "hbbs_status": None, "hbbs_status_at": 0, "presence": "unknown",
                    "quarantine_reason": "",
                })
            outcome = {"row_id": peer.get("row_id"), "id": peer.get("id") or "",
                       "result": self.peer_delete_result}
            if self.peer_delete_reason:
                outcome["reason"] = self.peer_delete_reason
            return self._success(route, outcome)
        if rel == "org/login_log/list" and method == "GET":
            rows = list(self.login_logs)
            if query.get("user_id") is not None:
                expected = _non_negative_int(query.get("user_id"))
                if expected is not None:
                    rows = [row for row in rows if row.get("user_id") == expected]
            rows.sort(key=lambda row: str(row.get("created_at") or ""),
                      reverse=query.get("sort_order") != "asc")
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        if rel == "org/audit_conn/list" and method == "GET":
            rows = list(self.audit_conns)
            if query.get("peer_id"):
                rows = [row for row in rows if row.get("peer_id") == query["peer_id"]]
            if query.get("from_peer"):
                rows = [row for row in rows if row.get("from_peer") == query["from_peer"]]
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        if rel == "org/audit_file/list" and method == "GET":
            rows = list(self.audit_files)
            if query.get("peer_id"):
                rows = [row for row in rows if row.get("peer_id") == query["peer_id"]]
            if query.get("from_peer"):
                rows = [row for row in rows if row.get("from_peer") == query["from_peer"]]
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        if rel == "org/server_audit/list" and method == "GET":
            rows = list(self.server_audits)
            if query.get("action"):
                rows = [row for row in rows if row.get("action") == query["action"]]
            if query.get("result"):
                rows = [row for row in rows if row.get("result") == query["result"]]
            if query.get("object_id"):
                rows = [row for row in rows if query["object_id"] in (row.get("object_id") or "")]
            if query.get("object_guid"):
                rows = [row for row in rows if row.get("object_guid") == query["object_guid"]]
            if query.get("operator_user_id") is not None:
                expected = _non_negative_int(query.get("operator_user_id"))
                if expected is not None:
                    rows = [row for row in rows if row.get("operator_user_id") == expected]
            rows.sort(key=lambda row: str(row.get("created_at") or ""),
                      reverse=query.get("sort_order") != "asc")
            page, size, page_rows = _page_slice(rows, query)
            return self._success(route, {
                "list": copy.deepcopy(page_rows), "total": len(rows),
                "page": page, "page_size": size,
            })
        return self._error(route, 404, "Unexpected test API", status=404)

    def _license_mutation_blocked(self, org_id, rel, method):
        if method != "POST":
            return False
        # Mirrors api/http/router/admin.go and peer_assignment.go under the
        # approved Q10-A expiry scope: user mutations, device-group create and
        # peer assign reject with 402 while reads and remediation stay open.
        gated = {
            "org/users/create", "org/users/update", "org/users/status",
            "org/users/delete", "org/users/changePwd", "org/device_group/create",
            "org/peer/assign",
        }
        if rel not in gated:
            return False
        license_data = self.licenses.get(org_id) or {}
        return license_data.get("enforced") is True and license_data.get("state") == "expired"

    def _dispatch_org(self, route, method, rel, query, body):
        org_id = self._resolve_org_scope(route, rel, query)
        if org_id is None:
            return
        permission = self._required_org_permission(rel, method)
        if permission is not None and not self._can_org_permission(permission):
            self.violations.append(
                f"{self.principal.get('org_role') or self.principal.get('role')} {rel} missing {permission}")
            self._error(route, 403, "NoAccess")
            return
        if self._license_mutation_blocked(org_id, rel, method):
            self._error(route, 402, "license expired")
            return
        self._org_dispatch(route, method, rel, query, body, org_id)

    def _login_actor(self, username):
        if self.principal.get("username") == username:
            return None, self.principal
        for name, definition in ORG_ACTOR_DEFINITIONS.items():
            if definition.get("username") == username:
                return name, definition
        return None, None

    def _login_success_payload(self, actor_name, definition):
        if actor_name is None:
            return copy.deepcopy(definition)
        return org_actor_principal(actor_name, token=self.token)

    def _login_failure(self, route, username, password):
        actor_name, actor_def = self._login_actor(username)
        if actor_def is None or password != self.login_password:
            self._error(route, 101, "UsernameOrPasswordError")
            return True
        if username in self.disabled_login_users:
            self._error(route, 101, "UserDisabled")
            return True
        if actor_def.get("organizations_enabled") is True:
            org_id = _positive_int(actor_def.get("organization_id"))
            if org_id is not None:
                org = self._find_org(org_id)
                if org is None or org.get("status") != 1:
                    self._error(route, 101, "organization is disabled")
                    return True
        return False

    def __call__(self, route):
        request = route.request
        method = request.method
        parsed = urlsplit(request.url)
        rel = parsed.path.split("/api/admin/", 1)[-1].strip("/")
        raw_query = parse_qs(parsed.query, keep_blank_values=True)
        query = {key: values[-1] for key, values in raw_query.items()}
        body = None
        if method == "POST":
            try:
                body = request.post_data_json
            except Exception:
                body = request.post_data
        self.requests.append({
            "method": method, "path": rel,
            "query": dict(query), "raw_query": parsed.query, "body": body,
        })
        if not rel.startswith("org/"):
            self._check_non_org_query(rel, query)
        if self._apply_failure(route, rel):
            return
        if rel in self.override:
            return self._success(route, copy.deepcopy(self.override[rel]))
        if rel in ("organization/list",) or rel.startswith("organization/"):
            return self._dispatch_organization_management(route, method, rel, query, body)
        if rel.startswith("org/"):
            return self._dispatch_org(route, method, rel, query, body)
        if rel == "user/current":
            return self._success(route, self._login_payload())
        if rel == "user/2fa" and method == "GET":
            return self._success(route, self._mfa_status_for_current())
        if rel == "user/myOauth":
            return self._success(route, [])
        if rel == "login-options":
            return self._success(route, {
                "ops": list(self.login_ops), "disable_pwd": False,
                "register": bool(self.allow_register and not self._organizations_enabled()),
                "need_captcha": self.need_captcha,
                "auto_oidc": self.auto_oidc,
            })
        if rel == "login" and method == "POST":
            data = body if isinstance(body, dict) else {}
            username = str(data.get("username") or "")
            password = str(data.get("password") or "")
            if self.need_captcha and not str(data.get("captcha") or "").strip():
                return self._error(route, 101, "CaptchaError")
            if self._login_failure(route, username, password):
                return
            if self.login_enrollment_required and not self.login_enrollment_completed:
                return self._success(route, {
                    "mfa_required": True,
                    "challenge": self.login_enrollment_challenge,
                    "enrollment": {
                        "qr": "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==",
                        "secret": "JBSWY3DPEHPK3PXP",
                        "proof": self.login_enrollment_proof,
                    },
                })
            if self.login_requires_mfa or self.login_enrollment_required:
                return self._success(route, {
                    "mfa_required": True, "challenge": self.login_challenge,
                })
            actor_name, actor_def = self._login_actor(username)
            return self._success(route, self._login_success_payload(actor_name, actor_def))
        if rel == "login/2fa" and method == "POST":
            data = body if isinstance(body, dict) else {}
            if (self.login_enrollment_required and
                    data.get("challenge") == self.login_enrollment_challenge):
                if (data.get("code") == self.mfa_code and
                        data.get("proof") == self.login_enrollment_proof):
                    self.login_enrollment_completed = True
                    return self._success(route, {
                        "recovery_codes": [f"recovery-code-{index:02d}" for index in range(1, 11)],
                    })
                return self._error(route, 101, "Invalid or expired setup; sign in again if necessary")
            if data.get("challenge") == self.login_challenge and data.get("code") == self.mfa_code:
                if self.login_enrollment_required and not self.login_enrollment_completed:
                    return self._error(route, 101, "Invalid verification")
                return self._success(route, self._login_payload())
            return self._error(route, 400, "Invalid authentication code")
        if rel == "oidc/auth" and method == "POST":
            return self._success(route, {"code": self.oidc_auth_code, "url": self.oidc_auth_url})
        if rel == "oidc/auth-query" and method == "GET":
            return self._success(route, self._login_payload())
        if rel == "user/register" and method == "POST":
            return self._success(route, self._login_payload())
        if rel == "oauth/info" and method == "GET":
            return self._success(route, {
                "id": "", "op": "oidc", "third_name": "Test Identity Provider",
                "action": "bind", "device_type": "webadmin",
            })
        if rel == "oauth/bindConfirm" and method == "POST":
            return self._success(route, {"op": "oidc", "device_type": "webadmin"})
        if rel == "logout" and method == "POST":
            return self._success(route, None)
        if rel == "captcha" and method == "GET":
            return self._success(route, {
                "captcha": {"id": "captcha-1", "b64": "data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="},
            })
        principal = self.principal
        mock_sidebar_api(
            route,
            route_names=principal.get("route_names"),
            role=principal.get("role"),
            organizations_enabled=principal.get("organizations_enabled") is True,
            organization_id=principal.get("organization_id"),
            org_role=principal.get("org_role"),
            user_id=principal.get("id"),
            username=principal.get("username"),
            token=self.token,
        )
