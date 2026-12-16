# Maintaining the forks

This is maintainer guidance. To configure and use the client builder, see
[Client Builder](../github-build/README.md).

## Repository ownership

| Repository | Role |
| --- | --- |
| [DeskForge](https://github.com/bashrusakh/DeskForge) | Server, API, admin panel and tracked shared-library copy |
| [bashrusakh/rustdesk](https://github.com/bashrusakh/rustdesk) | Client fork and sole executable client-build workflow source |
| [bashrusakh/hbb_common](https://github.com/bashrusakh/hbb_common) | Mirror of the upstream shared library |
| [libs/hbb_common/UPSTREAM.md](../libs/hbb_common/UPSTREAM.md) | Exact DeskForge library pin and local patch record |

Keep the shared-library mirror free of behavioral patches on all branches.
Its only extra library-repository changes are license metadata and the upstream sync
workflow. Sync upstream history by merge, never by rewriting published history.
Automatic upstream sync is required where technically possible.
If automation fails, merge upstream `main` into mirror `main`, keeping the license
metadata and sync workflow. Preserve `LICENSE`, the Cargo manifest's license field,
and `.github/workflows/sync-upstream.yml` when resolving conflicts. Do not force-push.

## Updating the client fork

1. Merge the required upstream client changes into the client fork.
2. Keep the `libs/hbb_common` submodule URL on the owned mirror. Fetch and check out the
   intended full commit SHA in the submodule, then stage the submodule gitlink and any
   changed `.gitmodules` entry. A tag name alone is not a source identity.
3. Adapt and verify the fork's own workflows and required build assets. Publish new
   client source/asset releases and a reviewed, protected, signed workflow tag using
   the [build repository maintainer steps](#maintaining-the-build-repository).
4. Never overwrite an already-published source or workflow tag. If an upstream tag
   collides with an existing fork tag, record both commits and use a distinct name.
5. Verify the supported platforms through DeskForge before distributing new clients.

## Updating DeskForge's shared library

The server's tracked copy is separate from the client's submodule. Re-pin it when
the server actually needs a different library revision, not merely because the
client version changes.

1. Fetch the target full SHA from the mirror.
2. Save `libs/hbb_common/UPSTREAM.md` and replace the tracked library with a clean copy
   of that SHA (without its Git metadata). Work on a clean branch.
3. Re-evaluate each recorded patch: carry it forward only if the new source still
   needs it for an established DeskForge requirement. Update the pin and patch record.
4. Ensure the upstream public test fixtures `tests/data/websocket-{cert,key}.pem`
   remain tracked; root ignore rules may require force-adding these two files.
5. Run the shared-library and server checks in [CONTRIBUTING.md](../CONTRIBUTING.md#dev-commands).
   The library's own tests are not run by the server's test suite.

## Maintaining the build repository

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
- Validate a Windows and Linux build through DeskForge and test their outputs before
  distributing them.

DeskForge dispatches the approved workflow, polls the exact run, downloads its artifact,
validates it and publishes it locally. Build settings travel in an encrypted payload;
the exported configuration excludes private settings and secrets. Build executables
can contain the configured access credentials: distribute them only to intended recipients.
GitHub artifacts and local download archives are not signatures.

### Import existing refs and assets

From a local clone of your own client fork, with `origin` pointing at that fork and
an authenticated `gh` CLI, the following example imports existing refs without changing
the signed workflow tag. Replace `owner/rustdesk` with your fork. Choose matching, trusted versions; the values below are placeholders.

```bash
src=https://github.com/bashrusakh/rustdesk.git
for tag in workflow-vX.Y.Z X.Y.Z offline-assets-X.Y.Z; do
  git fetch "$src" "refs/tags/$tag:refs/tags/$tag" || exit 1
  git push origin "refs/tags/$tag" || exit 1
done

gh release download offline-assets-X.Y.Z -R bashrusakh/rustdesk --pattern '*.zip' -D assets
# Verify the downloaded files against the source release's digests before upload.
gh release create offline-assets-X.Y.Z -R owner/rustdesk --verify-tag assets/*.zip
```

Apply the tag protection described above, then approve the workflow in DeskForge.
Do not overwrite existing tags/releases; use this example only for missing refs/assets.

The mirror covers the shared library, not the complete external build dependency inventory.
