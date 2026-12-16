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
- Validate Windows, Linux and Android builds through DeskForge and test their outputs before
  distributing them.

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

## Git-sourced dependencies (server build)

Recounted from `server/Cargo.lock` at `42facae` on `chore/arch-optimization`
with `grep -c 'source = "git+' server/Cargo.lock`: **7 packages** (488
`[[package]]` entries in total). A package enters this inventory only when
the committed server lockfile resolves it from a `git+` source; manifest
declarations in `server/Cargo.toml` / `libs/hbb_common/Cargo.toml` explain
why, but the lockfile is the counted source of truth. License values below
come from the pinned checkout's `Cargo.toml` as resolved locally; where that
manifest carries no license field the entry says "verify at pin" rather than
guessing.

| Package | Version | Source (from `server/Cargo.lock`) | License (pinned manifest) | Unique patch over upstream | Consumers in tree | Registry alternative verdict |
| --- | --- | --- | --- | --- | --- | --- |
| `async-speed-limit` | 0.3.1-1 | `git+https://github.com/open-trade/async-speed-limit#8d1851d967b1014eb263bae23053a0e513431a9f` | `MIT OR Apache-2.0` | None documented in tree (direct git dep, no rev in `server/Cargo.toml`; the lock pins the commit) | `server/src/relay_server.rs` (`use async_speed_limit::Limiter`, relay bandwidth limiting) | Unverified in tree; no patch documented, so a registry switch is not ruled out — verify crates.io availability/API at re-pin before switching |
| `confy` | 0.4.0-2 | `git+https://github.com/rustdesk-org/confy#83db9ec19a2f97e9718aef69e4fc5611bb382479` | `MIT/X11 OR Apache-2.0` | None documented in tree (via `hbb_common`) | `libs/hbb_common/src/config.rs` (`confy::load_path` / `store_path`) | Unverified in tree; verify at re-pin |
| `default_net` | 0.1.0 | `git+https://github.com/rustdesk-org/default_net#78f8f70cd85151a3a2c4a3230d80d5272703c02e` | verify at pin (pinned manifest has no license field) | None documented in tree (via `hbb_common`) | `libs/hbb_common/src/fingerprint.rs` (`default_net::get_mac()`) | Unverified in tree; verify at re-pin |
| `machine-uid` | 0.3.0 | `git+https://github.com/rustdesk-org/machine-uid#381ff579c1dc3a6c54db9dfec47c44bcb0246542` | `MIT` | None documented in tree (via `hbb_common`) | `libs/hbb_common/src/lib.rs` (`get_uuid()`: `machine_uid::get()`; also re-exported) | Unverified in tree; verify at re-pin |
| `sysinfo` | 0.29.10 | `git+https://github.com/rustdesk-org/sysinfo?branch=rlim_max#90b1705d909a4902dbbbdea37ee64db17841077d` | `MIT` | Branch `rlim_max` (see `libs/hbb_common/Cargo.toml` comment referencing the upstream sysinfo issue; the pinned rev caps `RLIMIT_NOFILE` handling) | `libs/hbb_common/src/fingerprint.rs` (`sysinfo::System`); re-exported from `libs/hbb_common/src/lib.rs` | Fork branch required as pinned; registry equivalence unverified in tree |
| `tokio-socks` | 0.5.2-3 | `git+https://github.com/rustdesk-org/tokio-socks#bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127` | `MIT` | None documented in tree (via `hbb_common`) | `libs/hbb_common/src/lib.rs` (re-export), `src/proxy.rs` (`Socks5Stream`), `src/tcp.rs`, `src/udp.rs` (`Socks5UdpFramed`), `src/socket_client.rs` | Unverified in tree; verify at re-pin |
| `tokio-tungstenite` | 0.29.0 | `git+https://github.com/rustdesk-org/tokio-tungstenite?rev=c241b11b03de4881faf1ecd2fe6e867c92f3013b#c241b11b03de4881faf1ecd2fe6e867c92f3013b` | `MIT` | `set_config` setter — upstream exposes `get_config` only, so a message cap lowered before authorization could never be lifted again; one commit on top of the fork tag, pinned by rev (`libs/hbb_common/Cargo.toml` comment; used via `set_config`/`set_max_packet_length` in `libs/hbb_common/src/websocket.rs`) | Server WebSocket endpoints: `server/src/relay_server.rs` and `server/src/rendezvous_server.rs` (`accept_hdr_async_with_config`); `hbb_common` client WebSocket (`src/websocket.rs`) when the `client` feature is on | Fork patch required: a registry `tokio-tungstenite` without `set_config` does not satisfy the consumer. Keep `server/Cargo.toml` and `libs/hbb_common/Cargo.toml` on the same rev in lockstep (comment in `server/Cargo.toml`) |

Notes:

- **Removed by the optimization branch:** the git-sourced `reqwest`
  (`git+https://github.com/rustdesk-org/reqwest#9cb758c9fb2f4edc62eb790acfd45a6a3da21ed3`
  in the pre-optimization lock) was deleted with the other unused direct
  dependencies in `de09a83`; `reqwest` no longer appears in `server/Cargo.lock`
  or either manifest.
- **Kept on purpose:** the direct `openssl` dependency
  (`server/Cargo.toml`, `features = ["vendored"]`) is not a git source and is
  not in the table above, but it is load-bearing:
  `cargo tree -e features -i openssl` at `f09b2be` shows the `vendored`
  feature entering the graph only from the direct `hbbs` dependency, while
  `native-tls` (via `tokio-native-tls` ← `hbb_common`) enables only
  `openssl/default`. It is therefore the sole vendored-unification source
  for the `native-tls` musl builds and must not be dropped as "unused"
  (recorded in `33f197e`).
- **`hbb_common` `client` feature profile (local patch, tracked copy only):**
  `libs/hbb_common/Cargo.toml` defines a default-on `client` feature gating
  the `websocket` module and the Linux `x11`/`users` re-exports, plus the
  optional `tokio-tungstenite`/`tungstenite` dependencies. The server builds
  `hbb_common` with `default-features = false` (both `[dependencies]` and
  `[build-dependencies]` in `server/Cargo.toml`), so `x11`/`users` leave the
  server graph entirely. This is a patch to the tracked copy recorded in
  [`libs/hbb_common/UPSTREAM.md`](../libs/hbb_common/UPSTREAM.md); it is not
  applied to the mirror repository.
- The standalone `libs/hbb_common/Cargo.lock` additionally resolves the
  `[patch.crates-io]` `webrtc`/`webrtc-util`/`webrtc-sctp` git rev
  (`49c89bd8d30e6e62e4c1a96cee38fdc11f79ef63`). That patch governs only
  standalone `hbb_common` builds (comment in `libs/hbb_common/Cargo.toml`)
  and the `webrtc` feature is off in the server build, so none of those
  packages appear in the 7 above.
