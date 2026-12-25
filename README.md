<div align="center">

# DeskForge

### Self-hosted RustDesk-compatible platform

**Your remote desktop infrastructure. Your server. Your control.**

[![Release](https://img.shields.io/github/v/release/bashrusakh/DeskForge?style=flat-square&color=0d9488&label=release)](https://github.com/bashrusakh/DeskForge/releases)
![Docker](https://img.shields.io/badge/Docker-AMD64%20%7C%20ARM64-2496ED?style=flat-square&logo=docker&logoColor=white)
[![License](https://img.shields.io/badge/license-AGPL--3.0-64748b?style=flat-square)](LICENSE)
[![Stack](https://img.shields.io/badge/Stack-Rust%20%7C%20Go%20%7C%20Vue%203-64748b?style=flat-square)](AGENTS.md)

[Quick start](#-quick-start) · [Deployment guide](docs/DEPLOYMENT.md) · [Linux packages](docs/PACKAGING-LINUX.md) · [Kubernetes (Helm)](docs/HELM.md) · [Client Builder](github-build/README.md) · [API](api/README.md)

</div>

---

DeskForge is a self-hosted, RustDesk-compatible platform that brings remote access, device management, web administration and custom client builds together in one deployment. The container image is the published delivery channel; native Linux packages and a Helm chart for Kubernetes are also built from this repository and currently distributed as CI workflow artifacts (no package or chart repository yet).

Stable releases and development builds ship through separate channels, so you can update on your own schedule with explicit version tags for predictable deployments.

## ✨ Feature highlights

| | |
| :--- | :--- |
| 🖥️ **Remote access**<br>RustDesk-compatible ID and relay services, plus browser-based remote control. | 🧩 **Custom Client Builder**<br>Branded Windows and Linux clients, including a QuickSupport-style support module, built through your own GitHub Actions workflows. |
| 👥 **Central administration**<br>Users, groups, devices, address books, sharing and audit history. | 🛡️ **Account security**<br>TOTP 2FA, SSO, LDAP, encrypted credentials and explicit proxy trust. |

## 🖥️ Remote access & administration

Manage your remote desktop infrastructure from a single web interface.

- **Device and account management** — users, groups, devices, tags, personal/shared address books, guest sharing and audit history.
- **Browser-based remote control** — a built-in web client with a same-origin WebSocket gateway.
- **A familiar interface** — English, Russian and Chinese localization, with light and dark themes.

<div align="center">
  <img src="docs/screenshots/dashboard.png" alt="DeskForge dashboard" width="900">
  <p><sub>DeskForge · Administration dashboard</sub></p>
</div>

## 🧩 Make the client your own

Create branded **Windows x64** and **Linux x64** clients directly from DeskForge.

Choose your application name, branding, connection endpoints, permissions and reusable presets. Start a build, follow its progress and download the finished artifact — without leaving the administration panel.

<div align="center">
  <img src="docs/screenshots/client-builder.png" alt="DeskForge Custom Client Builder" width="900">
  <p><sub>DeskForge · Custom Client Builder</sub></p>
</div>

The same builder also produces a QuickSupport-style support client (the TeamViewer QuickSupport analog): choose **Connection Direction → Incoming Only (QuickSupport)**.

<div align="center">
  <img src="docs/screenshots/quick-support.png" alt="DeskForge QuickSupport client" width="300">
  <p><sub>DeskForge · QuickSupport-style client</sub></p>
</div>

| Client platform | Availability |
| :--- | :--- |
| Windows x64 | ✅ Available |
| Linux x64 | ✅ Available |

Builds use your own compatible RustDesk fork, approved protected and signed workflow
tags, and matching client source and asset versions. See the
[Client workflow lifecycle](docs/CLIENT-WORKFLOWS.md) for the ref and release roles.

📖 [Configure your Client Builder](github-build/README.md)

## 🛡️ Security & identity

- **Account-wide TOTP 2FA** with recovery codes; mandatory for administrators by default on new installations. See [two-factor authentication](docs/DEPLOYMENT.md#two-factor-authentication).
- **Flexible authentication** with local accounts, GitHub and Google OAuth, OpenID Connect and LDAP.
- **Credential protection** through encryption of stored integration secrets and supported secret-bearing configuration.
- **Explicit trust boundaries** with trusted-proxy settings, captcha and login abuse protection.
- **Server identity continuity** — invalid or mismatched native keys are rejected instead of silently replaced.

## ⚙️ Built for self-hosting

- **One image, two architectures** — AMD64 and ARM64, with supervised ID, relay and API services.
- **HTTPS your way** — use your existing reverse proxy or built-in HTTPS/WSS with automatic Let's Encrypt certificates and renewal.
- **Manage settings in the browser** — apply supported product settings with an API-only restart, leaving the native servers running.
- **Persistent native policies** — saved ID and relay settings survive independent service restarts; relay health filtering preserves the configured list.
- **Operational essentials** — persistent deployment data, bounded log rotation and separate interactive documentation for native-client and administration APIs.

---

## 📦 Quick start

**Requirements:** Docker Engine · Docker Compose v2 · curl

### 🌐 Standard installation

For HTTP or deployments behind an existing reverse proxy:

```sh
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh
```

### 🔒 Standalone HTTPS

For a public domain with automatic TLS:

```sh
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | sudo sh -s -- --domain desk.example.org
```

To update either deployment on a standard Compose setup, use the explicit upgrade command below (read-only plan, then `--apply`). For custom/manual deployments, rerun the standard installer without `--domain`; existing configuration is preserved.

> [!TIP]
> Standalone HTTPS requires public DNS and reachable TCP ports 80/443, in addition to the native client ports. The installer downloads deployment templates from `main`; see the [deployment guide](docs/DEPLOYMENT.md) for manual setup and version pinning.

## 🐳 Docker release channels

**Registry:** `ghcr.io/bashrusakh/deskforge`

| Channel | Image tag | Intended use |
| :--- | :--- | :--- |
| 🟢 Stable | `stable` / `latest` | Official releases only |
| 📌 Versioned | `MAJOR.MINOR.PATCH` (e.g. `1.0.0`) | Pin a specific release |
| 🧪 Beta | `beta` | Unstable, automatic builds |

`beta` is republished automatically after every release-relevant push to `main` (docs-only changes excluded) and is unstable. Pin an image digest for exact artifact reproducibility.

## 🔄 Updating an existing installation

> [!IMPORTANT]
> Before updating, back up your Compose configuration, `.env`, native server keypair, application data, uploads, build artifacts and any external database. Keep your original JWT and secret-encryption keys. The server backup archive includes the configured local artifact root (`RUSTDESK_API_STORAGE_LOCAL_ROOT`, default `/rdgen-data`); if artifact storage uses S3, back up the bucket and its client update payloads separately (its local scratch root is excluded, see [artifact storage](docs/DEPLOYMENT.md#artifact-storage)).

### Explicit host upgrade (standard Compose deployments)

For an existing standard HTTP or standalone deployment, preview and then apply the upgrade with the installer's explicit upgrade command from the deployment host:

```sh
# Read-only plan (also accepts --dry-run). No files, images or containers change.
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | \
  sudo sh -s -- --upgrade --version v1.2.3

# Apply after reviewing the plan, release notes and advisories.
curl -fsSL https://raw.githubusercontent.com/bashrusakh/DeskForge/main/install.sh | \
  sudo sh -s -- --upgrade --version v1.2.3 --apply
```

Omit `--version` to resolve the newest stable release and pin it. The plan shows current → target identity, the Compose decision with a unified diff for any template difference, inactive `.env` additions (key names only), migration risk and the required backup destination. Apply requires a pre-upgrade backup archive under `data/backups/` (produced by the deployed image's local backup command and checked for a non-empty ZIP header before changes; `--skip-backup` is an explicit, reported override), preserves customized Compose files, pulls the exact target image digest, verifies health/version and prints manual rollback steps. A customized Compose file is kept unchanged only when the upstream template is provably unchanged; otherwise apply refuses before changes. See [Explicit host upgrade](docs/DEPLOYMENT.md#explicit-host-upgrade) for the decision matrix, transparent behavior and limits.

### Manual update

For an existing standard deployment using the stable channel, run from its current Compose directory:

```sh
docker compose pull
docker compose up -d
docker compose ps
```

For standalone installations, retain your existing `compose.standalone.yaml` and Compose project name. If switching from beta, check data-schema compatibility first.

📖 [Full deployment, migration & rollback guide](docs/DEPLOYMENT.md)

---

## 📚 Documentation & support

| Resource | |
| :--- | :--- |
| 🚀 [Getting started](#-quick-start) | Install and configure DeskForge |
| 🛠️ [Deployment guide](docs/DEPLOYMENT.md) | Networking, security, upgrades and backups |
| 🏗️ [Architecture](docs/ARCHITECTURE.md) | Components, Go/Rust contracts and runtime flows |
| 🗄️ [Database support](docs/DATABASE-SUPPORT.md) | Supported engines and verification coverage |
| 📜 [Licensing acceptance](docs/LICENSING-ACCEPTANCE.md) | Licensing and resource-governance verification status |
| 🌐 [WebRTC acceptance](docs/WEBRTC-ACCEPTANCE.md) | Browser direct transport acceptance and rollout |
| 🧩 [Client Builder](github-build/README.md) | Configure and build branded clients |
| 📖 [API documentation](api/README.md) | Integrations and technical contracts |
| 🧱 [API client](packages/api-client/README.md) | Generated OpenAPI types and shared client runtime |
| 💬 [Report an issue](https://github.com/bashrusakh/DeskForge/issues) | Feedback and bug reports |

## 🤝 Contributing

See [PROJECT_RULES.md](rules/PROJECT_RULES.md) for project principles, [CONFIGURATION_RULES.md](rules/CONFIGURATION_RULES.md) for configuration, [UI_RULES.md](rules/UI_RULES.md) for user interfaces, and [CONTRIBUTING.md](CONTRIBUTING.md) for development and contribution guidance.

## 💙 Acknowledgements

DeskForge builds on [RustDesk Server](https://github.com/rustdesk/rustdesk-server) (AGPL-3.0), [rustdesk-api](https://github.com/lejianwen/rustdesk-api) and [rustdesk-api-web](https://github.com/lejianwen/rustdesk-api-web) (MIT). Thank you to their maintainers and contributors.

## License

The covered DeskForge distribution is licensed under [AGPL-3.0](LICENSE). Bundled and derived components retain their respective licenses; see [NOTICE](NOTICE) for the recorded third-party notices.

---

<div align="center">

**Self-hosted. Open source. Built for control.**

</div>
