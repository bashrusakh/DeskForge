# Browser protobuf schema provenance

This directory is the single source for the browser TypeScript protobuf
schema. It feeds both generated copies, which must stay byte-identical:

- `api/resources/web/js/src/{message,rendezvous}.ts`
- `admin-ui/src/utils/webclient/{message,rendezvous}.ts`

It is **not** the server schema. Do not confuse it with
`libs/hbb_common/protos/rendezvous.proto` (30 messages, used by the Rust
server build). The browser schema legitimately has fewer messages
(18 in `rendezvous.proto` here vs 30 upstream today) and must not be
"updated" from current RustDesk without a separate wire-compatibility
review.

## Source

Vendored from RustDesk at commit
`c269d1c831f0345a01fd738b9eed28bfb1295a48`:

- <https://raw.githubusercontent.com/rustdesk/rustdesk/c269d1c831f0345a01fd738b9eed28bfb1295a48/libs/hbb_common/protos/message.proto>
- <https://raw.githubusercontent.com/rustdesk/rustdesk/c269d1c831f0345a01fd738b9eed28bfb1295a48/libs/hbb_common/protos/rendezvous.proto>

Neither file imports anything. `rendezvous.proto` is vendored
byte-identical (modulo line endings). `message.proto` arrived with CRLF
line endings and is vendored with LF endings; content is otherwise
identical except for the two enum reconstructions below.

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
- Enums: all match except the two reconstructions below.

## Reconstruction (deliberate divergences from c269d1c)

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
