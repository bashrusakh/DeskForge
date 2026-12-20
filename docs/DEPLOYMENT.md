# Deployment and environment

Variable defaults are in [`.env.example`](../.env.example).

## Fresh install

Run the [installer](../README.md#quick-start) with Docker access. It creates
missing files in `/opt/stacks/deskforge` (override with `DESKFORGE_INSTALL_DIR`),
generates independent JWT and secret-encryption keys and starts the published
image. Existing configuration and permissions are preserved; new template options
are appended as comments after a successful update, with a private `.env` backup.

Updates reuse the existing containers' Compose project, directory and files.
Without an existing container, explicit `COMPOSE_FILE` (shell before `.env`)
takes precedence over Compose auto-discovery, including overrides. A lone
`compose.standalone.yaml` is selected automatically; a fresh installation
without a domain uses `compose.yaml`. For ambiguous file selection, set
`COMPOSE_FILE`; for conflicting deployments or missing existing configuration,
resolve the conflict or restore the original files before retrying.

Fresh installs enable the WebSocket gateway and administrator 2FA.
The installer reports the admin URL and a command to retrieve the initial
password. For manual installs, use `docker compose logs | grep "Admin Password"`
with the deployment's Compose file and project name. Sign in as `admin` at
`http://<host>:21114/admin/` (standard HTTP); configure HTTPS before remote login.

### Manual setup

For a fresh deployment without the installer, download
[`compose.yaml`](../compose.yaml) and [`.env.example`](../.env.example) into a
private directory, naming the latter `.env`. Set independent random values
for `RUSTDESK_API_JWT_KEY` and `SECRET_ENCRYPTION_KEY` (run
`openssl rand -hex 32` separately for each) and restrict `.env` to mode 600.
For standard installation, start with `docker compose up -d`. For migration or
standalone HTTPS, complete the respective setup below before the first start.
Set remote `RUSTDESK_API_RUSTDESK_*` addresses in `.env` to values clients can reach;
`RELAY` may remain blank or name the externally reachable address of the same HBBR
that runs with HBBS (a relay on another node cannot be correlated for admission,
see below). Use `https://`/`wss://` only when TLS is configured. Keep the existing JWT
on subsequent deployments.
Persistent directories are `data/server` (`/data`),
`data/api` (`/app/data`), and `data/uploads` (`/app/resources/public/upload`). Admin panel:
`http://<host>:21114/admin/`, login `admin`. The generated password is printed once in
the container log; retrieve it without exposing other log lines:
If restoring an existing deployment, restore its original keys and configuration
rather than generating replacements. The installer refuses to start with existing
`data/` but no `.env`, or with an existing `.env` missing a nonblank
`SECRET_ENCRYPTION_KEY`. It never changes existing configuration values. Restore the
original key if one was used; only if no previous key was used, generate a new
one with `openssl rand -hex 32` and set it in `.env` before rerunning.

### Configuration and network

Relay authorization is delivered locally: HBBS pushes a short-lived grant to
the local HBBR command port over loopback before a relay can pair. The
advertised relay address is only what clients are told; the grant always goes
to `127.0.0.1` on the chosen relay entry's port (or `HBBR_PORT`, default 21117
when the entry has no port). Grants are create-once and expire after 30
seconds; a parked relay leg is bounded by the same lifetime.

The supported topology for relay admission is HBBS and HBBR sharing a host and
loopback namespace, as in the shipped single-image deployment. With HBBR on
another node the grant reaches only the local command port, so the remote HBBR
denies the pair (or HBBS refuses the attempt when no local command port is
reachable). A split relay deployment is a proven boundary, not a silently
broken configuration, and correlating it would need a wire/contract change.

