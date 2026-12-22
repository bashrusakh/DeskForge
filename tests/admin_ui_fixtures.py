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


