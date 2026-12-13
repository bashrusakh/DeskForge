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
Automatic upstream sync is required where technically possible. The scheduled sync is operational ([example run](https://github.com/bashrusakh/hbb_common/actions/runs/48874125560)).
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
   the [Client Builder maintainer steps](../github-build/README.md#maintaining-the-build-repository).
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

The frozen reference directories `rdgen/`, `win-builder/` and `offline-kit/` were
removed. They remain available in Git history at
[`1bab2d3`](https://github.com/bashrusakh/DeskForge/tree/1bab2d30a65f98fd561397157d93b42cdb1a895f),
including the historical source pins and asset SHA-256 values in
`offline-kit/versions.env`.

The retired local client builders and legacy API distribution packaging are
also removed from the active tree. For historical reference, see the
[pre-cleanup tree](https://github.com/bashrusakh/DeskForge/tree/81699f26184ac0bb67d0074373735ae7d9263c0a)
for the old Docker builders and API Docker/Debian/systemd packaging. The active
API is built directly for development or as part of the combined server image;
client builds use the provider workflows. The API's MIT license remains in
[`api/LICENSE`](../api/LICENSE).

The upstream dependency
inventory is incomplete; the mirror does not make the entire project independent
of external build dependencies.