Several HBBR nodes may run on that host: list each in `RELAY_SERVERS` with its
own port (for example `relay1:21117,relay2:21118`). HBBS splits each scope's
channel cap across the configured relay list (see [Relay commercial
context](#relay-commercial-context)), so the nodes together enforce one global
ceiling instead of each admitting the whole cap. All relay nodes must be local
to HBBS for grant delivery; a relay on another host remains the proven
boundary above.

Keep the deployment directory and `.env` accessible only to trusted administrators.
Docker access is root-equivalent for a standard rootful daemon. New deployment and data
directories use mode `770`, Compose `640`, and `.env` `600`. With sudo, new files
and directories belong to the invoking user and group. Existing permissions and ownership
are unchanged.

## Web client

The built-in web client is enabled by default (`app.web-client: 1` in the
bundled API configuration). Both standard and standalone Compose deployments
inherit this default unless `.env` overrides it.

Open `/webclient/` on the public API origin: it redirects to the Vue web
client at `/webclient/ui/`. To disable browser-based remote sessions, set
`RUSTDESK_API_APP_WEB_CLIENT=0` in `.env`; set it to `1` to re-enable them.
Apply the change from the deployment directory:
Edit `.env` and apply changes from the deployment directory:

```bash
docker compose up -d
```

Use sudo if required. A container restart does not reload environment changes.
For standalone deployments, add `-f compose.standalone.yaml` to Compose commands.

Set `RUSTDESK_API_RUSTDESK_*` addresses to client-reachable endpoints.
`RELAY` specifies the comma-separated, client-reachable relay servers announced
by HBBS. The bundled launcher passes a nonempty `RELAY` as an explicit argument,
which takes precedence over the legacy `RELAY-SERVERS` / `RELAY_SERVERS` names.
`RENDEZVOUS_SERVERS` and `SOFTWARE_URL` are accepted as portable aliases for their
hyphenated Rust arguments; explicit CLI/INI and existing hyphenated settings win.

HBBS limits incoming TCP, WebSocket and NAT-helper control messages to 64 KiB
by default (transport payload including encryption overhead, excluding framing).
Set `MAX_MESSAGE_KB` in the deployment environment to an integer from 1 to 65536
if large native online-status queries require it; invalid explicit values fail
startup. WebSocket frames remain capped at 16 MiB even with a larger message
limit. The setting is read at HBBS startup. For the bundled Compose deployment,
change `.env` and run `docker compose up -d` with the same Compose files used
for deployment to recreate the container with its updated environment; restarting
an existing container does not reload `.env`. For direct binary deployments,
restart HBBS with the new environment or INI value.
Existing installations inherit the new default unless explicitly configured.
Stock RustDesk sends online-status ID lists without batching; for example, a
list of 10,000 ten-character IDs exceeds 64 KiB. Such installations should set
`MAX_MESSAGE_KB=256` before upgrading (or size the limit for their actual list).
The limit does not affect HBBR session traffic or UDP. No client update is needed
for requests within the limit.

| Purpose | Default endpoint |
| --- | --- |
| API / admin / browser gateway | TCP 21114 |
| NAT test | TCP 21115 |
| ID server | TCP/UDP 21116 |
| Relay | TCP 21117 |
| Metrics / health (optional) | TCP `<HBBS_METRICS_PORT>` / `<HBBR_METRICS_PORT>` (operator-chosen; off by default) |

Open required ports at the host and upstream firewall. The standard Compose
keeps WS 21118/21119 internal. For public access, configure [standalone HTTPS](#standalone-https)
or an [external reverse proxy](#external-reverse-proxy).

Persistent storage: `data/server`, `data/api`, `data/uploads`, and the named
`rdgen-data` volume. Keep the directory, keys and Docker access private.
The installer creates directories with mode 770, Compose with 640, and
`.env` with 600; when using sudo, new files belong to the invoking user/group.

### Requiring key exchange v1

`REQUIRE_KX_V1` controls whether HBBS offers key exchange v1 on native TCP
connections and refuses the legacy v0 exchange. Accepted values are `Y` and
`N`, case-insensitive and ignoring surrounding whitespace; unset or empty means
`Y` (the default), and any other value aborts HBBS startup instead of silently
disabling the requirement. HBBS logs the effective value at startup as
`REQUIRE_KX_V1=Y` or `REQUIRE_KX_V1=N`.

Precedence follows the other native options: an explicit CLI/INI value
(`--require-kx-v1 Y|N`) wins over the environment. In the environment, the
hyphenated `REQUIRE-KX-V1` name is checked first and the portable
`REQUIRE_KX_V1` spelling is a supported fallback alias; the hyphenated name
wins when both are set.

The default `Y` enables the requirement: after an upgrade, clients that
perform the rendezvous key exchange without v1 support are refused unless
`REQUIRE_KX_V1=N` is set. With `Y`, HBBS offers v1 and refuses a client that
answers with v0: the connection is closed, and the HBBS log records the peer
address, the advertised and picked key exchange versions when a reply was
involved, and the refusal reason. `Y` requires the ID server's private signing
key (`id_ed25519`): HBBS refuses to start when the key is empty or has no
private signing part.

WebSocket clients that send no key exchange are not affected (the web client
uses TLS and does no rendezvous key exchange), and neither are the NAT-test
port or UDP traffic. With `Y`, a WebSocket client that sends a key exchange is
refused because no v1 offer exists there, while clients that send none are
unaffected.

This is a deployment setting, not an admin-panel setting. For the bundled
Compose deployment, change `.env` and run `docker compose up -d` with the same
Compose files used for deployment; restarting a container does not reload
`.env`. For direct binary deployments, restart HBBS with the new environment
or INI value. To roll back, set `REQUIRE_KX_V1=N` and restart; older clients
can then connect again. Removing the setting restores the default `Y`.

### STUN responder

HBBS can answer STUN Binding requests on its existing UDP port, so clients
can learn their public transport address from the ID server host. The
responder is off by default. Set `STUN=Y` in the deployment environment or
pass `--stun Y` to enable it; `STUN=N`, unset, or empty keeps it off. Values
are case-insensitive and surrounding whitespace is ignored, and any other
value aborts HBBS startup. HBBS logs the effective value at startup as
`STUN=Y` or `STUN=N`; an explicit CLI/INI value wins over the environment.

No new port or firewall entry is needed: the responder reuses the HBBS UDP
listener on port 21116, so point clients or ICE agents at the HBBS host and
that UDP port. It implements RFC 8489 Binding only, with no authentication,
no `SOFTWARE` attribute, and no `FINGERPRINT` or `MESSAGE-INTEGRITY`
validation or echo. IPv4 and IPv6 peers are answered with
`XOR-MAPPED-ADDRESS`, and each valid request produces at most one response,
which bounds amplification. Malformed messages are ignored silently.

This is a deployment setting, not an admin-panel setting. For the bundled
Compose deployment, change `.env` and run `docker compose up -d` with the
same Compose files used for deployment; restarting a container does not
reload `.env`. For direct binary deployments, restart HBBS with the new
environment or INI value.

### Trusted proxy headers

HBBS and HBBR accept `X-Real-IP` (then `X-Forwarded-For`) on WebSocket
connections only when the connecting peer is a configured trusted proxy. Any
client can send those headers, so an unlisted peer keeps its real address
instead of claiming another one. When the peer matches, the header replaces
only the IP; the connection port is retained.

`TRUSTED_PROXIES` is a comma-separated list of proxy IP addresses or CIDR
networks, for example `127.0.0.1` or `10.0.0.0/8`. Items are trimmed and empty
items are ignored; unset or empty (the option's default) trusts no proxy, so the
headers are ignored everywhere. Invalid entries, and networks with prefix
length 0 (`0.0.0.0/0`, `::/0`), abort native startup instead of silently
trusting nothing or everything. IPv4-mapped IPv6 peers and entries match their
IPv4 form. HBBS and HBBR log the effective list at startup.

Header handling is otherwise unchanged: `X-Real-IP` wins over
`X-Forwarded-For`, and the selected value must parse as a single IP address;
otherwise the peer address is kept. Configure only proxies that overwrite
these headers correctly. A proxy that appends a comma-separated
`X-Forwarded-For` chain should set `X-Real-IP` or overwrite the header instead.

Deployments using the bundled same-origin WebSocket gateway reach HBBS/HBBR
from loopback and forward the client address in `X-Real-IP`; the bundled
deployment template therefore sets `TRUSTED_PROXIES=127.0.0.1` to preserve
real client addresses. The Go API resolves that address first, according to
`RUSTDESK_API_GIN_TRUST_PROXY`. Deployments with another proxy in front of the
native WebSocket ports must add its actual IPs/CIDRs. Existing reverse-proxy
deployments that relied on the previously unconditional headers must configure
this list after upgrading.

Precedence follows the other native options: an explicit CLI value
(`--trusted-proxies`) and, for HBBS, an INI value win over the environment. In
the environment, the hyphenated `TRUSTED-PROXIES` name wins over the
`TRUSTED_PROXIES` alias. For the bundled Compose deployment, change `.env` and
run `docker compose up -d`; direct binary deployments restart HBBS/HBBR.

### Unix socket WebSocket endpoint and WS-only mode

`WS_SOCKET` serves the WebSocket endpoint on a unix socket instead of TCP:
HBBS normally listens on the ID port + 2 (21118) and HBBR on the relay port + 2
(21119). This suits a reverse proxy or sandboxed packaging that reaches the
server over a local socket. Empty (the default) keeps the TCP listener; on
non-unix platforms a nonempty path stops startup.

The process creates the socket file with its umask (commonly `0755`) and does
not remove it on exit. At startup a stale socket with no live listener is
replaced, while a live socket or an existing non-socket file stops startup and
is left untouched. The directory must be writable by the server process, and a
reverse proxy running as another user needs matching ownership, mode or group
on the socket file: connecting requires write permission on it.

Connections accepted on a unix socket have no client IP: `TRUSTED_PROXIES`
cannot match them, so `X-Real-IP`/`X-Forwarded-For` are ignored there, and each
connection receives a synthetic address for internal bookkeeping (distinct for
up to 65,535 concurrent unix connections). Because they share the `0.0.0.0`
identity, HBBS's `MAX_REGISTER_BURST_PER_IP` and `MAX_NEW_IDS_PER_IP` apply to
the whole unix-socket deployment as one source; raise them for large
deployments. Admin views show `0.0.0.0` for these peers.

`WS_ONLY=Y` opens no native TCP/UDP ports at all: HBBS keeps only the
WebSocket endpoint (no UDP, ID TCP or NAT-test port), and HBBR keeps only its
WebSocket endpoint (no relay TCP port, so its loopback management console is
unavailable too). Use it only when every client reaches the server over
WebSocket: native clients that need TCP/UDP cannot connect. Server messages
delivered over the UDP socket (for example relay coordination messages to a
WebSocket peer) are not delivered in WS-only mode; WebSocket clients receive
messages only through their registered WebSocket sink. `WS_ONLY` accepts `Y`
or `N` (default `N`), case-insensitive and trimmed; any other value stops
startup. It is independent of `WS_SOCKET`: without a socket path the WS
endpoint is the usual TCP port.

Both options target deployments where clients or a reverse proxy reach
HBBS/HBBR directly; the bundled deployment keeps the TCP WS ports.
`WS_SOCKET` moves the endpoint away from the port + 2 that the same-origin
gateway in the API proxies to (`/ws/id`, `/ws/relay`), so the gateway cannot
reach HBBS/HBBR. `WS_ONLY` also closes the ports the container healthcheck
probes and the dashboard/server commands use (the NAT-test/console port, ID
port - 1, and the relay port), so the bundled container becomes unhealthy and
loses peer counts and server commands.

Precedence follows the other native options: an explicit CLI value
(`--ws-socket`, `--ws-only`) and, for HBBS, an INI value win over the
environment; in the environment the hyphenated `WS-SOCKET`/`WS-ONLY` names win
over the `WS_SOCKET`/`WS_ONLY` aliases. In the bundled single-container
deployment HBBS and HBBR read the same environment, so one `WS_SOCKET` value
cannot serve both: set a distinct path per process where it is launched (or
enable the unix socket for only one of them).

### Per-IP registration limits

HBBS bounds key registrations per source IP. `MAX_REGISTER_BURST_PER_IP`
(default 30) is the number of consecutive registrations allowed without a
60-second pause, and `MAX_NEW_IDS_PER_IP` (default 300) is the number of
distinct IDs allowed per 24-hour window that restarts after the last accepted
registration below the ID limit. A request beyond either limit is answered
`TOO_FREQUENT`; the ID limit refuses only new IDs, so IDs already registered
from that IP keep working. The defaults match the values HBBS previously
hard-coded. The limits are exact: the check counts the first registration and
refuses at the limit, so the configured value is the number admitted, where the
previous check admitted registrations past it. Raise them when many machines
share one public IP, such as an office behind NAT or a test floor that boots
hundreds of machines.

Both settings take positive integers. Unset or empty keeps the default, while
an invalid explicit value aborts HBBS startup instead of silently falling back.
They are read at startup from the environment or an INI file, with the same
precedence as the other native options: the hyphenated `MAX-REGISTER-BURST-PER-IP`
/ `MAX-NEW-IDS-PER-IP` names win over the documented underscore spellings. The
loopback console's `ip-blocker <ip> [-]` command shows or clears one IP's
tracked state. For the bundled Compose deployment, change `.env` and run
`docker compose up -d`; direct binary deployments restart HBBS.

### Logging

The Go API writes standard slog text records with a timestamp including
microseconds and UTC offset, level, message, `component=api`, and structured
attributes. When `report-caller` is enabled, the source is the filename and line
number. Logs go to stdout and, when a log path is configured, also to that file. The
shipped Compose files set `RUSTDESK_API_LOGGER_PATH=/app/data/log/api.log`, so
the file appears on the host as `./data/api/log/api.log` through the
`./data/api:/app/data` volume. With no configured path the API logs to stdout
only.

The startup 2FA policy warning uses separate, single-line WARN records for the
policy status, its impact, and the required action. HBBS/HBBR retain their
native log format; the timestamps include microseconds and UTC offset in both
the API and native logs.

The file writer rotates at 10 MB, keeps at most 10 gzip-compressed backups, and
does not delete backups by age. Docker additionally caps the container's stdout
with the `json-file` driver (`max-size: 10m`, `max-file: 5`) in the shipped
Compose files. That cap covers the combined stdout of hbbs, hbbr and the API in
the one container, and pins the driver so it does not inherit another Docker
default; raise the values in Compose for longer stdout retention. The API's own
file log under `data/api/log/` is bounded separately by the rotation settings.

Local maintenance subcommands (`reset-admin-pwd`, `reset-pwd`, `reset-2fa`,
`unlock-2fa`) log to stdout only and never open the server's log file: they run
as a separate process, and sharing the rotating file with a running server could
lose lines on concurrent rotation.

The level is set by `RUSTDESK_API_LOGGER_LEVEL` (the `logger.level` setting,
default `info` in `api/conf/config.yaml`). Accepted names, case-insensitively,
are `trace` (below `debug`), `debug`, `info`, `warn`/`warning`, and `error`
(`fatal` and `panic` also map to `error`). An unknown level falls back to
`debug` and logs a warning naming the value, so fix the typo and recreate the
container to restore the intended level.

## Standalone HTTPS

For a fresh installation, use the [installer with `--domain`](../README.md#quick-start).
Use a bare public DNS hostname pointing to the server; TCP 80/443 must be free
and reachable, along with the native client ports. If only the standalone Compose
file was downloaded, retry the same command. Update existing deployments without
`--domain`; the installer does not switch modes.

For manual setup or a switch from standard HTTP, keep the existing `.env`,
data and Compose project name (or [prepare a new .env](#manual-setup)).
Download [`compose.standalone.yaml`](../compose.standalone.yaml), set
`DESKFORGE_DOMAIN=desk.example.org`, stop the old deployment if present, then run:

```bash
docker compose -f compose.standalone.yaml up -d
```

Open `https://desk.example.org/admin/`. The first TLS connection obtains the
Let's Encrypt certificate; renewal is automatic and certificates persist in
`data/api/acme/`. Port 80 handles challenges and redirects; port 21114 is not served.
Standalone Compose advertises domain-based ID, relay and API endpoints.
HTTPS mode and domain are deployment settings, not GUI-editable.
Use the same Compose project and file for subsequent operations. To return to
standard HTTP, stop standalone, unset `DESKFORGE_DOMAIN`, restore the standard
Compose file and client-reachable endpoints, then start with the same project.
Previously saved connection overrides can take precedence again; verify effective
endpoints after switching.

## Connect clients

Configure native clients with the ID and relay endpoints, the public API URL and
the public key in `data/server/id_ed25519.pub`.

When switching an existing deployment, stop it first and use the same Compose
project name. Use `docker compose -f compose.standalone.yaml` for subsequent logs,
updates and restarts. Leave `DESKFORGE_DOMAIN` unset for external TLS termination;
configure public API addresses and trusted proxy settings for your reverse proxy.
For a single-node deployment behind Traefik or another TLS reverse proxy, set
`DESKFORGE_WS_PROXY=1` in `.env`, recreate the container, and forward the entire
host (including `/ws/id` and `/ws/relay` with WebSocket upgrades) to HTTP 21114.
Set `RUSTDESK_API_GIN_TRUST_PROXY` to the actual trusted proxy IP/CIDR so client IPs
are preserved. When it is unset, no proxy is trusted (Gin's trust-all default is
disabled) and every client appears to come from the proxy address; see
[API request protection](#api-request-protection). Restrict direct access to
backend HTTP/WS ports; do not apply
interactive web-login middleware to protocol WebSocket routes.
Existing installations may still contain the obsolete `rustdesk.personal` YAML option or `RUSTDESK_API_RUSTDESK_PERSONAL` environment variable. They are ignored and may be removed; the modern personal/shared address-book API is always enabled. Existing books, entries and tags are retained; credential storage is migrated as described below. See [native address books](../api/README.md#native-address-books) for the client compatibility boundary.

## Web client

Open `/webclient/` on the public API origin. The web client is enabled by default.
Enable or disable it in Server settings → General; save and apply pending
changes. The deployment fallback is `RUSTDESK_API_APP_WEB_CLIENT` (1 or 0).
Disabling it removes browser sessions and gateway routes; native clients remain available.

## Interactive API documentation

Swagger is enabled by default. Administrators can enable or disable it in
Server settings → General → API docs. Save the setting and apply pending
changes; the bundled supervisor restarts only the API. The header menu follows
the active setting after the restart. For externally supervised APIs, restart
the API through the deployment manager.

The deployment fallback is `RUSTDESK_API_APP_SHOW_SWAGGER` (1 or 0) in `.env`.
An explicitly saved product override takes precedence over the environment;
Reset restores the current environment or YAML fallback after applying it.
Apply environment changes using the existing Compose configuration, as described
under [Configuration and network](#configuration-and-network). Existing explicit
disabled values are preserved. Deployments without an explicit value now
inherit the enabled default.

On the public API origin:

- `/swagger/index.html` — native-client API.
- `/admin/swagger/index.html` — administration API.

Administrators can open both pages from the API documentation menu in the
admin header. The menu is not an access-control boundary: documentation and
JSON schemas are accessible without login when enabled. For public deployments
that should not expose API schemas, disable the feature or restrict both URL
prefixes at the reverse proxy. API requests retain their normal access
controls; the admin session token is not forwarded to Swagger.

When disabled, documentation routes return 404 and the menu disappears.
Normal admin and client API routes remain available. No extra listener or
published port is required.

For local builds and the API contract, see [API README](../api/README.md#interactive-api-documentation).

## WebSocket gateway

Fresh installs enable the same-origin gateway to local HBBS/HBBR (`/ws/id`,
`/ws/relay`); HTTP uses WS, HTTPS uses WSS. Native client ports are unchanged.
In standard mode, use Server settings → Connection to select the WebSocket mode,
direct endpoint or trusted proxies; save and apply pending changes (API-only
restart in the bundled deployment). Reset restores the deployment fallback.
Saved settings override the environment. Standalone HTTPS forces the gateway
and locks these settings. Server settings also shows the HTTPS mode and offers
local TLS/DNS and gateway checks where applicable; verify public reachability
separately. See [API contract](../api/README.md#product-configuration-storage).

### External reverse proxy

Leave `DESKFORGE_DOMAIN` unset. Terminate TLS at the proxy and forward the entire
host to HTTP 21114, preserving Host and WebSocket upgrades. Configure only
the actual trusted proxy IPs/CIDRs (fallback `RUSTDESK_API_GIN_TRUST_PROXY`);
without trust, clients behind the proxy share its IP for security limits.
Configure trust before upgrading older deployments that relied on implicit trust.
Restrict backend access and keep interactive web-login middleware off protocol
WebSocket routes.

### Direct WebSocket endpoints

For distributed HBBS/HBBR or dedicated endpoints, select Direct in the GUI
(fallback `DESKFORGE_WS_PROXY=0` or unset). Publish TCP 21118/21119 if clients
connect directly to local listeners. HTTPS requires TLS on both WS endpoints;
configure a client-reachable direct WebSocket endpoint (fallback
`RUSTDESK_API_RUSTDESK_WS_HOST`) before switching.

### Existing deployments

To migrate to the gateway, configure the proxy first, select Gateway in the
GUI (or set `DESKFORGE_WS_PROXY=1` before upgrading a legacy deployment without
saved overrides), and verify browser connectivity before removing WS port
mappings. Keep required mappings when updating direct-mode deployments.

## Relay admission limits

HBBR bounds its relay state so a burst or a hostile peer cannot grow sockets,
tasks or half-open pairings without limit. The limits apply to raw TCP and
WebSocket relay traffic and are independent of any commercial license:

| Variable | Default | Meaning |
| --- | --- | --- |
| `RELAY_MAX_CONNECTIONS` | 4096 | Concurrent accepted relay connections (TCP and WebSocket) |
| `RELAY_MAX_PENDING_PAIRS` | 512 | Half-open pairings waiting for their peer |
| `RELAY_MAX_ACTIVE_PAIRS` | 1024 | Concurrently relaying pairs |
| `RELAY_MAX_CONNECTIONS_PER_IP` | 128 | Concurrent relay connections per source IP |
| `TRUSTED_PROXIES` | none (empty) | Comma-separated IPs or CIDRs whose forwarded client-IP headers are trusted; shared with HBBS, see [Trusted proxy headers](#trusted-proxy-headers) |
| `RELAY_ANON_FREE_CHANNELS` | 8 | Shared channel cap of anonymous Free relay pairs when commercial mode is on; `0`/invalid keeps the protective default (never "no cap") |
| `RELAY_PRO_RESERVED_SHARE` | 0.5 | Largest share of the total relay bandwidth reserved for Pro pairs (0..0.99) |

Positive integers only; a zero or invalid value for a numeric limit logs a
warning and falls back to its default (for `RELAY_PRO_RESERVED_SHARE`: a
number outside 0..0.99 or a non-number). `RELAY_ANON_FREE_CHANNELS` follows the
same fallback deliberately: unlike the identified per-user caps, `0` is not
"no cap" for the anonymous pool (it would let unauthenticated clients consume
the relay) and not "zero channels" (it would deny every anonymous relay), so it
keeps the protective default. The relay connection budget is the
exception: `RELAY_MAX_CONNECTIONS` and `MAX_RELAY_CONNECTIONS` must be an
integer within the supported range (at least 2), and an invalid value aborts
HBBR startup with a diagnostic instead of falling back. The shared
`TRUSTED_PROXIES` setting is separate from these numeric limits: unset or empty
trusts no proxy, and invalid entries (including a zero-length prefix such as
`0.0.0.0/0`, which would trust every peer) abort startup with a diagnostic.
Excess connections are closed immediately and the relay log names the
rejected limit (for example
`admission rejected: pending cap`); rejection logging is rate-limited (the
first and every 1000th) so a connection flood cannot flood the log.
Per-IP identity is the real TCP peer; `X-Real-IP`/`X-Forwarded-For` are honored
only when the peer matches `TRUSTED_PROXIES`. A trusted proxy must
overwrite `X-Real-IP` with the address it observed (and append to
`X-Forwarded-For`): a client-supplied header is otherwise trusted as if the
proxy had sent it. The WebSocket upgrade itself
is admitted against the socket source address, and the reservation is
transferred to the proxy-resolved client IP afterwards, releasing the socket
reservation first so the connection is never counted twice. The loopback admin
CLI on the relay port reports current counters and caps with `limits`.

A relay connection's first message (a small `RequestRelay`) is bounded to
128 KiB on framed TCP. WebSocket connections keep the WebSocket transport
bounds instead (64 MiB per message, 16 MiB per frame). Once paired, framed TCP
relay data is bounded at 64 MiB per message; raw-mode relays keep their raw
framing.

These defaults are protective starting values, not final commercial quotas;
tune them to the expected relay load.

### Relay bandwidth fair share

Relay bandwidth is limited by three layers that are applied in order:

1. **Per pair** (always): `min(SINGLE_BANDWIDTH, the grant's bandwidth cap)`.
   A commercial cap only lowers the protective single cap, never raises it.
2. **Free pool** (Free-class pairs only): one aggregate limiter shared by all
   Free pairs (authenticated and anonymous). Pro pairs skip it.
3. **Total** (always): `TOTAL_BANDWIDTH` is the hard aggregate ceiling. It is
   never raised by a commercial class.

The Free pool's cap is `total - reserved` (at least one bit), where

```text
reserved = min(total * RELAY_PRO_RESERVED_SHARE, pro_pairs * SINGLE_BANDWIDTH)
           when at least one Pro pair is connected, else 0
```

So a connected Pro pair reserves a bounded part of the total, Free can never
consume it, and with no connected Pro pairs Free may use everything. The
reservation follows connected pairs, not measured traffic: an idle but
connected Pro pair reserves exactly like a busy one. That over-reserves for
idle Pro sessions but never under-reserves for a burst, and it needs no traffic
estimator; the tradeoff is deliberate. The reservation is recomputed on
class-count changes at most once a second, with hysteresis (a change is applied
only when it exceeds the smaller of 1% of the total and a quarter of one Pro
pair cap), and a deferred change is applied by the next relay tick. A held
value is still re-clamped to the current share bound, and hysteresis never
holds a reservation after the last Pro pair disconnects: it drops to zero at
once. The last pair always applies its release immediately. There is no
absolute priority and no session is ever terminated: the pools only schedule
bandwidth.

`RELAY_PRO_RESERVED_SHARE` (0..0.99, default 0.5) is the protective starting
value for the largest reserved share; it is meant to be tuned after measuring
a deployment, and it is not a tariff. `free_pool_bandwidth_limit`,
`pro_reserved_bandwidth`, `fair_share_pairs_free` and `fair_share_pairs_pro`
in `metrics` show the applied values, and `limits` shows the reserved share and
the Free-pool split. The measurement scenario in the load harness (see
[Load and capacity harness](#load-and-capacity-harness)) reports aggregate
Free throughput and Pro throughput for a mixed Free/Pro load.

## HBBS admission and message limits

HBBS bounds its own state so a burst or a hostile peer cannot grow sockets,
tasks or the internal control queue without limit. These are protective
infrastructure bounds, independent of any commercial license:

| Variable | Default | Meaning |
| --- | --- | --- |
| `HBBS_MAX_CONNECTIONS` | 2048 | Concurrent accepted TCP, WebSocket and NAT connections |
| `HBBS_MAX_CONNECTIONS_PER_IP` | 512 | Concurrent connections per source IP |
| `MAX_MESSAGE_KB` | 64 | Largest accepted control message, in KiB (1..65536), on raw TCP and WebSocket connections |
| `HBBS_MAX_PEERS_IN_MEMORY` | 100000 | Entries kept in the in-memory peer cache |
| `HBBS_MAX_REGISTERED_PEERS` | 0 (unlimited) | Optional cap on persisted registrations; 0 disables it, an invalid value aborts startup |
| `HBBS_MAX_TRACKED_IPS` | 100000 | Entries kept in each per-IP rate-limit map |
| `TRUSTED_PROXIES` | none (empty) | Comma-separated IPs or CIDRs whose forwarded client-IP headers are trusted; shared with HBBR, see [Trusted proxy headers](#trusted-proxy-headers) |

Positive integers only (`HBBS_MAX_REGISTERED_PEERS` is the exception: 0 means
unlimited, and an explicitly invalid value aborts startup instead of becoming
unlimited); a zero or invalid value for a numeric limit logs a warning and
falls back to its default. `TRUSTED_PROXIES` is shared with HBBR and is not a
numeric limit: unset or empty trusts no proxy, and invalid entries (including
a zero-length prefix such as `0.0.0.0/0` or `::/0`, which would trust every
peer) abort startup with a diagnostic. Excess connections are closed
immediately and the hbbs log names the rejected limit
(for example `admission rejected: per-ip connection cap`); rejection logging
is rate-limited (the first and every 1000th) so a connection flood cannot
flood the log. Existing
connections are never evicted. The loopback admin CLI on the NAT port
(`HBBS_PORT - 1`) is exempt from admission.

The per-IP default is deliberately generous: hbbs connections are long-lived
per device, and all devices of a NAT organization share one source address.
`X-Real-IP` wins over `X-Forwarded-For`, and headers are honored only when the
TCP peer matches an entry in `TRUSTED_PROXIES`; the selected value must parse
as a single IP address, otherwise the peer address is kept. A trusted proxy
must overwrite `X-Real-IP` with the address it observed (and append to
`X-Forwarded-For`): a client-supplied header is otherwise trusted as if the
proxy had sent it. IPv4-mapped IPv6 addresses (for example
`::ffff:10.1.2.3` from a dual-stack proxy) are normalized to IPv4 before
matching and are returned as IPv4. On WebSocket
upgrades the per-IP reservation moves from the socket address to the resolved
client address, releasing the socket reservation first.

Two internal bounds are fixed rather than configurable: the control queue
holds at most 1024 pending messages, and at most 256
concurrent database-backed punch-hole lookups run (further requests are
dropped and counted). Connection tasks apply backpressure by awaiting a free
queue slot; only the consumer loop, which would deadlock awaiting its own
queue, drops messages when it is full (the drop count is logged). Outbound
writes to a peer time out after 30 seconds.

`MAX_MESSAGE_KB` bounds both raw TCP framing and WebSocket traffic: on the
WebSocket upgrade it sets the message and frame limit, and on raw TCP it
bounds the codec that would otherwise accept a frame header of up to 1 GiB.
Bulk session data never passes through hbbs, so 64 KiB is far above any
legitimate rendezvous control message; raise it for unusually large
online-status queries.

### HBBS in-memory peer cache

`HBBS_MAX_PEERS_IN_MEMORY` bounds the peer cache that hbbs keeps in memory.
The cache holds peers that are online and peers seen recently; the database is
the durable source of truth, so an evicted peer is simply re-read from it when
it is needed again. When an insert would exceed the cap, hbbs sweeps entries
that are provably safe to drop: placeholders that never registered and cached
database peers whose last registration is older than the 30 s registration
timeout. A peer with a live online registration, or one whose registration is
in flight, is never evicted. If the cap is reached and nothing is evictable, a
new id with no registration yet is rejected with an explicit `TOO_FREQUENT`
response (logged, rate-limited) instead of being accepted and later appearing
unreachable; existing peers keep working. An id that already has a database
registration is never shadowed by a placeholder or rejected for lack of a
slot: it is cached when a slot becomes free during the attempt and otherwise
served uncached from the database, so its registration updates in place. The
sweep re-checks an entry under its write lock before removing it, so a
registration that refreshed the entry concurrently is kept. The sweep runs at
most once per second, so a registration flood at the cap cannot turn every
attempt into a full scan. 100000 entries leave an order of magnitude of
headroom over the thousands of devices a self-hosted deployment serves.

Registration inputs are also bounded before anything is stored: the peer id
must be 6-255 bytes of printable ASCII without whitespace (auto ids are at
most 10 digits, but hbb_common can use the hostname as the id and an OS
hostname reaches 255 bytes on macOS and Windows; the peer table's declared
`id varchar(100)` is not enforced by SQLite), the machine UID 1-128 bytes, the
public key 1-64 bytes (a curve25519 key is 32), and the server-written peer
info at most 256 bytes. Out-of-shape registrations get
`INVALID_ID_FORMAT`, are logged rate-limited and are never written to the
database.

`HBBS_MAX_REGISTERED_PEERS` optionally caps the number of persisted
registrations. `0` (the default) means unlimited. An explicitly invalid value
(for example `-1` or `abc`) aborts HBBS startup with a diagnostic instead of
silently becoming unlimited. When the cap is set and the
peer table already holds that many rows, registrations of new ids are rejected
with `TOO_FREQUENT` and a rate-limited log; an existing registration is still
updated in place and registrations are never deleted to stay under the cap.
This is an operator policy for a self-hosted server, not a commercial quota.

`HBBS_MAX_TRACKED_IPS` bounds the two per-source-IP tracking maps used by the
existing registration rate limits. Entries are pruned with their existing
windows: an IP entry goes once both the 60 s attempt window and the 24 h
id-set window are over, and an IP-change entry once its last change is older
than two change windows (6 min). A background sweep every 60 s reclaims idle
state, and an insert at the cap evicts the least recently active entry first.
The loopback admin CLI commands `ib`/`ic` keep working and show the same
entries.

These defaults are protective starting values, not final commercial quotas;
tune them to the expected number of devices.

### HBBS database

HBBS keeps its peer registry in a file-backed SQLite database (`DB_URL`,
default `db_v2.sqlite3`). It runs in WAL journal mode: while the server is
running, `db_v2.sqlite3-wal` and `db_v2.sqlite3-shm` sit next to the main file
and hold the newest committed registrations. A backup that copies only the
main file can therefore miss recent writes. Stop the server and copy all
three files together, or take a consistent copy of a live database with
SQLite's backup API or `VACUUM INTO`. Checkpointing on close is best effort:
another connection or reader can keep `-wal`/`-shm` present after shutdown,
even when the main file was checkpointed. Durability is SQLite's
`synchronous=FULL`; WAL is not an operator trade-off.

`MAX_DATABASE_CONNECTIONS` (default 1) bounds the sqlx connection pool. WAL
lets readers proceed while one writer commits, so a small value above 1 helps
when many punch-hole lookups and registrations overlap; every connection keeps
its own page cache, so keep it small.

### Peer projection sync

The API mirrors the HBBS registration table into its own peer rows every 10
seconds. Only one tick runs at a time: a tick that is still running when the
next one is due is skipped, never queued. A tick reads the whole HBBS
registration list in pages of 100 over the loopback command port with
`peer-list-lean`, then reads the API peer table once, in pages of 500, and
resolves every row against that one in-memory snapshot. On a 10k-device
install that is about 100 loopback `peer-list-lean` commands and 21 peer-table
reads per tick, instead of one query per registration.

`peer-list-lean <offset> <limit>` is the projection sync's page, not a
replacement for the administrative `peer-list`: it keeps the same GUID order
and offset window, but its answer carries no registration total and no
page-wide online count, and HBBS resolves `online`/`last_seen` only for the
records it returns. One page therefore costs one bounded registration read and
at most one presence lock per returned item, instead of a `COUNT(*)`, a scan of
the whole in-memory peer map (one presence lock per cached peer) and the page's
own presence locks. At 10k devices one tick drops from roughly 1.01M peer
presence locks to 10k (100 pages x 100 items), and the 100 per-page counts
disappear. The sync stops on a short page, so no total is needed.

Steady-state writes are bounded. Identity, quarantine and HBBS status columns
are written only for rows that change. `hbbs_online` and `last_hbbs_seen`
follow HBBS, which advances `last_seen` for online devices at most every 30 s,
and are flushed once per page of 500 rows as one batched statement per page
that has any changed row: at 10k online devices about 3.3k rows change per
tick, spread over 20 pages, so expect about 20 statements per tick. The
`presence_snapshots` singleton is updated once per complete tick. A tick that
finds nothing to change writes only that singleton.

The sync fails closed. An unreachable or malformed HBBS answer aborts the tick
without marking any row gone, and the previous snapshot stays in place, so
presence ages to `unknown`, never `offline`. A failed tick is logged and
retried at the next interval; it never stops the API.

## Server metrics (admin CLI)

Both servers expose aggregate runtime metrics as one line of JSON on their
existing loopback admin CLI: `metrics`. On hbbs the CLI listens on the NAT port
(`HBBS_PORT - 1`, for example 21115); on hbbr it is the relay port. The output is
a flat object of snake_case keys whose values are strings, numbers or booleans:
no peer id, IP address, UUID, session id or payload is ever included, so
cardinality stays bounded no matter how many clients connect. Counters are
process-lifetime aggregates since the last restart (64-bit, so they only wrap
after extreme volumes); every field is read with a brief lock or a relaxed
atomic load, so the document is a point-in-time report rather than a
transactionally atomic snapshot across subsystems.

The API collects both documents, together with its own protection counters, at
`GET /api/admin/metrics` (see
[Metrics endpoint](#metrics-endpoint)).

These fields are the aggregate usage signals for the licensing and
resource-governance work: they report current limits, consumption and
refusals so later quota decisions can be based on them. They do not enforce
anything themselves.

### Common fields

| Field | Unit | Meaning |
| --- | --- | --- |
| `version` | string | Server version. |
| `uptime_secs` | seconds | Time since process start. Omitted when the start time was never recorded. |

### hbbs fields

| Field | Unit | Meaning |
| --- | --- | --- |
| `connections` | connections | Currently admitted TCP, WebSocket and NAT connections. |
| `connections_limit` | connections | Configured cap (`HBBS_MAX_CONNECTIONS`). |
| `per_ip_entries` | IPs | Distinct source IPs that currently hold a connection. |
| `per_ip_limit` | connections | Configured per-IP cap (`HBBS_MAX_CONNECTIONS_PER_IP`). |
| `peers_in_memory` | entries | Entries in the in-memory peer cache. |
| `peers_in_memory_limit` | entries | Configured cache cap (`HBBS_MAX_PEERS_IN_MEMORY`). |
| `registered_peers` | peers | Rows in the persisted peer table. Omitted when the database cannot be read, instead of reported as zero. |
| `online_peers` | peers | Cached peers whose registration is younger than 30 s. |
| `ip_blocker_entries` | entries | Source IPs tracked by the registration rate limiter. |
| `ip_changes_entries` | peer ids | Peer ids tracked by the IP-change tracker. |
| `ip_tracked_limit` | entries | Configured cap for each tracking map (`HBBS_MAX_TRACKED_IPS`). |
| `data_queue_capacity` | messages | Bound of the internal control-message queue. |
| `data_queue_drops` | messages | Control messages dropped because that queue was full. |
| `punch_tasks_limit` | tasks | Maximum concurrent punch-hole lookup tasks. |
| `punch_tasks_available` | tasks | Punch-hole lookup permits currently free. |
| `punch_drops` | requests | Punch-hole requests dropped at the task cap. |
| `admission_rejections` | connections | Connections refused by admission. |
| `peer_map_rejections` | registrations | Registrations refused because the peer cache was at its cap with nothing evictable. |
| `registered_peer_rejections` | registrations | Registrations refused by `HBBS_MAX_REGISTERED_PEERS`. |
| `must_login` | boolean | Whether clients must present a login token. |
| `always_use_relay` | boolean | Whether relay use is forced. |

### hbbr fields

| Field | Unit | Meaning |
| --- | --- | --- |
| `connections` | connections | Accepted relay connections currently admitted (TCP and WebSocket). |
| `connections_limit` | connections | Configured cap (`RELAY_MAX_CONNECTIONS`). |
| `pending` | pairs | Half-open pairings waiting for their peer. |
| `pending_limit` | pairs | Configured cap (`RELAY_MAX_PENDING_PAIRS`). |
| `active` | pairs | Concurrently relaying pairs. |
| `active_limit` | pairs | Configured cap (`RELAY_MAX_ACTIVE_PAIRS`). |
| `per_ip_entries` | IPs | Distinct source IPs that currently hold a relay connection. |
| `per_ip_limit` | connections | Configured per-IP cap (`RELAY_MAX_CONNECTIONS_PER_IP`). |
| `usage_entries` | pairs | Relaying pairs with per-pair usage tracking. |
| `relay_sessions_total` | sessions | Pairs relayed since start. |
| `relay_bytes_total` | bytes | Payload bytes relayed in both directions since start. |
| `downgraded_sessions_total` | sessions | Sessions throttled to the downgrade cap since start. |
| `admission_rejections` | connections | Connections and pairings refused by admission (connection, per-IP, pending, active, relay channel or scope caps). |
| `relay_pairs_free` | pairs | Active Free relay pairs with an authenticated scope. |
| `relay_pairs_pro` | pairs | Active Pro relay pairs. |
| `relay_pairs_anonymous` | pairs | Active anonymous Free relay pairs (one shared pool). |
| `relay_scope_entries` | scopes | Distinct commercial scopes with an active pair. |
| `relay_quota_rejections` | pairs | Relay pairings refused by a commercial channel cap or the scope-entry bound. |
| `anonymous_channels_limit` | pairs | Configured shared anonymous pool cap (`RELAY_ANON_FREE_CHANNELS`). |
| `free_pool_bandwidth_limit` | bit/s | Applied aggregate cap of the Free pool (`total - pro_reserved_bandwidth`, at least 1 bit/s). |
| `pro_reserved_bandwidth` | bit/s | Part of the total reserved for Pro pairs by the fair share. |
| `fair_share_pairs_free` | pairs | Active relay pairs consuming the Free pool (any Free-class pair, scoped or anonymous). |
| `fair_share_pairs_pro` | pairs | Active Pro relay pairs; this count sets the reservation, independent of their traffic. |
| `blacklist_entries` | IPs | Addresses on the blacklist (speed-limited). |
| `blocklist_entries` | IPs | Addresses on the blocklist (refused). |
| `total_bandwidth_limit` | bit/s | Aggregate relay bandwidth cap. |
| `single_bandwidth_limit` | bit/s | Per-session bandwidth cap. |
| `limit_speed` | bit/s | Cap applied to blacklisted or downgraded sessions. |
| `downgrade_threshold` | ratio | Fraction of the single-session cap that triggers a downgrade (0.66 = 66%). |
| `downgrade_start_check_secs` | seconds | Minimum session age before a downgrade can start. |

The bandwidth settings are entered in Mb/s (`LIMIT_SPEED`,
`TOTAL_BANDWIDTH`, `SINGLE_BANDWIDTH`) and reported here in bit/s, the unit
the relay uses internally.

## Load and capacity harness

[`server/tests/load_limits.rs`](../server/tests/load_limits.rs) measures the
actual CPU, memory, file-descriptor, database and traffic cost of the
admission limits above. It drives the real `hbbs` and `hbbr` binaries over real
sockets (no mocks), samples `/proc/<pid>/status` (VmRSS and the VmHWM
high-water mark), `/proc/<pid>/fd`, `/proc/<pid>/stat` and the SQLite file, and
reads the admin `limits`/`metrics` documents. Child environments are cleared
and rebuilt, so a caller's `DB_URL`, bandwidth or limit variables cannot skew a
run. It is opt-in and Linux only: it is `#[ignore]`d and additionally requires
`DESKFORGE_LOAD_TEST=1`, so an ordinary `cargo test` never starts servers; the
whole test crate is `cfg(target_os = "linux")`.

```bash
cd server
DESKFORGE_LOAD_TEST=1 cargo test --test load_limits -- --ignored --nocapture
```

With the default (small) caps the run takes about two minutes, because each
pending-cap cycle and the multi-node over-share leg wait for the product's 30 s
pending hold.

Both servers run with an empty key (`-k ""`): no key exchange and no relay
licence-key check, so the figures exclude cryptographic cost. The figures also
come from an unoptimized debug build (whatever `cargo test` produced): CPU time
and p95 latency are pessimistic compared with a release deployment, while the
memory and descriptor figures are far less build-sensitive. A release-build
run is a follow-up.

| Variable | Default | Meaning |
| --- | --- | --- |
| `DESKFORGE_LOAD_PENDING_CAP` | 8 | hbbr pending-pair cap driven by scenario 1 |
| `DESKFORGE_LOAD_ACTIVE_CAP` | 8 | hbbr active-pair cap driven by scenarios 2 and 5 |
| `DESKFORGE_LOAD_HBBS_CONN_CAP` | 16 | hbbs connection cap driven by scenarios 3 and 5 |
| `DESKFORGE_LOAD_REG_IPS` | 8 | source addresses (`127.0.0.2`...) used by the registration flood |
| `DESKFORGE_LOAD_REG_ATTEMPTS_PER_IP` | 40 | `RegisterPk` attempts per source address |
| `DESKFORGE_LOAD_LATENCY_SAMPLES` | 100 | clean round trips measured under load |
| `DESKFORGE_LOAD_CYCLES` | 3 | fill/close cycles for the leak checks |
| `DESKFORGE_LOAD_KEEP` | unset | `1` keeps the temporary workspace and server logs |

Scenarios:

1. **hbbr pending cap**: cap+4 half-pairs with distinct UUIDs; pending must
   settle at the cap (the admitted-connection count settles at the cap too,
   after any excess half releases its reservation), exactly the excess must be
   closed - counted across all halves, because which half loses the pending
   race is not ordered - and FDs and RSS stay bounded; after closing, the
   counters return to zero and FDs/RSS to baseline; repeated
   `DESKFORGE_LOAD_CYCLES` times.
2. **hbbr active pairs**: the active cap is held, payloads are relayed both
   ways, `relay_sessions_total`/`relay_bytes_total` must match, then everything
   returns to zero.
3. **hbbs connection cap**: cap idle TCP connections plus an excess; the
   excess is closed, FDs/RSS bounded, then back to baseline.
4. **hbbs registration flood**: `RegisterPk` for many ids from several
   loopback source addresses; the per-source limiter must refuse attempts past
   its window, the peer table must grow by exactly the accepted registrations
   (and the database file with it), and a second flood in the same window must
   write nothing - no new table rows and at most one SQLite page of file growth.
5. **clean-client latency under load**: while hbbs holds the connection cap
   minus one and hbbr holds the active cap (continuous two-way traffic on up
   to 16 of the pairs), a clean client performs connect + `RegisterPeer` round
   trips; p50/p95 are printed, and the held connection and active-pair counts
   are re-read afterwards so a load that decayed during sampling fails the
   run. The active-cap wait also requires the pending counter to drain, so a
   pairing that is one scheduling step behind the active count is not reported
   as a pending-pair failure.
6. **hbbr fair share**: four Free relay pairs and one Pro pair saturate a small
   total cap with a per-pair cap far above it. The applied
   `free_pool_bandwidth_limit`, `pro_reserved_bandwidth` and the connected pair
   counts are asserted exactly; Free throughput is aggregated over the longest
   Free pair window and checked only against loose machine-specific bounds
   (every Free pair and the Pro pair deliver all payload, Free gets at least a
   quarter of the pool, Free stays within its pool plus a 25% tolerance instead
   of taking the total as plain equal sharing would, and Pro receives at least
   half of its reservation). It is a measurement aid, not a hardware promise:
   rates vary with the machine and the debug build.
7. **hbbr multi-node share**: two HBBR processes on one host get the two shares
   of one scope's channel cap (5 = 3 + 2). Each node relays exactly its share,
   one more pair is refused and counted per node, and the aggregate accepted
   pairs never exceed the quota. Both nodes must return to idle afterwards;
   the parked over-share leg is reclaimed when its grant expires, so this
   scenario waits for that bounded hold like scenario 1.
8. **hbbs multi-node share**: one HBBS has two HBBR command ports configured
   (recorders; HBBR's own enforcement is scenario 7) and a local admission
   double answers a Pro context with five channels. Two relay requests rotate
   over both entries; each pushed grant must carry the share of the entry it
   lands on (3 + 2), the two grants must be distinct, and each entry must
   receive exactly one.

The criteria are constants at the top of the harness, pinned before any
measurement and printed with their justification at the start of every run:
FDs must return to baseline + 8; peak RSS is bounded at baseline + 64 MiB +
64 KiB per held connection and post-load RSS at baseline + 16 MiB + 32 KiB per
closed connection (allocator retention), which may not grow 8 MiB + 16 KiB
per connection between identical cycles after the first (also retention-aware:
arenas keep freed per-connection buffers, so this bound is not proof of
leak-freedom); server CPU must stay under 10 s for the
admission-bound scenarios and the hbbs probe path; and p95 of the clean round
trip under load must stay under 500 ms. Relay-traffic CPU is printed but not
asserted: it is proportional to the payload the harness asks the relay to
carry. These are generous safety bounds for detecting leaks and gross
regressions, not hardware promises: **the numbers are machine-specific**. The
scenario 5 row reports the larger hbbs/hbbr sample for RSS and FDs, and the
sum of both processes' CPU.

For a run at the shipped default caps:

```bash
DESKFORGE_LOAD_TEST=1 \
DESKFORGE_LOAD_PENDING_CAP=512 DESKFORGE_LOAD_ACTIVE_CAP=1024 \
DESKFORGE_LOAD_HBBS_CONN_CAP=2048 DESKFORGE_LOAD_CYCLES=2 \
cargo test --test load_limits -- --ignored --nocapture
```

Keep at least two cycles: the first cycle is allocator warm-up and is exempt
from the between-cycle growth check, so a one-cycle run only gets the
return-to-baseline bound. That run needs a raised `nofile` (see [Sizing nofile
for the admission caps](#sizing-nofile-for-the-admission-caps)): the harness
sizes hbbr's connection cap at several times the active-pair cap, so allow at
least `max(4 x DESKFORGE_LOAD_ACTIVE_CAP, DESKFORGE_LOAD_HBBS_CONN_CAP)` plus
overhead per process. It takes about 100 seconds on the reference machine with
two cycles and is meant for the machine class you deploy on. The harness is not
wired into CI: it is a capacity tool, not a pass/fail unit test; CI integration
is a follow-up.

## Container resource limits

The Compose files set no container limits: memory, CPU, pids and open files are
bounded only by the host. Limits are optional and operator-sized through the
[`compose.limits.yaml`](../compose.limits.yaml) override, which reads them from
`.env`:

```bash
# plain deployment
docker compose -f compose.yaml -f compose.limits.yaml up -d
# standalone HTTPS
docker compose -f compose.standalone.yaml -f compose.limits.yaml up -d
```

Nothing is applied unless that override is passed, so `docker compose up -d`
alone is unchanged. The override ships no defaults: every limit is sized by the
operator for this server's hardware and expected load. For an installed
deployment, download [`compose.limits.yaml`](../compose.limits.yaml) beside the
Compose file first, as with `compose.standalone.yaml`. Template entries are in
[`.env.example`](../.env.example):

| Variable | Meaning |
| --- | --- |
| `DESKFORGE_MEM_LIMIT` | Container memory limit in Docker size syntax (`4g`); unset or `0` = no limit |
| `DESKFORGE_CPUS` | CPU limit in CPUs, fractional allowed (`1.5`); unset or `0` = no limit |
| `DESKFORGE_PIDS_LIMIT` | Cap on processes and threads in the container; unset or `0` = no limit |
| `DESKFORGE_NOFILE_SOFT` | Open-file limit applied to processes (required by the override) |
| `DESKFORGE_NOFILE_HARD` | Hard ceiling, at least the soft value (required by the override) |

Size memory for the API, the hbbs peer cache up to `HBBS_MAX_PEERS_IN_MEMORY`
and client-builder downloads; CPU for peak relay throughput and API work; pids
for every thread of hbbs, hbbr, the API and s6. When `mem_limit` is set without
a swap limit, Docker also allows the same amount again as swap; add
`memswap_limit` in your own override to cap memory+swap.

### Sizing nofile for the admission caps

Each accepted relay connection holds one socket file descriptor in hbbr, and
each accepted TCP, WebSocket or NAT connection holds one in hbbs. The open-file
limit must stay **above** `RELAY_MAX_CONNECTIONS` and `HBBS_MAX_CONNECTIONS`:
otherwise the OS rejects connections with `EMFILE` (`too many open files`)
before admission does, and even logging or closing them can fail for lack of
descriptors.

`RLIMIT_NOFILE` applies per process, and hbbs, hbbr and the API are separate
processes in the one container, so the limit must cover the largest consumer,
not their sum:

```
soft = hard >= max(RELAY_MAX_CONNECTIONS, HBBS_MAX_CONNECTIONS) + API connections + overhead
```

- *API connections*: peak concurrent API, admin panel, web client and reverse
  proxy connections (the API has no connection cap of its own).
- *overhead*: listeners, database files, logs and the s6 runtime - small, but
  not zero.
- Summing `RELAY_MAX_CONNECTIONS + HBBS_MAX_CONNECTIONS` instead of taking the
  maximum is a safe over-estimate if you do not want to reason per process.

`hard` must not exceed the Docker daemon's own hard limit (on systemd hosts the
`LimitNOFILE` of `docker.service`); processes run under `soft`. If the
container's current limit is already comfortably above the caps, keep it: the
override requires explicit nofile values, so set them to the current (or
computed) numbers when you use it for other limits. Check the effective value
and per-process usage under load:

```bash
docker compose exec rustdesk sh -c 'ulimit -n'
docker compose exec rustdesk sh -c 'for p in /proc/[0-9]*; do [ -r "$p/comm" ] || continue; printf "%s %s\n" "$(ls "$p/fd" 2>/dev/null | wc -l)" "$(cat "$p/comm")"; done | sort -rn'
```

Validate a configuration before recreating the service:

```bash
docker compose -f compose.yaml -f compose.limits.yaml config
```

The override applies only when its `-f` is passed: a later plain
`docker compose up -d` (or an installer rerun) recreates the container without
limits.

## API request protection

The Go API bounds request bodies and request rates, and trusts no proxy by
default. These are protective infrastructure bounds, not final commercial
quotas.

### Request body limits

`app.request-body-limit` (default 1048576 = 1 MiB) caps every API request
body. Oversized requests are rejected with HTTP 413 and the standard response
envelope before handlers run, so no downstream reader (including the
server-command audit middleware) can consume an unbounded body. A declared
`Content-Length` is checked first; chunked bodies are bounded while reading.

Explicit route overrides:

| Route | Bound | Reason |
| --- | --- | --- |
| `POST /api/admin/file/upload` | `app.request-body-limit-upload` (default 6291456 = 6 MiB) | 5 MiB PNG limit plus multipart overhead |

The server-command audit middleware additionally caps its own buffered copy at
1 MiB.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_APP_REQUEST_BODY_LIMIT` | 1048576 | Default request body bound in bytes |
| `RUSTDESK_API_APP_REQUEST_BODY_LIMIT_UPLOAD` | 6291456 | Bound for the admin PNG upload route |

### Endpoint-class rate limits

Each request is checked against every class boundary it crosses: public for all
`/api` and `/api/admin` entry, user after authentication, admin on privileged
admin groups, sensitive on selected expensive routes. Each class keeps its own
bounded sliding window (two adjacent fixed windows, weighted) in three
dimensions:

- **per source IP** for every request;
- **per authenticated account**, keyed by the stable user id, for the user,
  admin and sensitive classes; anonymous requests have no account budget;
- **process-wide**, one window per class shared by every source.

The account budget is charged in addition to the per-IP one: two accounts
behind one NAT do not share it, and one account cannot escape it by changing
source address. The process-wide cap bounds address spraying or a distributed
flood that would otherwise multiply the per-IP budget by the number of
addresses. Each window is bounded by `max-entries` and periodically cleaned up.
Rejections are HTTP 429 with `Retry-After` and the standard response envelope;
the throttled log line names the reason (`ip`, `user` or `global`).

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_WINDOW` | `1m` | Window for every class and dimension |
| `RUSTDESK_API_APP_RATE_LIMIT_MAX_ENTRIES` | 10000 | Hard cap on distinct keys in each per-IP and per-user class window; new keys are rejected while full |
| `RUSTDESK_API_APP_RATE_LIMIT_DISABLE` | false | Disable the class limits |

Per-class per-IP budgets (every request):

| Variable | Default | Class |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_PUBLIC` | 6000 | Unauthenticated native/public API |
| `RUSTDESK_API_APP_RATE_LIMIT_USER` | 3000 | Authenticated user API |
| `RUSTDESK_API_APP_RATE_LIMIT_ADMIN` | 600 | Privileged administrator API |
| `RUSTDESK_API_APP_RATE_LIMIT_SENSITIVE` | 120 | Audit writes, file upload, server-command send, GitHub provider calls, capability ZIP download |

Per-class per-account budgets (authenticated requests only):

| Variable | Default | Class |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_PER_USER_USER` | 1200 | One account across all its addresses |
| `RUSTDESK_API_APP_RATE_LIMIT_PER_USER_ADMIN` | 300 | One administrator account |
| `RUSTDESK_API_APP_RATE_LIMIT_PER_USER_SENSITIVE` | 60 | One account's uploads, commands and provider calls |

Per-class process-wide caps (all sources together):

| Variable | Default | Class |
| --- | --- | --- |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_PUBLIC` | 60000 | Unauthenticated native/public API |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_USER` | 30000 | Authenticated user API |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_ADMIN` | 6000 | Privileged administrator API |
| `RUSTDESK_API_APP_RATE_LIMIT_GLOBAL_SENSITIVE` | 1200 | Sensitive operations |

Default justification:

- public 6000/min: a RustDesk client heartbeats about every 40 s (1.5/min), so
  2000 devices behind one NAT produce ~3000/min, leaving room for logins,
  audit writes and panel traffic. Raise it for larger NAT aggregates.
- user 3000/min: several hundred authenticated devices or admin panel
  sessions behind one NAT.
- admin 600/min: privileged operations are operator-driven.
- sensitive 120/min: uploads, DB-writing audit endpoints, server commands and
  outbound provider calls are expensive or abuse-prone; keep this strictest.
  Raise it if a very large NAT aggregate reports throttled audit writes.
- per-user values stay below their per-IP budget (1200 user, 300 admin,
  60 sensitive per minute): one account is one identity whatever address it
  uses, while a NAT still gets the aggregate per-IP budget.
- global caps are ten times one saturated per-IP budget (60000 public,
  30000 user, 6000 admin, 1200 sensitive per minute). A legitimate large
  self-hosted fleet spread over several NAT aggregates stays below them, while
  a spray is capped at what ten saturated aggregates imply. These are
  protective starting values to confirm with load tests, not quotas.

The existing login captcha/ban limiter (`captcha-threshold`, `ban-threshold`)
is unchanged and independent; it keys on the same resolved client IP.

### Metrics endpoint

`GET /api/admin/metrics` (administrator session required) exposes the
observability surface for these limits: rate-limit denials by class and scope,
body-limit rejections, the login-limiter ban count, database pool statistics
and the HBBS/HBBR `metrics` documents from
[Server metrics (admin CLI)](#server-metrics-admin-cli). Add
`?format=prometheus` for the Prometheus text exposition. The response carries
aggregate counters only - no per-IP or per-user labels, peer ids or addresses -
so its cardinality stays bounded. The schema and metric names are documented in
the [API README](../api/README.md#metrics-endpoint).

### Data growth bounds and retention

List and batch endpoints are bounded so one request cannot materialize or
mutate an unbounded set:

- Every list query serves at most **10000 rows per page** (`page_size` is
  clamped, `page` is capped so the OFFSET cannot overflow). The echoed
  pagination reflects the clamped values. Admin UI option lists request 9999
  rows and are served in full; export helpers request far more, so an export
  larger than the cap is a partial CSV and the UI warns when it is truncated.
- Batch delete/update/create endpoints accept at most **1000 identifiers**.
  A larger list is rejected with the standard envelope
  (`code: 101`, message stating the maximum); it is never truncated.

Audit rows written by unauthenticated endpoints are also bounded per field
(independently of the request-body limit): peer IDs 128 bytes, names 255, IPs
64, session IDs 64, UUIDs 128, file paths 1024, file-info JSON 4096 (trimmed to
the longest valid prefix of its file list). Values are cut on UTF-8
boundaries.

The stored columns hold those bounds: `audit_file.info` and `audit_file.path`
are `text`. MySQL maps untagged strings to `varchar(256)` (the ORM's
`DefaultStringSize`), which strict mode would reject for a legitimate bounded
row. PostgreSQL already stored these as `text`, and SQLite does not enforce
widths, so the database-version 295 migration (originally 288) only widens MySQL storage; it
preserves existing rows. The startup migration and the bounded audit queries
are exercised on SQLite by default and on real MySQL/PostgreSQL servers when
`DESKFORGE_TEST_MYSQL_DSN`/`DESKFORGE_TEST_POSTGRES_DSN` point at disposable
databases (see the
[API README](../api/README.md#cross-engine-database-tests)). If an audit insert
fails anyway, the API logs the error (with the peer id) instead of dropping it
silently.

Audit/login history is kept forever by default. Setting a positive
`audit.retention-days` (`RUSTDESK_API_AUDIT_RETENTION_DAYS`) enables a daily
maintenance pass that deletes older `audit_conn`, `audit_file`, `login_log`
and `server_cmd_audit` rows in batches of 1000, at most 100 batches per table
per run. The pass does not cover the server-observed audit table
(`server_audits`): an administrator deletes those rows explicitly in the
admin console. Enabling retention is an **operator decision**: it permanently
deletes history. The pass runs once at startup and then daily (containers
often restart more often than that, so a ticker-only schedule would never
run); each purge is logged, and hitting the batch cap is logged as a warning.

The same pass always removes rows that can no longer be used: `user_token`
rows whose `expired_at` is in the past (including legacy zero expiry, which
the authentication check already rejects) and `mfa_challenge` rows whose
`expires_at` is in the past. This needs no opt-in because no authentication
path can accept those rows; it is bounded and logged the same way.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_AUDIT_RETENTION_DAYS` | 0 | Days to keep audit/login history; 0 = forever, positive = daily bounded purge |

### Trusted proxies

When neither `DESKFORGE_DOMAIN` nor `gin.trust-proxy`
(`RUSTDESK_API_GIN_TRUST_PROXY`) is set, the API calls
`SetTrustedProxies(nil)`: Gin's trust-all default is disabled and `ClientIP`
(used by rate limits, audit rows and the login limiter) is the direct peer
address. Behind a reverse proxy, set `gin.trust-proxy` to the proxy IP/CIDR,
otherwise all clients share the proxy address. Standalone TLS mode terminates
at the API and never trusts forwarding headers; the WebSocket gateway follows
the same policy.

### HTTP server timeouts

The API sets `ReadHeaderTimeout` 10 s (slow-header/Slowloris bound),
`IdleTimeout` 120 s (keep-alive reuse across ~40 s client heartbeats and admin
polling) and `MaxHeaderBytes` 1 MiB. It deliberately sets no `ReadTimeout` or
`WriteTimeout`: those would abort legitimate large uploads and long-running
build/download responses.

## Two-factor authentication

2FA applies to web, native account and OIDC login, not devices using only the
server public key. Configure HTTPS before enrollment. If `SECRET_ENCRYPTION_KEY`
is missing, restore the original key if encrypted data depends on it; otherwise
set a new key (`openssl rand -hex 32`) in `.env` and recreate the container
before enabling 2FA. Never replace an existing key.

### Mandatory administrator policy

Fresh installs enable `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=true`. Existing
installations without this setting retain the previous disabled policy.
To change it, set `true` or `false` in `.env` and recreate the container.
For a fresh installer run, `RUSTDESK_API_APP_REQUIRE_ADMIN_MFA=false` is an opt-out.

When required, every administrator must enroll in the admin panel before signing
in elsewhere. The panel and server logs warn when enforcement is disabled;
the panel also warns separately if the encryption key is missing.
Ordinary users can enroll voluntarily; disabling enforcement does not remove
existing factors. Administrators cannot disable their own required factor.

### Voluntary enrollment

1. Open **Profile → Two-factor authentication**.
2. Scan the QR code with an authenticator and confirm the six-digit code.
3. Save the ten single-use recovery codes and sign in again.

Factor changes require a recent full login and revoke API sessions. Already
issued HBBS JWTs and active remote-control sessions are not revoked by this
operation. Five failed factor attempts begin escalating lockouts. See the
[API 2FA contract](../api/README.md#account-2fa) for session and lockout semantics.

### Account recovery

Use a recovery code if the authenticator is unavailable. After signing in,
disable and re-enroll the factor. For required administrators, removal requires
the local operator reset below. **Regenerate recovery codes** replaces the old codes and
revokes API sessions.

A trusted local operator can unlock an account while preserving its factor:

```bash
docker compose exec -w /app rustdesk /app/apimain unlock-2fa admin
```

If both authenticator and recovery codes are lost:

```bash
docker compose exec -w /app rustdesk /app/apimain reset-2fa admin
```

Replace `admin` with the account username; use the standalone Compose file when
applicable. Reset removes the factor and revokes API sessions, not the password
or role. Sign in again and enroll a new factor. Keep the encryption key with
backups. Rolling back to a version without 2FA enforcement removes that protection.

## Relay configuration

The configured relay list is managed by HBBS and edited in ID server control.
Saved native relay-list commands override the deployment fallback RELAY;
both command spellings share one stored setting. Health checks may select
a subset for traffic but never replace the configured list in the editor.
Standalone Compose owns RELAY and disables relay-list editing; saved overrides
are retained but inactive in standalone mode.

For one configured relay the bundled API and builder use that address without
a second setting. For multiple configured relays, set a public relay address
for the builder if its target requires a single endpoint. Existing deliberately
distinct RUSTDESK_API_RUSTDESK_RELAY_SERVER environment values remain compatible,
as do explicit public builder prefills. A failed native query does not invent a
single relay address. Manually managed API deployments keep their existing endpoint.

## Native runtime policies

ID-server and relay settings saved in the admin panel live in the API database.
The bundled s6 `config-init` step initializes and migrates that database before
HBBS/HBBR start. Each native service independently exports a private snapshot of
saved policies before every process start, including independent service
restarts. Saved settings override startup environment settings.

Effective precedence for ID-server relay settings: saved admin policy > explicit
CLI/`RELAY` argument from the bundled launcher > hyphenated Rust environment
names (for example `RELAY-SERVERS`) > portable underscore aliases (for example
`RELAY_SERVERS`) when supported.

`MAX_RELAY_CONNECTIONS` from earlier releases is the released name of the
same connection budget as `RELAY_MAX_CONNECTIONS` (see the table above).
`RELAY_MAX_CONNECTIONS` is canonical and wins when both are set; otherwise
`MAX_RELAY_CONNECTIONS` is used. The default is 4,096 when neither is set.
Both names accept an integer in the supported range (at least 2); an invalid
value aborts HBBR startup instead of falling back, and the effective value is
logged as `MAX_RELAY_CONNECTIONS=<value>`. The budget bounds concurrent
relay connections together with the pending-pair, active-pair and per-IP
limits. Excess new requests are closed rather than queued. Established
sessions and loopback management are not displaced. Size the budget against
memory, file descriptors and peak concurrency; this is a connection-count
bound, not a byte-accurate memory quota. At the default 1,024 Mibit/s
aggregate bandwidth limit, 4,096 simultaneously busy pairs average just
0.25 Mibit/s each; this default is a connection ceiling for largely idle or
intermittently active sessions, not a throughput capacity guarantee. Large
framed messages and kernel socket buffers can dominate memory; lower the
limit on small hosts and validate with the actual transport mix and
concurrency. The setting is a deployment limit, not a licensing quota.
Existing installs inherit the default. For Compose, change `.env` and recreate
the container with `docker compose up -d`; for direct deployments restart
HBBR with the new environment.

The first TCP relay request is limited to 128 KiB before decoding; WebSocket
requests are bounded by the WebSocket transport instead (64 MiB message,
16 MiB frame). Established relay traffic keeps its original framing and size
limits. A socket write stalled for 30 seconds fails;
successful writes reset the deadline. Slow transfers with continued socket
write progress are not terminated just for taking longer than 30 seconds.
Bandwidth limiter waits are not counted as socket write stalls.

Relay block lists (blocklist/blacklist): admin removals and clears are persisted
in the database. The bundled launcher restores the database snapshot as the
complete list state on every native start (including after an unavailable
hbbr) and rewrites the legacy `blocklist.txt`/`blacklist.txt` files to match the
saved policy, so stale legacy entries cannot reappear. Direct standalone binary
invocations without `DESKFORGE_NATIVE_STATE_FILE` keep the legacy environment
and list-file behavior.

Fail-closed behavior: a database read or export failure, a missing or invalid
snapshot, or a malformed/invalid saved policy prevents the affected native
service from opening listeners; an export failure aborts the launcher before
exec. The bundled API persists supported native policy changes before
delivery. If live delivery fails, it reports an application failure ("Policy
saved, but live application failed or is unknown; inspect current state before
retrying") and the saved policy is restored at the next native start. Export or
validation failures do not overwrite a previous snapshot.

Because `config-init` runs API database initialization and migrations before
HBBS/HBBR, an unavailable external MySQL/PostgreSQL database or a failed
migration prevents the native services and the API from starting. The image
sets `S6_BEHAVIOUR_IF_STAGE2_FAILS=2`, so a failed stage2 initialization (for
example `config-init` or `key-secret`) halts the container instead of leaving
an unhealthy PID 1 with no listeners. Docker's restart policy then retries with
backoff (both bundled Compose files use `restart: unless-stopped`); a standalone
`docker run` without a restart policy exits and must be restarted after fixing
the database or configuration. Docker restart policies react to container exit,
not to healthcheck `unhealthy`; after startup, native longrun services retry
independently.

### Metrics and health endpoint

HBBS and HBBR can each expose an optional Prometheus metrics and health
endpoint. Both are off by default: set `HBBS_METRICS_PORT` for the ID server
and/or `HBBR_METRICS_PORT` for the relay server to a free TCP port
(1..65535). `METRICS_ADDR` selects the shared bind IP address (default
`0.0.0.0` when at least one exporter is enabled). Example ports are 21120 for
HBBS and 21121 for HBBR. An invalid explicit port or address aborts that
native process startup instead of silently falling back, with an error naming
the setting, and the effective listen address is logged when an endpoint
starts. `METRICS_ADDR` is ignored while both ports are unset.

- `GET /metrics` returns the Prometheus text exposition format
  (`text/plain; version=0.0.4; charset=utf-8`) with `deskforge_hbbs_*` or
  `deskforge_hbbr_*` families: connections, active connections or relay
  sessions, registrations or relay sessions, rejections, and the observable
  response-queue, waiting-peer and slot gauges. Counters end in `_total`;
  values are process-local, in memory only, and reset when the native service
  restarts.
- `GET /health` returns `200 OK` with a short plain-text body.
- Unknown paths return 404 and non-GET methods return 405.

Precedence follows the other native options. HBBS checks an explicit
CLI/INI value (`--metrics-port`, `--metrics-addr`) first, then the hyphenated
`HBBS-METRICS-PORT`/`METRICS-ADDR` environment names, then the portable
`HBBS_METRICS_PORT`/`METRICS_ADDR` spellings. HBBR reads
`HBBR_METRICS_PORT`/`METRICS_ADDR` from the environment (the `.env` file is
loaded into it), and `--metrics-port`/`--metrics-addr` win over both.

Each endpoint listens inside the container. Compose publishes no metrics
port, so add mappings for the ports you enable and open them at the host and
upstream firewall, for example:

```yaml
ports:
  - 21120:21120
  - 21121:21121
```

Keep the endpoints private or restrict them at the firewall or reverse
proxy: they have no authentication and expose operational counts.

### Internal environment variables

These variables are reserved for the bundled s6 scripts; do not set them in
`.env`.

- `DESKFORGE_NATIVE_STARTUP=1`: set by `docker/scripts/api-run.sh`. Enables
  managed validation and persist-before-send in the API controller and disables
  the legacy `ReplayServerCmds` startup path (native services restore the
  snapshot themselves). Setting `DESKFORGE_NATIVE_STARTUP=1` on a standalone API
  server without a native snapshot disables legacy `ReplayServerCmds` replay and
  silently loses restart persistence for saved admin server commands.
- `DESKFORGE_NATIVE_STATE_FILE`: set by `docker/scripts/hbbs-run.sh` and
  `docker/scripts/hbbr-run.sh` to the private snapshot path
  (`/run/deskforge-hbbs-state.json` or `/run/deskforge-hbbr-state.json`); the
  bundled scripts export the snapshot before each native start. Do not set it
  manually: an unreadable or malformed snapshot fails native startup before
  listeners open, while leaving it unset keeps standalone environment and
  legacy list-file behavior.
- `DESKFORGE_MANAGED_API=1`: set by `docker/scripts/api-run.sh`. Enables the
  API-only supervised restart/apply path
  (`POST /api/admin/config/product_settings/apply`): after validating and
  auditing the staged configuration, the API drains HTTP responses and exits so
  s6 restarts only the API service, leaving HBBS/HBBR running. Do not set it in
  `.env`; manually supervised deployments restart the API through their
  process manager.

## Image channels

The default Compose image, `ghcr.io/bashrusakh/deskforge:latest`, is the stable
release channel. After the first tagged release under this policy:

| Tag | Contract |
| --- | --- |
| `latest`, `stable` | Same tested stable release manifest; advances only on a stable Git tag build. |
| `MAJOR.MINOR.PATCH` | Image built for the corresponding stable Git tag `vMAJOR.MINOR.PATCH`. |
| `beta` | Tested development build from main or an explicit manual branch build; not for production by default. |
| `sha-<full commit SHA>` | Tested build identified by source commit. |

CI-built images carry three build identities, reported by the public admin
configuration endpoint (`GET /api/admin/config/admin`):

| Field | Meaning |
| --- | --- |
| `version` | Exact Git tag for a tag push; otherwise the nearest reachable tag; `dev` when the repository has no tags. |
| `commit` | Short source commit SHA. |
| `beta` | Channel marker: set only for main-branch or manual beta builds; absent for tag releases and validation builds. |

The channel marker, not the version string, distinguishes beta from stable: a
main build that happens to sit on a tagged commit reports exactly that tag (for
example `v1.0.0`) with `beta` set and its commit, while the stable image from the
same commit reports the same version without the marker. The admin panel footer
shows the version, the short commit and a Beta chip for beta images. Local
source builds have no commit or beta marker and keep the checked-in
`api/resources/version`. Stable publication does not require editing that file.

There is no scheduled publication. PR validation does not publish images.
Before the first stable tag is successfully published, the previous `latest`
image remains available and does not become a tagged release retroactively.

To opt into beta, explicitly replace the image tag in your deployment's
Compose file with `beta`. To pin a release, use its version tag; for an exact
artifact that cannot change on a rebuild, pin its registry digest.

The installer currently downloads deployment templates from main. Review any
template changes against the selected image version, especially before the
first stable release.

## Commercial licensing

Commercial mode is **opt-in**. A fresh or upgraded installation runs with the
activation profile `off`: every feature is available, no quota applies and the
license tables are inert. Only an administrator can change the profile, from
the admin UI (`Server -> License`) or `POST /api/admin/license/profile` with
`confirm: true`.

Program acceptance status (what was verified, what was not) is recorded in
[Licensing and resource governance acceptance](LICENSING-ACCEPTANCE.md).

### Offline license file

A license is a JSON file:

```json
{
  "payload": {
    "version": 1,
    "license_id": "lic_...",
    "scope": { "type": "self_hosted", "identifier": "installation-..." },
    "features": ["sso", "audit"],
    "quotas": { "users": 50, "managed_devices": 500 },
    "issued_at": 1767225600,
    "not_before": 1767225600,
    "expires_at": 1798761600,
    "policy_version": "2026.1"
  },
  "signature": "<standard base64 Ed25519 signature>"
}
```

- `version` must be `1`; a newer artifact is rejected as unsupported.
- `scope.type` is `self_hosted` or `cloud` and must match the active profile.
- `features` come from the bounded v1 vocabulary (`sso`, `ldap`, `audit`,
  `web_client`, `custom_client_builder`, `address_book`, `device_groups`,
  `api_tokens`, `multi_user`, `concurrent_relay_limit`,
  `relay_bandwidth_limit`); an unknown id rejects the whole file.
- `quotas` come from `users`, `managed_devices`, `relay_channels`,
  `address_book_entries`, `assignments`. A value of `0` means **unset**, not
  "zero allowed": it is dropped and a warning is logged.
- Tariff values are never hard-coded: features and quotas come only from the
  signed license or configuration.

**Canonicalization.** The signature covers the exact UTF-8 bytes of the
`payload` member as they appear in the file - the verifier never
re-canonicalizes. Issuers must therefore serialize deterministically (sorted
object keys, no insignificant whitespace, integers only, no duplicate keys).
The verifier rejects duplicate object keys and excessive nesting before
verifying, then parses exactly the bytes it verified.

The artifact is at most 64 KiB. The file and its signature are verified and
discarded; only payload fields and the SHA-256 of the signed payload bytes
(`artifact_hash`) are stored. A failed import never replaces an applied
license; renewal is replacement.

### Public keys

`license.public-keys` (`RUSTDESK_API_LICENSE_PUBLIC_KEYS`) is a comma-separated
list of standard base64 Ed25519 **public** keys (32 bytes). Multiple keys allow
rotation: a license is accepted when any configured key verifies it. There is
no default key. A 64-byte private key is rejected by the length check, but a
32-byte private **seed** is byte-for-byte indistinguishable from a public key
and therefore cannot be structurally rejected: an operator who pastes a seed
gets a key that simply never verifies anything. Only ever configure public
keys. The private/issuance key never ships with the server. An empty
configuration disables import.

| Variable | Default | Meaning |
| --- | --- | --- |
| `RUSTDESK_API_LICENSE_PUBLIC_KEYS` | empty | Comma-separated base64 Ed25519 public keys for offline license verification |
| `RUSTDESK_API_LICENSE_CLOCK_SKEW` | 5m | Tolerance before a clock rollback is declared |
| `RUSTDESK_API_LICENSE_RELAY_FREE_CHANNELS` | 1 | Concurrent outgoing relay pairs per authenticated Free user (`0` = no cap) |
| `RUSTDESK_API_LICENSE_RELAY_FREE_BANDWIDTH_MBPS` | 5 | Per-pair Free relay bandwidth cap in Mb/s (`0` = no cap; a negative or non-finite value aborts startup) |
| `RUSTDESK_API_LICENSE_RELAY_PRO_BANDWIDTH_MBPS` | 32 | Per-pair Pro relay bandwidth cap in Mb/s (`0` = no cap; a negative or non-finite value aborts startup) |

The relay values are protective starting defaults, not final tariffs; the
bandwidth unit is binary, matching HBBR's own Mb/s settings.

Free-tier quotas are a map, `license.free-quotas` (`users`,
`managed_devices`, `address_book_entries`, `assignments`, `relay_channels`;
0/unset = no limit). Each of the five bounded names can also be set through
its own environment variable, `RUSTDESK_API_LICENSE_FREE_QUOTAS_<NAME>`
(for example `RUSTDESK_API_LICENSE_FREE_QUOTAS_USERS`); the environment wins
over the config file, and an unknown name or a zero entry is reported at
startup and either ignored or treated as no limit. A positive
`relay_channels` is the Free per-user relay pair cap and overrides
`license.relay.free-channels`; it never applies to the anonymous pool, whose cap
is HBBR's `RELAY_ANON_FREE_CHANNELS`. A zero or unset `relay_channels` means
"use `license.relay.free-channels`" (the one exception to "0 = no limit", and
only for choosing the fallback): that setting is itself `0` = no cap, exactly
like the other relay caps, so setting both to 0 deliberately disables the Free
relay cap instead of silently hiding an unlimited default. A Pro license's own
`relay_channels` quota is never read for a Free evaluation.

### State machine

The effective state is recomputed from stored fields, the clock and the
profile at every evaluation; the stored `state` column is only a snapshot and
is never trusted to grant Pro.

| State | Meaning | Pro |
| --- | --- | --- |
| `not_activated` | no license applied | no |
| `valid` | inside `not_before .. expires_at` | yes |
| `grace` | up to 14 days after `expires_at` | yes |
| `expired` | after the grace period | no |
| `invalid` | scope mismatch, unusable claims, not yet valid, or an unknown profile | no |
| `revoked` | locally revoked by an administrator | no |
| `clock_rollback` | clock is behind the persisted watermark beyond the skew | no |

Precedence: revoked, then clock rollback, then scope/claims, then expiry.
Grace can never extend past a detected rollback. Restart recovery recomputes
everything from the database; the license row (with its watermark) is never
deleted.

The evaluated license snapshot is cached per API process: import, revoke,
profile change and clock reset invalidate it only in the process that handled
the request. A multi-process API deployment is therefore not supported for
commercial mode - another process keeps serving the old entitlements until it
restarts - and one API process per installation is required (the bundled image
runs one).

Advance notifications use documented thresholds: 14, 7, 3 and 1 day before
expiry, and 7, 3 and 1 day of remaining grace. They are returned in the status
response (`warnings`) and shown in the admin UI; there are no mandatory
client-side marketing screens.

### Clock rollback and its limits

The greatest observed UTC time is persisted as a watermark (`last_seen_at`)
at startup and on license/profile changes. If the system clock is behind
`watermark - clock_skew`, the state becomes `clock_rollback` and no commercial
feature is granted until time catches up. This detects a rolled-back clock; it
is **not absolute protection from the machine owner**, who controls the clock,
the files and the process. The goal is honest drift detection for an honest
operator, not tamper-proofing a hostile root.

The watermark is monotonic but bounded: every write is clamped to
`expires_at + grace + skew`, because past that instant the license is expired
anyway and a larger watermark only turns a forward clock error into a long
lockout. A poisoned watermark from an earlier clock error is clamped at
startup too. If the corrected clock is still behind the clamped watermark, an
administrator can recover with the confirmed `reset-clock` action below; it
lowers only the watermark, never the license.

### Feature gating

With the activation profile on, commercial features are gated per existing
route group. The policy lives in one table
(`api/http/router/feature_policy.go`):

| Feature id | Existing route groups |
| --- | --- |
| `sso` | `/api/admin/oauth/*` provider management only (`list`, `detail`, `create`, `update`, `delete`) |
| `ldap` | LDAP administration only: the `ldap.*` keys of `/api/admin/config/product_settings/*`. LDAP authentication is a login entry and is never gated |
| `audit` | `/api/admin/audit_conn/*`, `/api/admin/audit_file/*` (the commercial centralized-audit views) |
| `web_client` | `/webclient/*`, `/webclient-config/index.js`, `/ws/id`, `/ws/relay`, `/api/shared-peer`, `/api/server-config`, `/api/server-config-v2`, `/api/admin/address_book/shareByWebClient` |
| `custom_client_builder` | `/api/admin/custom_build/*`, `/api/admin/custom_preset/*`, `/api/admin/github_build_config/*`; public capability URLs (`/api/admin/custom_build/public/*`) stay usable |
| `address_book` | `/api/admin/address_book_collection/*`, `/api/admin/address_book_collection_rule/*`, `/api/admin/my/address_book_collection/*`, `/api/admin/my/address_book_collection_rule/*` |
| `device_groups` | `/api/admin/group/*`, `/api/admin/device_group/*` |
| `api_tokens` | `/api/admin/user_token/*` |
| `multi_user` | `/api/admin/user/*` (admin-only subset) |

With the profile off every guard is a no-op and every route behaves exactly as
before. Never gated: local login, LDAP authentication, and the OIDC login
entry (`/api/oidc/*`, the `/api/oauth/*` callbacks, `/api/admin/oidc/*`, and
`/api/admin/oauth/{confirm,bind,bindConfirm,unbind,info}`), 2FA, password
reset, ACL enforcement, the admin console, license management, and the audit
write endpoints - server-side audit logging always stays on. SSO/LDAP sign-in
therefore works at every profile/license state; only SSO and LDAP
administration are commercial features. When password login is disabled, LDAP (if enabled) stays a
password entry and the license status warns (`sso_login_entry`) that SSO
remains the login entry even if the `sso` feature is not included. The public custom-build capability URLs
(`/api/admin/custom_build/public/*`) are outside the guard as well: a link
already issued to a client keeps working after a downgrade.

The audit gate covers only the centralized commercial audit views
(`audit_conn`, `audit_file`). `server_audit` (server-observed audit) and
`login_log` (administrative and personal sign-in history) are administrative
security surfaces: they stay available to administrators at every profile, and
recording audit events is never gated.

A rejection is a standard envelope with code `402` and the message "feature
not included in the current license", distinct from authentication (`403`)
and ACL (`101`) errors; denials are logged with throttling. Native client
routes keep their own `{"error": ...}` error shape.

### Quotas

Quotas come from the license (Pro), or from `license.free-quotas` when
commercial mode is on without a valid license (Free). `0`/unset means **no
limit** and logs a warning; it never means "zero allowed". Enforcement happens
only on creation/mutation: at `N` used a create is rejected with envelope code
`409`, at `N-1` it is accepted (the `N/N+1` boundary). There is no silent
truncation: batches are rejected as a whole.

| Quota | Counts |
| --- | --- |
| `users` | Account rows, on new account creation (register, admin create, SSO provisioning) |
| `managed_devices` | Centrally managed devices: peer rows assigned to an account or a device group |
| `address_book_entries` | Address-book entry rows, on create and bulk sync |
| `assignments` | Devices assigned to an account |
| `relay_channels` | Not an API row count: carried to HBBR as the Pro concurrent relay pair cap (see [Relay commercial context](#relay-commercial-context)) |

Anonymous HBBS registrations are not managed licensed devices: they never
appear in the API device table and never count. The managed-device count is a
single documented seam (`service.ManagedDeviceCount`) over peer rows with an
account owner or a device group; the Device Management assignment state stays
the permission model and does not change what the quota counts. Login and
device registration never fail on a quota. An explicit assignment that would
exceed a quota is rejected with an entitlement error (`managed_devices` or
`assignments`) and writes nothing. Session duration and P2P are never
commercially limited. Audit retention stays a separate setting (0 by default).

### Relay commercial context

Relay is the one resource the API cannot count as rows, so an allowed RELAY
admission answer carries a bounded commercial context to HBBS, which forwards
it to HBBR with the relay grant:

| Field | Bounds | Meaning |
| --- | --- | --- |
| `class` | `pro` or `free` | Evaluated tier of the requester. Omitted with the profile off. |
| `scope` | 1..64 characters from `A-Z a-z 0-9 . _ : -` | Opaque counter key: `user:<id>` for an authenticated Free user, `license:<16 hex of the artifact hash>` for Pro. Omitted for anonymous. |
| `channels` | 1..1000000 | Concurrent outgoing relay pair cap. Omitted = no commercial cap. |
| `bandwidth_kbps` | 1..1000000000 | Per-pair cap in kbit/s (1 kbit = 1024 bit). Omitted = no commercial cap. |

An omitted field is simply absent from the JSON; the grant line below writes it
as `-`.

With the activation profile off none of these fields is sent and the answer is
exactly `{"allow":...,"reason":...}` as before. With it on:

| Requester | class | scope | channels | bandwidth |
| --- | --- | --- | --- | --- |
| Pro with `concurrent_relay_limit` and a positive `relay_channels` quota | `pro` | `license:<hash>` | the quota | Pro per-pair |
| Pro without either | `pro` | `license:<hash>` | none | Pro per-pair |
| Authenticated Free | `free` | `user:<id>` | configured Free per-user | Free per-pair |
| Anonymous | `free` | none (one global pool) | none | Free per-pair |

Every value is bounded: an oversized, malformed or inconsistent context is
dropped by HBBS (the relay still proceeds with no commercial cap), never
guessed, and a Pro claim without its scope is never honored. For an
authenticated Free user, `license.free-quotas.relay_channels` overrides
`license.relay.free-channels` when set. The Pro channel quota is a
concurrent-pair cap, not a row count: `relay_channels` has no API-side usage.

HBBS pushes the context on the existing loopback grant line:

```text
relay-grant <uuid> <guid> <subject-id> [<class> <scope> <channels> <bandwidth-kbps>]
```

The three-field form is the legacy line with no commercial context; the
seven-field form is complete. Anything in between, an unknown class, a
malformed or oversized scope or cap, a Pro context without a scope, or an
unscoped context with a channel cap is rejected (`ERROR`) so the push fails
closed. A repeated push is a no-op: the first target *and* context win.

#### Several HBBR nodes

When the relay list has several configured nodes, HBBS gives each node only its
share of a scope's channel cap instead of the whole cap:

```text
share_i = channels / nodes + (i < channels % nodes ? 1 : 0)
```

`i` is the selected relay's unique index in the configured relay list (the
`relay-servers` list, which only changes on operator action) and `nodes` is
that list's length, so the shares sum to exactly `channels` and parallel
admissions
on different nodes cannot exceed the global ceiling. Reachability is
deliberately not part of the partition: a relay going down or coming back never
changes a share, so it can only lower utilization, never raise it while pairs
admitted under a larger share are still active. One node keeps the full cap. A
node whose share is zero (more nodes than channels) refuses new pairs for that
scope: the grant grammar has no zero cap, so HBBS refuses the relay attempt
instead of granting it uncapped. The per-node share is conservative: a node can
sit below its share while another node's unused capacity cannot be borrowed.

A share change - a relay list change, or a license quota change including a
reduction - applies to new grants only: already-active pairs keep the scope
counters they were admitted under, so the aggregate can stay above the cap
until they end. Active pairs are never killed. A LAN client's local relay entry
must also be in the configured list and own the command port the grant is
delivered to: the entry whose host matches this host's address is preferred,
but a unique command-port match attributes the entry even when its advertised
host differs from that address. An address HBBS cannot attribute to one
consistent node has no provable share, so a capped attempt is refused instead
of granted uncapped.

The anonymous Free pool is not partitioned by HBBS - an anonymous grant carries
no identity context. Set `RELAY_ANON_FREE_CHANNELS` per node so their sum is at
most the intended global anonymous pool; that is a manual but safe
distribution.

`relay-grant` is internal: HBBR must parse it from HBBS pushes, but it is not
admin-sendable. The API's `sendCmd` path rejects the name explicitly for every
target even though the grammar is mirrored for tests and documentation, so an
admin session can neither inject nor extend a grant. Persisted rows of an older
version are skipped on replay.

#### Mixed-version rollout

HBBS and HBBR ship in the same image and must be upgraded together. HBBS
pushes a relay grant that HBBR requires before pairing, and the previous
release has no grant push at all, so either mixed direction fails closed and
relays stop working:

- **Newer HBBR, older HBBS**: no grant arrives, so HBBR closes both legs.
- **Newer HBBS, older HBBR**: the old relay answers the grant line with
  silence (not `ERROR`), HBBS sees no `OK` and refuses the relay.

The API may lag: an older API answers without the commercial members, HBBS
pushes the legacy grant, and HBBR applies only its protective caps - relays
keep working but commercial scope and per-pair caps are not enforced.
Upgrading the API first is harmless. All components may be upgraded in one
deployment.

HBBR enforces the context at pairing, under the same grants lock that consumes
the grant:

- One RAII per-scope counter is taken when a pair completes and released when
  the relay ends; entries are removed at zero. At cap `N` a second pair is
  rejected, leaving the parked leg and its unconsumed grant usable (exactly
  like the active-pair cap). Anonymous Free pairs share one pool capped by
  `RELAY_ANON_FREE_CHANNELS`. The scope map is bounded by
  `max(4096, RELAY_MAX_ACTIVE_PAIRS)`: every active commercial pair owns at
  least one entry, so raising the pair cap raises the map bound with it.
- Bandwidth is shared fairly between classes: Free pairs pass through the Free
  pool and then the total limiter, Pro pairs only through the total limiter,
  whose hard ceiling always applies. See
  [Relay bandwidth fair share](#relay-bandwidth-fair-share).
- The pair's bandwidth limiter is `min(SINGLE_BANDWIDTH, grant bandwidth)`;
  the downgrade limiter is capped the same way. Protective caps always win.
- With the profile off, a legacy grant or no grant context, nothing changes:
  no scope counter and no extra cap.

Finite states: counters are in-memory and per HBBR process, so a restart clears
them; a grant lives at most 30 seconds and a parked leg no longer than that; a
license change (renewal, expiry, downgrade) affects new admissions only, and a
running relay is never killed mid-session by a normal downgrade. Security
revocation is a separate concern and is not made instantaneous here. This
package keeps the existing single-local-HBBR grant transport (`127.0.0.1`
command port): a split relay deployment already fails closed without a grant.
The channel quota is distributed across the configured relay nodes as
described in [Several HBBR nodes](#several-hbbr-nodes).

### Free tier

When commercial mode is on and no valid license is present, the installation
runs as Free. The feature set is fixed by the policy and the numbers come only
from configuration:

| Area | Free |
| --- | --- |
| Basic address-book entries | Available, subject to `address_book_entries` |
| Device assignment | Available, subject to `assignments` |
| Relay | Available within the Free relay context: one outgoing pair per authenticated user, one shared anonymous pool, per-pair bandwidth cap |
| Group/ACL configuration, commercial audit views (`audit_conn`/`audit_file`; server-observed audit and login history stay available), LDAP administration, SSO administration (SSO/LDAP sign-in itself always stays available), web client, custom client builder, API tokens, multi-user administration | Not included |

### Downgrade

After expiry, revocation or a lower license, nothing is deleted and no ACL is
reset. Existing rows stay listable, readable, updatable and deletable; only
new over-quota operations are blocked. Protected devices are never opened by a
license: ACL enforcement is always authoritative and is never gated by a
tariff. A Pro license with no ACL still cannot reach a device. The admin
console and license management stay accessible, and the license page shows
which quotas are over their limit.

### Admin API

All routes require an administrator session (`api-token`):

| Method and path | Purpose |
| --- | --- |
| `GET /api/admin/license/status` | Secret-free status: profile, evaluated state, features, denied features, quotas, usage, over-quota, expiry, grace, warnings |
| `POST /api/admin/license/import` | `{"artifact": "<file contents>"}` - verify and apply/replace |
| `POST /api/admin/license/profile` | `{"profile": "off|self_hosted|cloud", "confirm": true}` - non-off requires confirmation |
| `POST /api/admin/license/revoke` | `{"confirm": true}` - revoke locally, keep the record |
| `POST /api/admin/license/reset-clock` | `{"confirm": true}` - lower a poisoned clock watermark, keep the license |

## Updates and backups

The published image supports Linux amd64 and arm64. Before updating, back up:

- `.env` and the Compose file, including the original JWT and encryption keys.
- `data/server`, `data/api` (including standalone certificates), `data/uploads`
  and the Compose project's `rdgen-data` volume.
- Any external database.

Stop the service or use a consistent database backup. Keep backups private.
HBBS's SQLite database runs in WAL mode: copy `db_v2.sqlite3` together with
its `db_v2.sqlite3-wal` and `db_v2.sqlite3-shm` companions when they exist, or
use SQLite's backup API / `VACUUM INTO` for a live database. Stopping the
service usually checkpoints them into the main file, but that is best effort
while other connections or readers are open, so keep the companions if they
remain.

From the existing Compose directory, using the existing project name (add
`-f compose.standalone.yaml` to each command for standalone HTTPS):

```bash
docker compose pull
docker compose up -d
docker compose ps
docker compose logs --tail=100
```

Check container health, the admin panel and client connectivity. Review upstream
Compose changes separately. After a successful installer rerun, missing keys
from the current `.env.example` are appended to `.env` as comments only.
Existing active and commented keys are not replaced or activated. A private
mode-600 `.env.bak.*` copy is created only when options are added. If the
template cannot be downloaded or `.env` cannot be safely inspected or updated,
the installer reports that synchronization could not complete and existing
values remain unchanged; symlinked or hardlinked `.env` files are skipped
without changes.
For reproducible deployments and rollback, pin a published release version or, for exact artifact identity, its digest (see [image channels](#image-channels)).

For rollback after a database migration, stop the new deployment and restore the
matching pre-upgrade data, configuration and named-volume backup before starting
the previous image. Do not assume the previous binary can read a newer schema.

## Client Builder

See [Client Builder](../github-build/README.md) for GitHub setup, workflow
approval, first build and downloads. The [Client workflow lifecycle](CLIENT-WORKFLOWS.md)
defines source/workflow tag roles, release preparation and the approval sequence.

## Moving an existing installation

### RustDesk OSS or SCTGDesk to DeskForge

Transfer only `id_ed25519` and `id_ed25519.pub`. Database migration is not supported;
do not transfer the old databases, `.env`, or JWT secret. Back up and stop the old
service. Find both key files in its
actual data storage: common container paths are classic OSS `/root`, OSS s6 `/data`, and
SCTGDesk `/usr/local/share/sctgdesk`. A bind mount uses its host path. For a named volume,
copy both files from the stopped container into a private host directory, using the actual
container key path:

```bash
old_container='old-server'
key_dir='/data'
stage='/path/to/private-deskforge-keys'
install -d -m 0700 "$stage"
docker cp "${old_container}:${key_dir}/id_ed25519" "$stage/"
docker cp "${old_container}:${key_dir}/id_ed25519.pub" "$stage/"
```

Prepare [Manual setup](#manual-setup) in a fresh directory, but do not start
DeskForge yet. The following copies the key pair from the staging directory;
adjust both paths to your deployment. It stops if either source is missing,
empty or unreadable, or either destination already exists (including symlinks).

```bash
(
  set -e
  stage='/path/to/private-deskforge-keys'
  dest='/opt/stacks/deskforge/data/server'
  for key in id_ed25519 id_ed25519.pub; do
    test -f "$stage/$key" && test -s "$stage/$key" && test -r "$stage/$key" || exit 1
    sudo test ! -e "$dest/$key" && sudo test ! -L "$dest/$key" || exit 1
  done
  sudo install -d -m 0750 "$dest"
  sudo install -m 0600 "$stage/id_ed25519" "$dest/id_ed25519"
  sudo install -m 0644 "$stage/id_ed25519.pub" "$dest/id_ed25519.pub"
)
```

Continue only if both keys copied successfully. Set client-reachable addresses,
run `docker compose up -d` from the new deployment directory and verify the public key.
Keep the original installation and backup until verified. To roll back, stop
DeskForge and restart the old service with its original configuration and data.

### Existing DeskForge Compose deployment

Back up `.env` and data. Before switching to the current root `compose.yaml`,
retain required WS port mappings or enable the [gateway](#existing-deployments).
Use the existing deployment directory, JWT and `SECRET_ENCRYPTION_KEY` (if set).
Historical unbounded public build-download links are retired on upgrade; see the
[API capability policy](../api/README.md#public-capability-routes). Restoring an older
pre-upgrade database backup also restores those links on an older API.
Move any settings from the old Compose file into `.env`. Keep the actual Compose
project name to reuse named volumes (check it; an older installation may use `docker`).

Stop the old service without removing its container. If it did not bind-mount `data/uploads`,
rescue container-local uploads before the first new `up` replaces the container:

```bash
old_container='old-rustdesk-container'
mkdir -p ./data/uploads
docker cp "${old_container}:/app/resources/public/upload/." ./data/uploads/
```

Skip if uploads are already bind-mounted. Stop and remove retired local builder containers
if present, retaining the `rdgen-data` volume. Pull and start with the actual
project name and existing data directory:

```bash
project='docker'
sudo docker compose -p "$project" pull
sudo docker compose -p "$project" up -d
```

Verify service health and `data/server/id_ed25519.pub`. For rollback, stop DeskForge
and restart with the original project name, Compose file and pre-upgrade data
backup if the database was migrated.

## Source build

Prepare the environment as in [Manual setup](#manual-setup) without starting
the published image. Build and run the local source image using
[Dev Commands](../CONTRIBUTING.md#dev-commands). Client builds use
[Client Builder](../github-build/README.md); preserve the `rdgen-data` volume
during upgrades.

CI (`.github/workflows/build.yml`) runs `cargo fmt --check` for `server/` and
`libs/hbb_common`, the Rust test suites, and `cargo clippy --all-targets` for
`server/`. Clippy is non-gating for now: the step does not pass `-D warnings`, so
warnings do not fail the job until the warning baseline is cleaned and the flag
is added.

## Environment notes

- The bundled HBBS/HBBR launchers always require the server key (`-k _`).
  `ENCRYPTED_ONLY` and raw `KEY` do not control this deployment and are no
  longer advertised in the environment template.
- `RUSTDESK_API_RUSTDESK_KEY_FILE` is the API public-key file setting; the older
  `RUSTDESK_API_KEY_FILE` spelling was not read by Viper. The default remains
  `/data/id_ed25519.pub`. The API validates the native padded-base64 public key
  before using it. See [retired configuration](#retired-configuration) before
  upgrading an installation with a raw key override.
- Configure OAuth/OIDC providers in the admin panel. The historical
  `RUSTDESK_API_OAUTH_*` environment entries are not supported.
  See [OAuth redirect compatibility](#oauth-redirect-compatibility) before upgrading.
- Legacy `oss`, `cache`, and `redis` YAML sections are ignored; remove them from
  custom configuration files. Local PNG uploads continue to use persistent
  `data/uploads`; existing files and valid external branding URLs are unchanged.
- `SECRET_ENCRYPTION_KEY`: required for new non-empty GitHub/OAuth credentials,
  secret-bearing Custom Builder operations, LDAP bind password overrides, TOTP enrollment,
  and nonempty address-book and web-share credentials.
  Missing keys cause secret writes to fail rather than store plaintext.
  See [credential migration](#credential-migration) for existing data.
- `RUSTDESK_API_RUSTDESK_PUBLIC_*`: optional Custom Client Builder prefills, distinct from
  operational server addresses. Unset prefill values fall back to their operational
  values. `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` also supplies the public HTTP(S)
  origin used by the build runner to fetch branding assets; it must be reachable by that
  runner and has no operational-address fallback.
- `RUSTDESK_API_ADMIN_INTERNAL_PORT` (default `21120`): loopback-only internal
  command channel between hbbs and the API in the same container/host, used for
  registration-continuity policy. It is environment-only (there is no
  `config.yaml` key); both the API and HBBS read this one variable, and HBBS
  also accepts the `RUSTDESK-API-ADMIN-INTERNAL-PORT` dash spelling produced by
  its `.env` loader. It binds `127.0.0.1` only; never publish or
  port-map it. If the port cannot be bound, the API keeps running and HBBS
  policy queries fail closed.

### Credential migration

Before upgrading, stop all old API writers and back up the database and deployment
configuration with restricted access. Keep the existing SECRET_ENCRYPTION_KEY; do
not replace it. Startup migrates legacy GitHub credentials, OAuth client secrets
and secret-bearing or noncanonical custom-build/preset JSON in one data transaction
and records a durable completion marker in that same transaction. Later starts skip
the legacy credential scan. Installations already at schema version
290 are handled idempotently, including databases where the earlier startup credential
migration did not complete. The migration runs before HTTP requests or build polling
can access the data.

Schema 293 separately migrates stored personal address-book hashes, shared
address-book passwords and web-share passwords using the same key and envelope.
Their original protocol bytes, ownership, share tokens and durations are retained.
The protocol conversion and its completion marker share one transaction,
separate from the earlier legacy credential migration and schema DDL. Startup
samples one stored value per populated protocol credential column and, when a
key is configured, existing encrypted installation credential columns. This is
a key check, not a full integrity scan; individual authorized reads always
authenticate ciphertext.

A missing key when stored credentials require encryption or decryption, failed
authentication of existing ciphertext, unknown encryption
version, malformed custom JSON or database failure prevents API startup.
A failing data migration rolls back its own credential changes and completion
marker; earlier committed migrations and schema changes are not undone.
A later startup retries incomplete migrations. Restore the original key or repair/restore the affected
record from a trusted backup; local recovery commands remain available without
applying credential migration. An
installation with only legacy plaintext has no ciphertext with which to verify a
key, so the operator must confirm the configured key is the intended one. Never
generate a replacement automatically. Do not start old API replicas against the
migrated database: older readers would see ciphertext instead of the
original OAuth or remote-access credential. For rollback use the pre-upgrade backup and matching configuration.
Existing backups and database pages/logs may contain historical plaintext; protect
and retire them according to your database's backup and sanitization procedures.

If the migration has completed and the API is running, an administrator can
recover an individual damaged OAuth client secret in **Security → Sign-in
providers → Edit**. First verify that the original installation encryption key
is configured. Enter a new client secret from the identity provider and save,
then verify sign-in with that provider. Leaving the field blank keeps the
existing secret only if it can be read. A provider with linked accounts cannot
be deleted as a substitute for repairing its secret.

If the key is missing or incorrect, restore the original deployment key and
recreate the API container before editing credentials. Do not generate a
replacement installation key to repair an individual provider. If the startup
migration has not completed and prevents the API from serving requests, the
admin panel is not a recovery path; follow the backup and key recovery
instructions above first.

### Retired configuration

Before upgrading, keep the existing native private/public keypair and the
deployment configuration backed up.

| Retired input | Supported replacement | Upgrade behavior |
| --- | --- | --- |
| `rustdesk.key` / `RUSTDESK_API_RUSTDESK_KEY` | `rustdesk.key-file` / `RUSTDESK_API_RUSTDESK_KEY_FILE` | A nonempty legacy value is accepted only as a continuity check against the validated file, never as the effective key. |
| `ldap.tls-verify` / `RUSTDESK_API_LDAP_TLS_VERIFY` | `ldap.tls-skip-verify` / `RUSTDESK_API_LDAP_TLS_SKIP_VERIFY` | If the preferred setting is absent, invert the explicit legacy boolean at startup; remove the old input after conversion. |
| `gin.admin-addr` / `RUSTDESK_API_GIN_ADMIN_ADDR` | `gin.api-addr` for the shared HTTP listener | The old field was unused; remove it from custom configuration. |
| `app.api-base` / `RUSTDESK_API_APP_API_BASE` | `rustdesk.public-api-server` / `RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER` for runner-fetched branding assets | The old field was unused; non-strict YAML loading ignores it, and it should be removed from custom configuration. |

For a bundled deployment, compare the old raw public key with the existing
`data/server/id_ed25519.pub`; restore the original **pair** if needed. Do not
generate a replacement pair or copy a public key over a different private key.
If the API is supervised separately, configure the path to the authoritative
public-key file supplied by the actual native server. Once the file and
legacy value agree, remove the raw input from YAML and/or the environment.
A mismatch, malformed value or unreadable file blocks startup when a raw
value remains. A missing native pair with a legacy raw value blocks fresh
key generation. No migration writes key material.

In the bundled image, first-boot key generation refuses to create a new pair
while a legacy raw key remains, and the `config-init` step (`apimain
prepare-native`) requires the configured public-key file to be readable and
valid before native services and the API start. A custom `/app/conf/config.yaml`
must set `rustdesk.key-file` (or `RUSTDESK_API_RUSTDESK_KEY_FILE`). A separately
supervised API keeps its existing startup tolerance for a missing key; the
key-file is read only at startup and load errors are cached, so capabilities
requiring the server key (including custom-client builds) remain failed until a
valid file is configured and the API is restarted.

For LDAP, preserve the effective trust policy explicitly: old
`tls-verify: true` becomes `tls-skip-verify: false`; old
`tls-verify: false` becomes `tls-skip-verify: true` only if you deliberately
accept unverified TLS. The preferred option retains precedence when both
names are present; environment values override YAML for the same name.
If an environment-only preferred setting would newly override legacy
verification with unverified TLS, startup refuses the conflict. Choose an
explicit trust policy and remove the legacy name before restarting.
Remove the old setting after conversion. If neither is set, certificates
are now verified (older custom YAML could implicitly skip verification).
Install the correct CA or configure `ldap.tls-ca-file` rather than disabling
verification. UI-managed enabled LDAP continues to require verified LDAPS;
the host trust policy is not persisted in product settings.

### OAuth redirect compatibility

Register `<public API origin>/api/oidc/callback` as the redirect URI at each
external identity provider. DeskForge already generates this canonical URI
from its API server setting for login and account binding. Before upgrading,
check the provider's allowed redirect URIs and reverse-proxy rules, add the
canonical URI if necessary, and verify login and account binding with a test
account. Remove obsolete entries after verifying the canonical flow.

The obsolete `/api/oauth/callback`, `/api/oauth/login` and `/api/oidc/login`
callback aliases and `/api/oauth/msg` message alias are no longer served.
Restart any in-progress login after upgrading. The message script is served at
`/api/oidc/msg`; admin OAuth provider management and binding routes are unchanged.
