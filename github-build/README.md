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
Prepare the platform workflows and their refs/releases using the
[Client workflow lifecycle](../docs/CLIENT-WORKFLOWS.md).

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
   section and approve it. The [lifecycle guide](../docs/CLIENT-WORKFLOWS.md) explains
   the required tag protection and why branch names or raw commit SHAs are not selectors.

The payload key and the server's database encryption key are different secrets.
The optional **Trigger test build** starts a real Windows Actions run and consumes build minutes;
use **Test connection** for a read-only check.

## 3. Build a client

Open **Custom Client**, then:

1. Select Windows x64 or Linux x64 and a version from the available list.
2. Enter the application name, ID server, relay server, API URL and server public key.
   Use addresses that your clients can actually reach, not container-local addresses.
   For the ID and relay servers use `host` or `host:port` (omit the default
   21116/21117 ports), and give the API as a full URL such as `https://host` or
   `http://host:21114`.
3. Set branding, connection, client behavior and permissions as needed. Save a
   preset if you want to reuse the configuration. Settings-visibility options
   are for managed deployments, where recovery is by rebuilding and redeploying
   the client. For a QuickSupport-style support client, set **Connection
   Direction** to **Incoming Only (QuickSupport)** under **Security**.
4. Start the build. Follow its status in the build list.
5. When complete, download the ZIP from the admin panel. Test the client on a clean
   target machine before distributing it.

Built executables may contain configured access credentials; distribute them
only to intended recipients. GitHub artifacts and downloaded ZIP archives are
not digital signatures.

Version choices use source tags and matching offline-assets releases in your configured
repository, not the current default-branch version. See the
[Client workflow lifecycle](../docs/CLIENT-WORKFLOWS.md) for each ref's role.

For local branding uploads referenced by the build, configure the public API origin
(`RUSTDESK_API_RUSTDESK_PUBLIC_API_SERVER`) so GitHub runners can reach it.
See [Deployment](../docs/DEPLOYMENT.md#environment-notes).

## Troubleshooting

| Problem | Check |
| --- | --- |
| Cannot save GitHub settings | `SECRET_ENCRYPTION_KEY`, repository name and PAT |
| GitHub repository field is empty | Configure the client repository (`owner/name`) and PAT in **GitHub Build** before loading versions |
| Configured repository has no saved PAT | Save the fine-grained PAT in **GitHub Build** to enable workflow-tag approval; then explicitly approve an eligible tag if no current approval is available |
| Configured repository has no approved workflow tag | Select and explicitly approve an eligible signed, protected tag in **GitHub Build**; if none is listed, check its signature/protection and the default-branch/tagged-workflow readiness in the lifecycle guide |
| Version catalog reports missing or stale approval, but the status badge says **Approved** | The badge reflects stored approval metadata, not a live provider check. Save the fine-grained PAT if it is missing, reload **GitHub Build**, select an eligible tag and explicitly click **Approve** again |
| No client versions after approval | Check matching source tags and `offline-assets-<version>` releases, including all required files and provider digests, in the configured repository; allow up to five minutes for catalog refresh |
| Workflow fails to decrypt | Push the saved payload key to GitHub Secrets again |
| Branding fetch fails | Public asset URL reachable from GitHub runners |
| Build fails or download unavailable | Open the build log and corresponding Actions run; check the artifact and publication result |

## Maintaining the build repository

See the [Client workflow lifecycle](../docs/CLIENT-WORKFLOWS.md) for preparing,
protecting and approving workflow tags, source tags and asset releases.

Technical API and approval contract: [API README](../api/README.md).
Project fork and shared-library maintenance: [Maintaining the forks](../docs/FORKS-AND-PINS.md).
