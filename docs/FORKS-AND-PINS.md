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

Keep the shared-library mirror free of behavioral patches on all branches. Its only
extra changes are license metadata and the upstream sync workflow; sync upstream `main`
by merge, never rewriting published history. Automatic sync is required where possible;
if it fails, merge upstream `main` into mirror `main`, preserving `LICENSE`, the Cargo
manifest's license field and `.github/workflows/sync-upstream.yml` in conflicts. Do not
force-push.

## Updating the client fork

1. Merge required upstream client changes into the client fork.
2. Keep the `libs/hbb_common` submodule URL on the owned mirror. Fetch and check out the
   intended full commit SHA, then stage the submodule gitlink and any `.gitmodules`
   change. A tag is not a source identity.
3. Adapt and review enabled client workflows and required build assets; use the
   [Client workflow lifecycle](CLIENT-WORKFLOWS.md) to publish, protect and approve refs
   without replacing existing source/workflow tags.
4. Verify supported platforms through DeskForge before distributing new clients;
   review the [browser protocol](#updating-the-browser-protocol) when the supported
   native release changes.

## Updating DeskForge's shared library

The server's tracked copy is separate from the client's submodule; re-pin only when
the server needs a different revision, not merely for a client version change.

1. Fetch the target full SHA from the mirror.
2. Save `libs/hbb_common/UPSTREAM.md`; replace the tracked library with a clean copy of
   that SHA (no Git metadata) on a clean branch.
3. Re-evaluate recorded patches: keep one only if the source still needs it for an
   established DeskForge requirement; update the pin and patch record.
4. Keep the upstream public fixtures `tests/data/websocket-{cert,key}.pem` tracked; root
   ignore rules may require force-adding them.
5. Run shared-library and server checks in
   [CONTRIBUTING.md](../CONTRIBUTING.md#dev-commands); server tests do not run the
   library tests.

## Updating the browser protocol

The browser targets the current supported upstream RustDesk release; the
[protobuf provenance](../api/resources/web/js/protos/PROVENANCE.md) records its exact
release, source revisions and source identities for both schemas.

- Review both schemas together when the supported native release or browser
  transport/authentication/session protocol changes; do not retain obsolete schema
  revisions solely for the previous web client.
- Use complete, unmodified schemas from the same upstream release; adapt browser
  consumers without legacy aliases or selective field transplants.
- Verify wire changes against the native client and the independently pinned server
  schema; re-pin the server library only when the server actually requires it.
- Regenerate browser TypeScript codecs via the existing pipeline and run the protobuf,
  web client and affected integration checks; generation drift checks verify
  reproducibility, not upstream release currency.

Record deliberate protocol-update deferrals (reason, compatibility) in the
corresponding issue or PR. Do not track a moving upstream branch in production.

## Maintaining the build repository

Use the [Client workflow lifecycle](CLIENT-WORKFLOWS.md) as the single ref/release
procedure: source/asset identities, exact-SHA workflow review, effective tag
protection, preserving signed tag objects on import, DeskForge approval and
Windows/Linux validation.

The mirror covers the shared library, not the full external dependency inventory.
Reference directories `rdgen/`, `win-builder/` and `offline-kit/` were removed in #158
and remain in Git history at
[`1bab2d3`](https://github.com/bashrusakh/DeskForge/tree/1bab2d30a65f98fd561397157d93b42cdb1a895f),
with historical source pins and asset SHA-256 values in `offline-kit/versions.env`.

## Git-sourced dependencies (server build)

The server lockfile is the source of truth for this inventory; count git-sourced
packages from the repository root with `grep -c 'source = "git+' server/Cargo.lock`
(currently 2). Licenses come from pinned manifests; unresolved provenance is explicit.

| Package | Version | Rev | License | Fork delta | Consumers | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| [`confy`](https://github.com/rustdesk-org/confy) | 0.4.0-2 | `83db9ec19a2f97e9718aef69e4fc5611bb382479` | `MIT/X11 OR Apache-2.0` | [`store_path_perms` + temp-file/rename persistence](https://github.com/rustdesk-org/confy/blob/83db9ec19a2f97e9718aef69e4fc5611bb382479/src/lib.rs); missing files return I/O error | `libs/hbb_common/src/config.rs` (load/store/errors) | Keep fork; prove equivalent persistence/missing-file behavior |
| [`tokio-socks`](https://github.com/rustdesk-org/tokio-socks) | 0.5.2-3 | `bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127` | `MIT` | [SOCKS5 UDP/address conversions](https://github.com/rustdesk-org/tokio-socks/tree/bdb9aa3de5bac41602d0742b8ef6bbc6bfebd127/src): `Socks5UdpFramed`, `From<TargetAddr> for SocketAddr` | `libs/hbb_common/src/{proxy,tcp,udp,socket_client,lib}.rs`; `server/src/rendezvous_server.rs` (direct UDP: `FramedSocket`, `addr.into()`) | Keep fork; registry 0.5.3 lacks its UDP API/conversion |

Both are `git+` sources from `rustdesk-org` at these revs; `libs/hbb_common/Cargo.toml`
pins full `rev`s and both lockfiles record the same commits. Re-evaluate pins on re-pin;
never follow moving branches; the standalone client mirror is unchanged.

### Other dependency notes

- **`async-speed-limit`:** relay uses TiKV 0.4.2 crate with default features;
  lockfile records registry version/checksum.
- **`sysinfo`:** crates.io 0.40.5 (MIT, not Git-sourced; `default-features = false`,
  feature `system`), replaces the 0.29.10 fork's Linux `rlim_max` patch. Source has no
  `setrlimit` and reads `RLIMIT_NOFILE` only in the uncalled open-file-limit accessor;
  DeskForge callsites only refresh CPU/memory or OS metadata, never enumerating
  processes. MSRV 1.95; repo pins 1.100.1 (`rust-toolchain.toml`).
- **`machine-uid`:** crates.io 0.6.0 (MIT, not Git-sourced), replaces the
  `rustdesk-org` 0.3.0 fork. Upstream merged the fork's Windows WOW64 registry-view fix
  in [PR #4](https://github.com/Hanaasagi/machine-uid/pull/4) (0.4.0); macOS uses
  `gethostuuid(3)` not `ioreg` (upstream equality test). `get_uuid()`/key derivation
  unchanged; tests cover legacy and `FORMAT_V1` encrypted payloads.
- **`default_net`:** removed in #513. See [NOTICE](../NOTICE).
- **Keep direct `openssl`:** `server/Cargo.toml` sets `features = ["vendored"]`. Not
  Git-sourced or tabulated, but load-bearing: from `server/`,
  `cargo tree --locked -e features -i openssl` shows `vendored` only via direct `hbbs`
  dependency, while `native-tls` (`tokio-native-tls` ← `hbb_common`) enables only
  `openssl/default`. It is the sole vendored-unification source for `native-tls` musl
  builds; do not drop as unused.
- **`hbb_common` `client` feature (tracked copy only):**
  `libs/hbb_common/Cargo.toml` enables `client` by default, gating `websocket`, Linux
  `x11`/`users` re-exports and optional `tokio-tungstenite`/`tungstenite`.
  `server/Cargo.toml` uses `default-features = false` in `[dependencies]` and
  `[build-dependencies]`, so `x11`/`users` exit the server graph. See
  [`UPSTREAM.md`](../libs/hbb_common/UPSTREAM.md); not in the mirror.
- **`tokio-tungstenite`:** server uses registry `tokio-tungstenite` 0.30 and its
  re-exported `tungstenite` types. Tracked `hbb_common` optional client deps keep the
  `rustdesk-org/tokio-tungstenite` fork (0.29, rev
  `c241b11b03de4881faf1ecd2fe6e867c92f3013b`) for dynamic `set_config`;
  `libs/hbb_common/Cargo.lock` records it, but the server disables `client` and needs no
  fork. See [transport contract](ARCHITECTURE.md#rust-websocket-transport).
- **WebRTC patch:** standalone `libs/hbb_common/Cargo.lock` resolves
  `[patch.crates-io]` `webrtc`/`webrtc-util`/`webrtc-sctp` at rev
  `49c89bd8d30e6e62e4c1a96cee38fdc11f79ef63`; affects only standalone `hbb_common` builds
  (manifest comment), and `webrtc` is off for the server, so none enter the server
  inventory.
- **Inventory scope:** counts lockfile packages, not runtime call sites; use
  `cargo tree --locked` in `server/` to confirm the target/feature profile before
  claiming removal or runtime necessity.
