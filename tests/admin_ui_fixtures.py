"""Shared Admin UI API fixtures, with native HBBS/HBBR wire-format samples."""
import copy
import json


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

def product_fixture(id_server="old.example", generation="generation-1"):
    def setting(name, value, locked=False):
        return {"name": name, "value": value, "desired": value, "source": "deployment" if locked else "env",
                "desired_source": "deployment" if locked else "env", "fallback": value,
                "fallback_source": "env", "locked": locked, "saved": False, "pending": False}
    return {
        "settings": [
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
        ],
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


def mock_sidebar_api(route, *, swagger=0, route_names=None, web_client=0, role=None):
    # All requests are intercepted in this isolated browser context only.
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    fixtures = {
        "user/current": {"id": 1, "username": "sidebar-test", "token": "sidebar-test-token",
                         "route_names": ["*"] if route_names is None else route_names,
                         "role": role or ("admin" if route_names is None else "self-service")},
        "config/admin": {"title": "DeskForge"},
        "config/app": {"web_client": web_client, "show_swagger": swagger},
        "config/server": {},
        "config/all": {"id_server": "old.example", "key": "public-key"},
        "config/product_settings": product_fixture(),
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
