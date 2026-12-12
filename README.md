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
- JWT, OAuth (GitHub, Google, OIDC), LDAP, captcha, and brute-force protection
- English, Russian, and Chinese admin UI with light/dark themes
- Custom Windows x64 and Linux x64 client builder (Android is not enabled)

Not implemented compared with RustDesk Pro: 2FA, RBAC, session recording, device policy,
remote scripts, HA, and backup/restore.

| Dashboard | Custom Client Builder |
|---|---|
| ![Dashboard](docs/screenshots/dashboard.png) | ![Custom Client Builder](docs/screenshots/client-builder.png) |

## Quick start

Requires Docker Engine with Compose v2, `curl` and `jq`. Run it as root or as an account in the `docker`
group; without sudo that account also needs write access to the install directory. This
installs the published image and Compose files into `/opt/stacks/deskforge` (override
with `DESKFORGE_INSTALL_DIR=/absolute/path`); it does not install Docker.

```bash
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh
```

For runtime configuration, upgrades, and migration from RustDesk OSS or SCTGDesk, see
[Deployment](docs/DEPLOYMENT.md).

## Build your own client

[Client Builder — setup and usage](github-build/README.md) explains how to connect your GitHub repository, configure builds, customize a client, and download the result.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development and contribution guidance.

## License

AGPL-3.0 for the covered DeskForge distribution (see [LICENSE](LICENSE)). Bundled and
derived components keep their own licenses; see [NOTICE](NOTICE). This is not a claim
that the component inventory is complete or that the distribution is fully sovereign.
Based on [rustdesk-server](https://github.com/rustdesk/rustdesk-server) (AGPL-3.0),
[rustdesk-api](https://github.com/lejianwen/rustdesk-api), and
[rustdesk-api-web](https://github.com/lejianwen/rustdesk-api-web) (MIT).
