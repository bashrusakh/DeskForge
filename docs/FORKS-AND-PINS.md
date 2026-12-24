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
3. Adapt and review the fork's enabled client workflows and required build assets.
   Use the [Client workflow lifecycle](CLIENT-WORKFLOWS.md) to publish, protect and
   approve refs without replacing an existing source or workflow tag.
4. Verify the supported platforms through DeskForge before distributing new clients.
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

Use the [Client workflow lifecycle](CLIENT-WORKFLOWS.md) as the single ref/release
procedure. It covers the source and asset identities, exact-SHA workflow review,
effective tag protection, preserving signed tag objects on import, DeskForge
approval and Windows/Linux validation.

The mirror covers the shared library, not the complete external build dependency inventory.

The reference directories `rdgen/`, `win-builder/` and `offline-kit/` were removed
in #158. They remain available in Git history at
[`1bab2d3`](https://github.com/bashrusakh/DeskForge/tree/1bab2d30a65f98fd561397157d93b42cdb1a895f),
including the historical source pins and asset SHA-256 values in
`offline-kit/versions.env`.

## Git-sourced dependencies (server build)

The server lockfile is the source of truth for this inventory. Count git-sourced
packages from the repository root with `grep -c 'source = "git+' server/Cargo.lock`;
the server currently resolves two. License values come from the pinned manifests;
unresolved provenance is identified explicitly.

| Package | Version | Locked rev (`server/Cargo.lock`) | License (pinned manifest) | Fork delta over upstream | Consumers in tree | Registry alternative verdict |
| --- | --- | --- | --- | --- | --- | --- |
| [`confy`](https://github.com/rustdesk-org/confy) | 0.4.0-2 | `83db9ec19a2f97e9718aef69e4fc5611bb382479` | `MIT/X11 OR Apache-2.0` | [`store_path_perms` and temporary-file/rename persistence](https://github.com/rustdesk-org/confy/blob/83db9ec19a2f97e9718aef69e4fc5611bb382479/src/lib.rs); missing files return an I/O error | `libs/hbb_common/src/config.rs` (load/store and error handling) | Keep fork pending proof of equivalent persistence and missing-file behavior |
| [`tokio-socks`](https://github.com/rustdesk-org/tokio-socks) | 0.5.2-3 | `bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127` | `MIT` | [SOCKS5 UDP and address conversions](https://github.com/rustdesk-org/tokio-socks/tree/bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127/src), including `Socks5UdpFramed` and `From<TargetAddr> for SocketAddr` | `libs/hbb_common/src/{proxy,tcp,udp,socket_client,lib}.rs`; `server/src/rendezvous_server.rs` (direct UDP via `FramedSocket` and `addr.into()`) | Keep fork; registry 0.5.3 lacks the fork-specific UDP API and conversion |

Both are `git+` lock sources from `github.com/rustdesk-org` at the commits above
(`server/Cargo.lock` records the `rev` query and fragment). They are pinned by
full `rev` in `libs/hbb_common/Cargo.toml`; both lockfiles record the same
commits. Re-evaluate the pins when re-pinning the tracked copy, rather than
following moving branches. These pins do not change the standalone client mirror.

### Other dependency notes

- The relay uses the published TiKV `async-speed-limit` crate (0.4.2) with
  default features; `server/Cargo.lock` records the registry version and checksum.
- `sysinfo` is the MIT-licensed crates.io 0.40.5 release
  (`default-features = false`, `features = ["system"]`), outside the Git-source
  inventory above. It replaces the 0.29.10 fork and its Linux `rlim_max` patch.
  The resolved 0.40.5 source reads `RLIMIT_NOFILE` only from its open-file-limit
  accessor and contains no `setrlimit` call; DeskForge call sites only refresh
  CPU and memory data or read OS metadata, and do not enumerate processes or
  query that accessor. The release requires Rust 1.95; DeskForge pins 1.100.1
  in `rust-toolchain.toml`.
- `machine-uid` is the MIT-licensed crates.io 0.6.0 release, outside the
  Git-source inventory above. It replaces the `rustdesk-org` fork at 0.3.0:
  upstream merged the fork's Windows WOW64 registry-view handling as
  [PR #4](https://github.com/Hanaasagi/machine-uid/pull/4) and released it in
  0.4.0, and 0.6.0 reads the macOS identifier with `gethostuuid(3)` instead of
  `ioreg`, covered by an upstream equality regression test. The `get_uuid()` and
  key-derivation contract is unchanged; legacy and `FORMAT_V1` encrypted
  payloads remain covered by tests.
- `default_net` was removed in #513. See also [NOTICE](../NOTICE).
- **Keep the direct `openssl` dependency:** `server/Cargo.toml` enables
  `openssl` with `features = ["vendored"]`. It is not a Git source and is not in
  the table above, but it is load-bearing. Running
  `cargo tree --locked -e features -i openssl` from `server/` shows the
  `vendored` feature entering the graph only from the direct `hbbs` dependency,
  while `native-tls` (via `tokio-native-tls` ← `hbb_common`) enables only
  `openssl/default`. It is the sole vendored-unification source for the
  `native-tls` musl builds and must not be dropped as "unused".
- **`hbb_common` `client` feature (tracked copy only):**
  `libs/hbb_common/Cargo.toml` defines a default-on `client` feature gating the
  `websocket` module and the Linux `x11`/`users` re-exports, plus the optional
  `tokio-tungstenite`/`tungstenite` dependencies. The server builds `hbb_common`
  with `default-features = false` (both `[dependencies]` and
  `[build-dependencies]` in `server/Cargo.toml`), so `x11`/`users` leave the
  server graph entirely. This is a patch to the tracked copy recorded in
  [`libs/hbb_common/UPSTREAM.md`](../libs/hbb_common/UPSTREAM.md); it is not
  applied to the mirror repository.
- **`tokio-tungstenite`:** the server uses registry `tokio-tungstenite` 0.30 and
  its re-exported `tungstenite` types. The optional client dependencies in the
  tracked `hbb_common` copy retain the `rustdesk-org/tokio-tungstenite` fork
  (0.29, rev `c241b11b03de4881faf1ecd2fe6e867c92f3013b`) for dynamic
  `set_config`; the standalone `libs/hbb_common/Cargo.lock` records it, but the
  server does not enable that feature and does not require the fork. See the
  [transport contract](ARCHITECTURE.md#rust-websocket-transport).
- **WebRTC patch:** the standalone `libs/hbb_common/Cargo.lock` additionally
  resolves the `[patch.crates-io]` `webrtc`/`webrtc-util`/`webrtc-sctp` git rev
  (`49c89bd8d30e6e62e4c1a96cee38fdc11f79ef63`). That patch governs only
  standalone `hbb_common` builds (comment in `libs/hbb_common/Cargo.toml`) and
  the `webrtc` feature is off in the server build, so none of those packages
  appear in the server inventory above.
- **Inventory scope:** the inventory counts lockfile packages, not runtime call
  sites. Confirm active dependencies for the relevant target and feature profile
  with `cargo tree --locked` in `server/` before claiming removal or runtime
  necessity.
