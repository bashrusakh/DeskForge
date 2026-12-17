<div align="center">

# DeskForge

**Self-hosted, RustDesk-compatible server in a single Docker image**

ID/relay servers · REST API · web admin panel · custom client builder

[![License](https://img.shields.io/badge/License-AGPL--3.0-14b8a6?style=for-the-badge)](LICENSE)
[![Stack](https://img.shields.io/badge/Stack-Rust_%7C_Go_%7C_Vue_3-64748b)](AGENTS.md)

</div>

DeskForge runs the RustDesk backend on your own server with a browser admin panel.
It can also build branded Windows, Linux and Android clients through GitHub Actions in your RustDesk fork.

## Features

- Users, groups, tags, personal/shared address books, guest sharing, and audit log
- JWT, OAuth (GitHub, Google, OIDC), LDAP, [account-wide TOTP 2FA](docs/DEPLOYMENT.md#two-factor-authentication), captcha, and brute-force protection
- English, Russian, and Chinese admin UI with light/dark themes
- Browser-based remote control with a same-origin WebSocket gateway
- Custom Windows x64, Linux x64 and Android arm64 client builder

| Dashboard | Custom Client Builder |
|---|---|
| ![Dashboard](docs/screenshots/dashboard.png) | ![Custom Client Builder](docs/screenshots/client-builder.png) |

## Quick start

Requires `curl` and Docker Engine with Compose v2. Run with Docker access and permission
to create missing files in `/opt/stacks/deskforge` (override with
`DESKFORGE_INSTALL_DIR=/absolute/path`). Existing Compose files and `.env` values are
preserved. After a successful rerun, missing template options are appended as comments,
with a private `.env` backup when options are added. Reruns reuse the project name, files
and directory recorded by existing containers.
Without a recorded deployment, Compose auto-discovery (or `compose.standalone.yaml` when it
is the only base file) applies; set `COMPOSE_FILE` in the shell environment or `.env`
(shell environment wins) to choose files explicitly. Ambiguous deployments are not switched
automatically; see [Deployment](docs/DEPLOYMENT.md#fresh-install).

```bash
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh
```

For a fresh standalone HTTPS/WSS deployment with automatic Let's Encrypt certificates:

```bash
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh -s -- --domain desk.example.org
```

Point public DNS to the host and allow TCP 80/443 before using the public URL.
For an external reverse proxy, use the standard installer without `--domain`.
Update an existing deployment without `--domain`; it never switches modes automatically. See [Deployment](docs/DEPLOYMENT.md)
for configuration, upgrades, and migration from RustDesk OSS or SCTGDesk.

## Build your own client

[Client Builder — setup and usage](github-build/README.md) explains how to connect your GitHub repository, configure builds, customize a client, and download the result.

## Contributing

See [PROJECT_RULES.md](rules/PROJECT_RULES.md) for project principles, [CONFIGURATION_RULES.md](rules/CONFIGURATION_RULES.md) for configuration, [UI_RULES.md](rules/UI_RULES.md) for user interfaces, and [CONTRIBUTING.md](CONTRIBUTING.md) for development and contribution guidance.

## License

AGPL-3.0 for the covered DeskForge distribution (see [LICENSE](LICENSE)). Bundled and
derived components retain their own licenses; see [NOTICE](NOTICE) for the recorded components.
Based on [rustdesk-server](https://github.com/rustdesk/rustdesk-server) (AGPL-3.0),
[rustdesk-api](https://github.com/lejianwen/rustdesk-api), and
[rustdesk-api-web](https://github.com/lejianwen/rustdesk-api-web) (MIT).
