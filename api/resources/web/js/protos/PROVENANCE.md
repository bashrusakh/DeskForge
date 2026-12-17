# Browser protobuf schema provenance

This directory is the single source for the browser TypeScript protobuf
schema. It feeds both generated copies, which must stay byte-identical:

- `api/resources/web/js/src/{message,rendezvous}.ts`
- `admin-ui/src/utils/webclient/{message,rendezvous}.ts`

> **SUPERSEDED for `message.proto` (2026-12-15):** the `c269d1c` source
> pin below and the "do not update" guidance are historical. `message.proto`
> was re-vendored from RustDesk `6e556f7e1751a3a709cd5cca0df7268ba3cb1c48`;
> see
> [Update 2026-12-15](#update-2026-12-15-messageproto-re-vendored-for-the-modern-client-stack).
> **SUPERSEDED for rendezvous and IdPk (2026-12-17):** see the
> [WebRTC schema update](#update-2026-12-17-webrtc-schema). Earlier source
> and byte-identity statements are historical.

It is **not** the server schema. Do not confuse it with
`libs/hbb_common/protos/rendezvous.proto` (30 messages, used by the Rust
server build). The browser schema is independently vendored and must not be updated
from RustDesk without a separate wire-compatibility review.

## Source

Vendored from RustDesk at commit
`c269d1c831f0345a01fd738b9eed28bfb1295a48`:

- <https://raw.githubusercontent.com/rustdesk/rustdesk/c269d1c831f0345a01fd738b9eed28bfb1295a48/libs/hbb_common/protos/message.proto>
- <https://raw.githubusercontent.com/rustdesk/rustdesk/c269d1c831f0345a01fd738b9eed28bfb1295a48/libs/hbb_common/protos/rendezvous.proto>

Neither file imports anything. `rendezvous.proto` is vendored
byte-identical (modulo line endings). `message.proto` was re-vendored on
2026-12-15 (see the Update section) and is now byte-identical to upstream
at that commit (sha256 verified); the earlier CRLF-to-LF note and the two
enum reconstructions described below are superseded.

## Audit against the previous generated TypeScript

Before regenerating (base `1bd26ce`), every message, field number and
field type, and every enum name and number, was compared field-by-field
between these `.proto` files and the previously committed generated
TypeScript (`6073` + `2025` lines, ts-proto v1 / protobufjs output).

Result:

- Messages: 57 (`message.proto`) + 18 (`rendezvous.proto`) — all match.
- Fields: 217 + 80 = 297 — all names, numbers and types match. The two
  repeated packed `ControlKey` fields (`KeyEvent.modifiers = 8`,
  `MouseEvent.modifiers = 4`) were additionally checked by hand against
  the packed-decode cases in the old generated code.
- Enums: all match except the two reconstructions below (superseded by
  the 2026-12-15 re-vendor; see Update).

## Reconstruction (deliberate divergences from c269d1c) — SUPERSEDED

> **Superseded by the 2026-12-15 re-vendor (see Update).** The
> reconstructions below no longer exist in the schema; they are kept as
> history. The generated enums now use upstream semantics:
> `BlockInputState` 0 is `BlkStateUnknown` (was `X_Placeholder`) and the
> old value 1 (`X_StateUnknown`) is removed; `PrivacyModeState` 0 is
> `PrvStateUnknown` (was `Placeholder`) and the old value 1
> (`StateUnknown`) is removed. Wire numbers 2-11 are unchanged.

The existing TypeScript semantics are the wire contract for the web
client, so the vendored schema preserves them rather than the c269d1c
numbers/names for these two enums. Numbers 1..n already agreed; only
the zero placeholder and, for `BlockInputState`, the `X_` prefix differ.

`BackNotification.BlockInputState` (TS: `BackNotification_BlockInputState`):

| name | c269d1c | vendored / existing TS |
| --- | --- | --- |
| `X_Placeholder` | — | 0 |
| `X_StateUnknown` | `StateUnknown = 1` | 1 |
| `X_OnSucceeded` | `OnSucceeded = 2` | 2 |
| `X_OnFailed` | `OnFailed = 3` | 3 |
| `X_OffSucceeded` | `OffSucceeded = 4` | 4 |
| `X_OffFailed` | `OffFailed = 5` | 5 |

`BackNotification.PrivacyModeState` (TS: `BackNotification_PrivacyModeState`):

| name | c269d1c | vendored / existing TS |
| --- | --- | --- |
| `Placeholder` | — | 0 |
| `StateUnknown` … `OffUnknown` | 1 … 11 | 1 … 11 (unchanged) |

Basis: the previously committed generated TypeScript (the behavior the
Dart web client and admin UI already speak on the wire). A proto3 enum
also needs a zero value, which the placeholders provide without
shifting any existing wire number.

## Generation

Generator: ts-proto 2.25.0 (locked only in `api/resources/web/js`'s npm and yarn lockfiles) via Buf
(`@bufbuild/buf`, devDependency of `api/resources/web/js`), using the
locally installed `protoc-gen-ts_proto` plugin — no remote BSR plugin.

Options (`buf.gen.yaml`):

- `snakeToCamel=false` — TS fields stay snake_case.
- `protoJsonFormat=false` — `toJSON`/`fromJSON` keys stay snake_case,
  matching v1 output. (ts-proto 2.25 defaults this to `true`, which
  would silently emit camelCase JSON keys while TS fields stay snake;
  verified empirically in the generated code and by
  `admin-ui/tests/protobuf-compat.test.mjs`.)
- `oneof=properties` — flat oneof properties, no discriminated unions.
- `forceLong=number` — 64-bit fields are JS `number`s; decoding a value
  larger than `Number.MAX_SAFE_INTEGER` throws, as before. Note:
  ts-proto v2 also throws below `Number.MIN_SAFE_INTEGER`, where v1
  silently rounded; no wire numbers or positive-range behavior change.

Regenerate (from `api/resources/web/js`, after `npm ci` or `yarn install`):

```bash
python3 ts_proto.py
# or: npm run proto:generate
```

The script fails non-zero if Buf/the plugin is missing or generation
fails, writes both TypeScript trees from one generation run, and fails
if the two copies are not byte-identical afterwards. Generated files
are never hand-edited.

## Runtime note

ts-proto v2 generates code against `@bufbuild/protobuf` (`BinaryReader`/
`BinaryWriter` from `@bufbuild/protobuf/wire`) instead of
`protobufjs`/`long`. Both packages declare `@bufbuild/protobuf` as a
direct runtime dependency. `encode(...).finish()`, `decode(Uint8Array)`,
`create`/`fromPartial`/`fromJSON`, `DeepPartial`, and enum
`*FromJSON`/`*ToJSON` helpers (including `UNRECOGNIZED = -1`) are
preserved. Decoding an unknown enum wire value still yields the raw
number (e.g. `99`); only the JSON helpers map unknown names to
`UNRECOGNIZED`.

JSON-helper delta: `toJSON` is not behavior-identical. ts-proto v2
omits proto3 default-valued fields (empty string/bytes, `0`, `false`,
empty repeated/map fields) from its object output, while v1 emitted
every field. Binary `encode`/`decode` are unaffected, and no in-repo
caller uses `toJSON` (the generated code only calls its own
per-message helpers), so this changes the shape of JSON produced for
external consumers, not the wire format.

## Update 2026-12-15: message.proto re-vendored for the modern client stack

`message.proto` was replaced with the file from RustDesk
`6e556f7e1751a3a709cd5cca0df7268ba3cb1c48` (hbb_common, as pinned by
rustdesk tag 1.4.0; sha256 `5541a2ab0553617da9ff72152dd57bc39ea5d01e5b0e5b64de25c0e279286c19`).
Reason: the previous schema lacked fields the DeskForge web client now
uses (`OptionMessage.supported_decoding`, `SwitchDisplay.cursor_embedded`,
multi-codec `VideoFrame` carriers h264s/h265s/vp8s/av1s, `SupportedDecoding`).

Wire-compatibility audit of the change (vs the previously vendored file):
- additions only for new message/field numbers; no existing field was
  renumbered (e.g. `VideoFrame.vp9s` stays field 6, `AudioFrame` fields keep
  their tags);
- renames with identical tags: `VP9`/`VP9s` -> `EncodedVideoFrame(s)`;
- removed fields (`AudioFrame.timestamp`, `VideoFrame.timestamp`,
  `Cliprdr*.conn_id`, `PeerInfo.conn_id`) were unused by this client; peers
  that still send them are decoded with those fields skipped as unknown;
- enum values: `BlockInputState` 0 renamed (`X_Placeholder` ->
  `BlkStateUnknown`) and 1 removed (`X_StateUnknown`);
  `PrivacyModeState` 0 renamed (`Placeholder` -> `PrvStateUnknown`) and 1
  removed (`StateUnknown`); wire numbers 2-11 unchanged.

Both generated copies (`api/resources/web/js/src` and
`admin-ui/src/utils/webclient`) were regenerated with the repository's
ts-proto v2 pipeline (`python3 ts_proto.py`) and are byte-identical.

## Update 2026-12-17: WebRTC schema

For #464, use [hbb_common `4aa4ed26519b15ede45ca3fa5b955c687b4cd3ae`](https://github.com/rustdesk/hbb_common/blob/4aa4ed26519b15ede45ca3fa5b955c687b4cd3ae/protos/rendezvous.proto), the revision pinned by RustDesk 1.5.5. Compared all 98 existing rendezvous field/enum declarations by enclosing type, oneof, tag, type and name; no existing declaration changed. The new fields and enum members are additive.

The upstream `IdPk` definition is retained in browser `message.proto` rather than duplicated in `rendezvous.proto`: both browser files declare package `hbb`, and existing callers import `message.IdPk`. Its existing fields 1/2 are unchanged; `dtls_fingerprint = 3` and `kx_version = 4` are copied verbatim from the pinned upstream definition. Apart from this placement, the rendezvous schema is the pinned upstream file. The peer message schema moved to [RustDesk 1.5.5 `libs/base/protos/message.proto`](https://github.com/rustdesk/rustdesk/blob/1.5.5/libs/base/protos/message.proto) (Git blob `5f920bc9a0f849eff226bc866dff6d93e69323f2`). Copy `PublicKey` verbatim from that source: legacy bytes fields 1/2 remain unchanged; `kx_version = 3` is additive. Other `message.proto` definitions remain unchanged; a general session-schema re-vendor is outside this change. WebRTC uses key exchange version zero (absent/default on the wire); WSS behavior is unchanged.

Generated code must be produced by `python3 ts_proto.py` and both copies must match. Legacy golden fixtures are retained; new fixtures cover SDP offer/answer, ICE, signed identity and rendezvous key exchange. No runtime WebRTC activation is included.
