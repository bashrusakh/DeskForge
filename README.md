<div align="center">

# DeskForge

**Self-hosted, RustDesk-compatible server in a single Docker image**

ID/relay servers · REST API · web admin panel · custom client builder

[![License](https://img.shields.io/badge/License-AGPL--3.0-14b8a6?style=for-the-badge)](LICENSE)
[![Stack](https://img.shields.io/badge/Stack-Rust_%7C_Go_%7C_Vue_3-64748b)](AGENTS.md)

</div>

DeskForge runs the RustDesk backend on your own server with a browser admin panel.
It can also build branded Windows and Linux clients through GitHub Actions in your RustDesk fork.

## Features

- Users, groups, tags, personal/shared address books, guest sharing, and audit log
- JWT, OAuth (GitHub, Google, OIDC), LDAP, [account-wide TOTP 2FA](docs/DEPLOYMENT.md#two-factor-authentication), captcha, and brute-force protection
- English, Russian, and Chinese admin UI with light/dark themes
- Browser-based remote control with a same-origin WebSocket gateway
- Custom Windows x64 and Linux x64 client builder

| Dashboard | Custom Client Builder |
|---|---|
| ![Dashboard](docs/screenshots/dashboard.png) | ![Custom Client Builder](docs/screenshots/client-builder.png) |

## Quick start

Requires `curl` and Docker Engine with Compose v2.

Standard HTTP installation (also for an external reverse proxy):

```bash
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh
```

Standalone HTTPS/WSS with automatic Let's Encrypt certificates (public DNS and TCP 80/443 required):

```bash
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh -s -- --domain desk.example.org
```

To update either deployment, rerun the standard installer without `--domain`.
Existing configuration is preserved. See [Deployment](docs/DEPLOYMENT.md) for
setup, HTTPS, upgrades and migration.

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
