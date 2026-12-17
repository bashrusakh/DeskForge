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
   Review the [browser protocol](#updating-the-browser-protocol) when the supported
   native release changes.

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

## Updating the browser protocol

The browser targets the current supported upstream RustDesk release. The
[protobuf provenance](../api/resources/web/js/protos/PROVENANCE.md) records
the exact release, source revisions and source identities for both schemas.

- Review both browser schemas together whenever the supported native release
  changes, or before changing the browser transport, authentication or session
  protocol. Do not retain obsolete schema revisions solely because the previous
  web client used them.
- Use the complete, unmodified schemas from the same upstream release.
  Adapt browser consumers to that contract; do not introduce legacy aliases
  or selectively transplant fields.
- Verify wire changes against the native client and DeskForge's independently
  pinned server schema. Re-pin the server library only when the server
  actually requires it.
- Regenerate the browser TypeScript codecs through the existing pipeline and run the
  protobuf, web client and affected integration checks. Generation drift
  checks verify reproducibility, not whether the upstream release is current.

Record any deliberate deferral of a protocol update, with its reason and
affected compatibility, in the corresponding issue or PR. Do not track a
moving upstream branch in a production build.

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

The server lockfile is the source of truth for this inventory. Count git-sourced
packages with `grep -c 'source = "git+' server/Cargo.lock` from the repository
root. License values come from the pinned manifests; unresolved provenance is
identified explicitly. The server currently resolves six
git-sourced packages.

| Package | Version | Source (from `server/Cargo.lock`) | License (pinned manifest) | Unique patch over upstream | Consumers in tree | Registry alternative verdict |
| --- | --- | --- | --- | --- | --- | --- |
| `async-speed-limit` | 0.3.1-1 | `git+https://github.com/open-trade/async-speed-limit#8d1851d967b1014eb263bae23053a0e513431a9f` | `MIT OR Apache-2.0` | None documented in tree (direct git dep, no rev in `server/Cargo.toml`; the lock pins the commit) | `server/src/relay_server.rs` (`use async_speed_limit::Limiter`, relay bandwidth limiting) | Unverified in tree; no patch documented, so a registry switch is not ruled out — verify crates.io availability/API at re-pin before switching |
| `confy` | 0.4.0-2 | `git+https://github.com/rustdesk-org/confy?rev=83db9ec19a2f97e9718aef69e4fc5611bb382479#83db9ec19a2f97e9718aef69e4fc5611bb382479` | `MIT/X11 OR Apache-2.0` | [`store_path_perms` and temporary-file/rename persistence](https://github.com/rustdesk-org/confy/blob/83db9ec19a2f97e9718aef69e4fc5611bb382479/src/lib.rs); missing files return an I/O error | `libs/hbb_common/src/config.rs` (load/store and error handling) | Keep fork pending proof of equivalent persistence and missing-file behavior |
| `default_net` | 0.1.0 | `git+https://github.com/rustdesk-org/default_net?rev=78f8f70cd85151a3a2c4a3230d80d5272703c02e#78f8f70cd85151a3a2c4a3230d80d5272703c02e` | Unresolved (see note below) | [Default-route MAC selection](https://github.com/rustdesk-org/default_net/tree/78f8f70cd85151a3a2c4a3230d80d5272703c02e); no matching upstream release established | `libs/hbb_common/src/fingerprint.rs` (MAC selection with fallback); called by `version_check_request()` | Separate registry projects are not drop-in replacements; investigate #513 |
| `machine-uid` | 0.3.0 | `git+https://github.com/rustdesk-org/machine-uid?rev=381ff579c1dc3a6c54db9dfec47c44bcb0246542#381ff579c1dc3a6c54db9dfec47c44bcb0246542` | `MIT` | [Windows WOW64 registry-view handling](https://github.com/rustdesk-org/machine-uid/commit/381ff579c1dc3a6c54db9dfec47c44bcb0246542) | `libs/hbb_common/src/lib.rs` (`get_uuid()`), `src/password_security.rs`, `src/config.rs`; `server/tests/libsodium_compat.rs` | Investigate registry migration and old-to-new encrypted-data compatibility in #511 |
| `sysinfo` | 0.29.10 | `git+https://github.com/rustdesk-org/sysinfo?rev=90b1705d909a4902dbbbdea37ee64db17841077d#90b1705d909a4902dbbbdea37ee64db17841077d` | `MIT` | [Former `rlim_max` branch patch](https://github.com/rustdesk-org/sysinfo/commit/90b1705d909a4902dbbbdea37ee64db17841077d) caps the hard limit passed to `setrlimit(RLIMIT_NOFILE)` | `libs/hbb_common/src/fingerprint.rs`, `src/lib.rs` (`version_check_request()` and re-export) | Investigate current upstream API, limits and fingerprint semantics in #512 |
| `tokio-socks` | 0.5.2-3 | `git+https://github.com/rustdesk-org/tokio-socks?rev=bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127#bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127` | `MIT` | [SOCKS5 UDP and address conversions](https://github.com/rustdesk-org/tokio-socks/tree/bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127/src), including `Socks5UdpFramed` and `From<TargetAddr> for SocketAddr` | `libs/hbb_common/src/{proxy,tcp,udp,socket_client,lib}.rs`; `server/src/rendezvous_server.rs` (direct UDP via `FramedSocket` and `addr.into()`) | Keep fork; registry 0.5.3 lacks the fork-specific UDP API and conversion |

Notes:

- The five shared Git dependencies are pinned by full `rev` in the tracked
  `hbb_common` manifest; both lockfiles record the same commits. Re-evaluate
  the pins when re-pinning the tracked copy, rather than following moving
  branches. The standalone client mirror is not changed by these pins.
- `default_net` at the recorded commit has neither a manifest `license` field
  nor a license file in its repository tree. Its license/provenance remains
  unresolved (#513); do not infer a license from RustDesk or from similarly
  named registry crates. See also [NOTICE](../NOTICE).
- The inventory counts lockfile packages, not runtime call sites. Confirm
  active dependencies for the relevant target and feature profile with
  `cargo tree --locked` before claiming removal or runtime necessity.

- The server uses registry `tokio-tungstenite` and its re-exported
  `tungstenite` types. The optional client dependencies in the tracked
  `hbb_common` copy retain the RustDesk fork for dynamic `set_config`;
  the server does not enable that feature and does not require the fork.
  See the [transport contract](ARCHITECTURE.md#rust-websocket-transport).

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
  packages appear in the server inventory above.
