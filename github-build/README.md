# Client Builder

DeskForge builds a branded RustDesk client using GitHub Actions in your own RustDesk fork.
Choose client settings in the web panel; DeskForge starts the build and downloads the
result to your server.

| Platform | Availability |
| --- | --- |
| Windows x64 | Enabled |
| Linux x64 | Enabled |
| Android | Not enabled |

## 1. Prepare GitHub (once)

Use a fork of [the DeskForge-compatible RustDesk client](https://github.com/bashrusakh/rustdesk),
not an unmodified upstream RustDesk repository. Enable Actions in your fork.

The fork needs compatible build workflows (`rustqs-windows.yml`, `rustqs-linux.yml`
and their reusable workflows) under `.github/workflows/`, a protected signed workflow
tag, and a client source tag with a matching `offline-assets-<version>` release.
If these refs or release assets are missing, prepare them as described in
[Maintaining the build repository](#maintaining-the-build-repository).

Create a fine-grained GitHub personal access token for **your client fork only**:

| Repository permission | Access |
| --- | --- |
| Metadata, Contents | Read |
| Actions | Read and write |
| Administration | Read and write |
| Secrets | Read and write |

Administration write access is needed to read the full ruleset protection metadata,
not because DeskForge changes rulesets. Keep the token private.

## 2. Connect DeskForge (once)

1. In the deployment's `.env`, set a unique `SECRET_ENCRYPTION_KEY`
   (for a new key, use `openssl rand -hex 32`). Keep the existing key if configured.
   Apply the environment with `docker compose up -d`.
2. Log in to the admin panel and open **GitHub Build** in the server settings.
3. Enter your repository as `owner/name` and the PAT, then click **Save**.
4. Click **Generate new key** if a payload key has not been configured.
   Click **Push to GitHub Secrets** to synchronize it as `WORKFLOW_PAYLOAD_KEY`.
5. Click **Test connection**. Select a verified workflow tag from the workflow approval
   section and approve it. A branch name or raw commit SHA is not a valid build selector.

The payload key and the server's database encryption key are different secrets.
The optional **Trigger test build** starts a real Windows Actions run and consumes build minutes;
use **Test connection** for a read-only check.

## 3. Build a client

Open **Custom Client**, then:

1. Select Windows x64 or Linux x64 and a version from the available list.
2. Enter the application name, ID server, relay server, API URL and server public key.
   Use addresses that your clients can actually reach, not container-local addresses.
3. Set branding, connection options and permissions as needed. Save a preset if
   you want to reuse the configuration. For a QuickSupport-style support client,
   set **Connection Direction** to **Incoming Only (QuickSupport)** under
   **Security**: it only accepts incoming support connections, with normal
   outgoing connections hidden or disabled. There is no separate QuickSupport
   generator — it is this builder direction. Because such a client is meant to
   be sent to an end user, apply the credential and distribution caution below.
4. Start the build. Follow its status in the build list.
5. When complete, download the ZIP from the admin panel. Test the client on a clean
   target machine before distributing it.

Built executables may contain configured access credentials; distribute them
only to intended recipients. GitHub artifacts and downloaded ZIP archives are
not digital signatures.

Version choices come from matching source tags and asset releases in your configured
repository, not from its current default-branch version. A workflow tag selects
the build machinery; the client version selects the client source and assets.

For local branding uploads referenced by the build, configure the public API origin
(`RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER`) so GitHub runners can reach it.
See [Deployment](../docs/DEPLOYMENT.md#environment-notes).

## Troubleshooting

| Problem | Check |
| --- | --- |
| Cannot save GitHub settings | `SECRET_ENCRYPTION_KEY`, repository name and PAT |
| No workflow tags / approval rejected | Signed annotated tag, workflow files and active tag protection |
| No client versions | Matching source tags and complete asset releases; allow up to five minutes for catalog refresh |
| Workflow fails to decrypt | Push the saved payload key to GitHub Secrets again |
| Branding fetch fails | Public asset URL reachable from GitHub runners |
| Build fails or download unavailable | Open the build log and corresponding Actions run; check the artifact and publication result |

## Maintaining the build repository

See [Maintaining the build repository](../docs/FORKS-AND-PINS.md#maintaining-the-build-repository)
for preparing signed workflow tags, source tags, protected refs and asset releases.

Technical API and approval contract: [API README](../api/README.md).
Project fork and shared-library maintenance: [Maintaining the forks](../docs/FORKS-AND-PINS.md).
