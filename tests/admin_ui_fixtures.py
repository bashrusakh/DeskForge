"""Shared Admin UI API fixtures, with native HBBS/HBBR wire-format samples."""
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


def mock_sidebar_api(route, *, swagger=0, route_names=None, web_client=0):
    # All requests are intercepted in this isolated browser context only.
    path = route.request.url.split("?", 1)[0].split("/api/admin/", 1)[-1]
    fixtures = {
        "user/current": {"id": 1, "username": "sidebar-test", "token": "sidebar-test-token",
                         "route_names": ["*"] if route_names is None else route_names,
                         "role": "admin" if route_names is None else "user"},
        "config/admin": {"title": "DeskForge"},
        "config/app": {"web_client": web_client, "show_swagger": swagger},
        "config/server": {},
        "config/all": {"id_server": "old.example", "key": "public-key"},
        "config/product_settings": product_fixture(),
        "user/2fa": {"enabled": True, "required": True, "configured": True},
        "dashboard/stats": {"snapshot_at": 1000, "presence_window_seconds": 30,
                            "online_peers": 0, "total_peers": 0, "offline_peers": 0,
                            "unknown_peers": 0, "total_users": 0, "total_groups": 0,
                            "recent_logins": 0, "total_logins": 0},
        "dashboard/health": {"active_connections": 0, "usage": []},
        "login_log/list": {"list": [], "total": 0},
        "user/list": {"list": [], "total": 0},
        "device_group/list": {"list": [], "total": 0},
        "peer/list": peer_fixture(),
        "my/login_log/list": {"list": [], "total": 0},
    }
    if path not in fixtures:
        route.fulfill(status=404, json={"code": 404, "message": "Unexpected test API"})
        return
    route.fulfill(json={"code": 0, "data": fixtures[path]})


