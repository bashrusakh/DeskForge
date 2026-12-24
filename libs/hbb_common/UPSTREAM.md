# Shared library pin and local changes

- Source: [bashrusakh/hbb_common](https://github.com/bashrusakh/hbb_common), mirror of
  [rustdesk/hbb_common](https://github.com/rustdesk/hbb_common).
- Tracked source pin: [fae47e024dd83cef6aaecde0aa7d11731df11649](https://github.com/bashrusakh/hbb_common/commit/fae47e024dd83cef6aaecde0aa7d11731df11649),
  recorded 2026-11-23.
- This is a tracked copy, not a submodule. Apply product patches here, not in the mirror.

## Local patch set

Keep a patch on re-pin only if the target source still has the condition it addresses
and the established product requirement still needs that change.

| File / symbol | Current local change and reason |
| --- | --- |
| `src/lib.rs`: `gen_version()` | Generate `$OUT_DIR/version.rs`, honor `SOURCE_DATE_EPOCH` and explicit non-reproducible debug mode; default date `unknown`; rebuild on env changes; retain three build-date tests. Required by `server/build.rs` and both server `include!` sites. |
| `src/config.rs` | Empty `RENDEZVOUS_SERVERS`, `LINK_DOCS_HOME` and `LINK_DOCS_X11_REQUIRED` to remove baked-in external endpoints. |
| `src/lib.rs`: `version_check_request()` | Empty the external update-check URL without changing the function contract. |
| `src/socket_client.rs`: `query_nip_io()`, `ipv4_to_ipv6()` | Remove external wildcard-DNS host; IPv4 fallback returns the existing no-IPv6 error / literal pass-through instead of external mapping. |
| `src/websocket.rs`: `test_check_ws` | Use an explicit fallback server in the test, restoring its config afterward; preserve the host-matching assertion under the empty rendezvous default. |
| Test config state (`src/config.rs`, `src/password_security.rs`, `src/config/permanent_password.rs`, `src/fingerprint.rs`, `src/lib.rs`, `src/websocket.rs`) | Serialize unit tests that mutate or observe test-injected config, option, and key-pair state with a poison-tolerant `#[cfg(test)]` lock; affected tests snapshot/restore config/config2 files and option globals, and test builds cache generated key pairs in memory without detached persistence. Read-only option readers with disjoint keys are not globally serialized. Production API, file format, and behavior are unchanged. |
| `src/socket_client.rs`: `test_nat64` | Test literal pass-through and deterministic no-IPv6 failure; no dependency on external DNS. |
| `Cargo.toml`, `Cargo.lock`, `.gitignore`, `src/lib.rs`, `src/config.rs`, `src/config/permanent_password.rs`, `src/password_security.rs`, `src/tcp.rs`, `src/stream.rs`, `src/websocket.rs`, `src/webrtc.rs` | Replace Sodiumoxide with maintained `libsodium-rs`; preserve Ed25519 key files, CryptoBox/SecretBox wire and password formats, and split-key derivation. Use checked constructors, propagate key-generation errors, reject malformed key exchanges, and retain legacy fixture tests. Keep the standalone Cargo lockfile for CI with WebRTC enabled. Do not format secret keys with `Debug`: the new binding exposes bytes. |
| `src/webrtc.rs`: `next()`, `close()` | Wake an in-flight detached read on terminal peer state, preserving transient disconnect handling; log close errors. Regression test injects a terminal state while the reader is pending; the original peer-close EOF/eviction test remains. See #279. |
| `Cargo.toml`, `src/lib.rs`, `src/stream.rs`, `src/socket_client.rs` | Default-on `client` feature profile: `client = ["dep:x11", "dep:users", "dep:tokio-tungstenite", "dep:tungstenite"]` (with `default = ["client"]`) makes the `websocket` module, the Linux `x11`/`users` re-exports in `src/lib.rs`, and the WebSocket branches in `src/stream.rs` / `src/socket_client.rs` conditional on `#[cfg(feature = "client")]`. The server consumes this tracked copy with `default-features = false` (`server/Cargo.toml`), so `x11`/`users` leave the server graph entirely while the default profile (used by client consumers) is unchanged. |
| `Cargo.toml`, `Cargo.lock` | Explicit full-revision pins for the two remaining shared Git dependencies used in the server lockfile; preserve resolved commits. `sysinfo` uses crates.io 0.40.5 with `default-features = false` and only the `system` feature instead of the former Git fork. Re-evaluate on re-pin and reconcile both lockfiles. See [server dependency inventory](../../docs/FORKS-AND-PINS.md#git-sourced-dependencies-server-build). |
| `Cargo.toml`, `Cargo.lock`, `src/fingerprint.rs` | Remove the `default_net` Git dependency (#513): fingerprint `addr` now comes only from `mac_address`, preserving colon-stripping and `{:0<16}` padding. |
| `src/tcp.rs`: `FramedStream::set_max_packet_length` | Expose the existing `BytesCodec` frame cap on `FramedStream` so server listeners can refuse an oversized frame on its header before buffering the payload. Covered by a loopback TCP test at and one byte over the cap. |
| `src/tcp.rs`: `DynTcpStream` | Delegate both vectored-write capability and operation to the wrapped transport. Preserve scalar fallback and the transport's timeout behavior. |
| `src/bytes_codec.rs`: `BytesCodec` | Share the authoritative wire-length prefix encoder with HBBR's gather-write path; use a bulk slice copy when the ordinary contiguous encoder is required. |
| Library formatting | Keep rustfmt output required by CI; no semantic change. |

Do not reintroduce removed endpoint constants or empty the helper-URL map merely
to remove its entries: the relevant URLs are already empty. The WebRTC STUN list
is feature-gated and outside the current server build; re-evaluate it if that
feature is enabled.

Re-pin and test procedure: [Maintaining the forks](../../docs/FORKS-AND-PINS.md#updating-deskforges-shared-library).
The detailed previous patch decisions and origin commits are preserved in
[Git history](https://github.com/bashrusakh/DeskForge/blob/22990a2d8b783cb523d583a81f89e1d994cc3324/libs/hbb_common/UPSTREAM.md).
