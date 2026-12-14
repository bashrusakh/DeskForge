# Client Builder

DeskForge builds a branded RustDesk client using GitHub Actions in your own RustDesk fork.
Choose client settings in the web panel; DeskForge starts the build and downloads the
result to your server.

| Platform | Availability |
| --- | --- |
| Windows x64 | Enabled |
| Linux x64 | Enabled |
| Android | Enabled |

## 1. Prepare GitHub (once)

Use a fork of [the DeskForge-compatible RustDesk client](https://github.com/bashrusakh/rustdesk),
not an unmodified upstream RustDesk repository. Enable Actions in your fork.

The fork needs compatible build workflows (`rustqs-windows.yml`, `rustqs-linux.yml`,
`rustqs-android.yml` and their reusable workflows) under `.github/workflows/`, a protected signed workflow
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

1. Select Windows x64, Linux x64 or Android and a version from the available list.
2. Enter the application name, ID server, relay server, API URL and server public key.
   Use addresses that your clients can actually reach, not container-local addresses.
3. Set branding, connection options and permissions as needed. Save a preset if
   you want to reuse the configuration.
4. Start the build. Follow its status in the build list.
5. When complete, download the ZIP from the admin panel. Test the client on a clean
   target machine before distributing it.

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

This section is for the person maintaining the client fork, not for each build.

- Keep executable workflows in the client fork. Review the workflow version you intend
  to trust; the workflow must declare `workflow_dispatch` and contain the
  `# deskforge-workflow-identity-guard: v1` marker.
- Publish a **signed annotated tag** (for example `workflow-v1.2.3`) pointing at that
  reviewed workflow commit. GitHub must report the tag signature as verified and valid.
  If importing an existing trusted signed tag, preserve the original tag object rather than re-creating it.
  Do not reuse the same name for a branch. If using a configured Git signing key:
  `git tag -s workflow-v1.2.3 <reviewed-commit>`, then
  `git push origin refs/tags/workflow-v1.2.3`. Use a new tag for each workflow revision.
- In the fork's GitHub Settings → Rules → Rulesets, create an active tag ruleset
  matching the workflow tag(s), with **Restrict updates**, **Restrict deletions**,
  and no bypass actors. The token must be subject to the rules. Select and approve
  the new tag in DeskForge after publishing it.
- Publish the client source tag and a matching `offline-assets-<version>` release
  with these exact files (and provider SHA-256 digests):
  `windows-x64-release.zip`, `usbmmidd_v2.zip`,
  `rustdesk_printer_driver_v4-1.4.zip`, `printer_driver_adapter.zip`.
  [Existing asset releases](https://github.com/bashrusakh/rustdesk/releases) show the
  expected layout. Copy only trusted, version-matched assets into your own repository.
  Releases are repository-specific: copying a Git tag alone does not copy its assets.
- Validate a Windows, Linux and Android build through DeskForge and test their outputs before
  distributing them.

DeskForge dispatches the approved workflow, polls the exact run, downloads its artifact,
validates it and publishes it locally. Build settings travel in an encrypted payload;
the exported configuration excludes private settings and secrets. Build executables
can contain the configured access credentials: distribute them only to intended recipients.
GitHub artifacts and local download archives are not signatures.

### Example: import a working set of refs and assets

From a local clone of your own client fork, with `origin` pointing at that fork and
an authenticated `gh` CLI, the following example imports existing refs without changing
the signed workflow tag. Replace `owner/rustdesk` with your fork. These are example
versions, not a required or automatically selected pin.

```bash
src=https://github.com/bashrusakh/rustdesk.git
for tag in workflow-v1.3.8 1.5.0 offline-assets-1.5.0; do
  git fetch "$src" "refs/tags/$tag:refs/tags/$tag" || exit 1
  git push origin "refs/tags/$tag" || exit 1
done

gh release download offline-assets-1.5.0 -R bashrusakh/rustdesk --pattern '*.zip' -D assets
# Verify the downloaded files against the source release's digests before upload.
gh release create offline-assets-1.5.0 -R owner/rustdesk --verify-tag assets/*.zip
```

Apply the tag protection described above, then approve the workflow in DeskForge.
Do not overwrite existing tags/releases; use this example only for missing refs/assets.

Technical API and approval contract: [API README](../api/README.md).
Project fork and shared-library maintenance: [Maintaining the forks](../docs/FORKS-AND-PINS.md).
