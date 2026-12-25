# Browser protobuf schema provenance

Both schemas are exact, unmodified upstream files from **RustDesk 1.5.5**.
They are the sole source for the browser TypeScript codecs, independent of
the server's tracked `libs/hbb_common` copy.

| File | Pinned upstream source | Git blob |
| --- | --- | --- |
| `message.proto` | [RustDesk `c8fcee54` / libs/base/protos/message.proto](https://github.com/rustdesk/rustdesk/blob/c8fcee54fa301850cbe22190e0c2dc38ba4f67bf/libs/base/protos/message.proto) | `5f920bc9a0f849eff226bc866dff6d93e69323f2` |
| `rendezvous.proto` | [hbb_common `4aa4ed26` / protos/rendezvous.proto](https://github.com/rustdesk/hbb_common/blob/4aa4ed26519b15ede45ca3fa5b955c687b4cd3ae/protos/rendezvous.proto), pinned by RustDesk 1.5.5 | `54ec24b5bcbcbbd41a0924e07277aab1acaf389f` |

## Wire review

Compared with the previous browser pin: no existing rendezvous field/enum
declaration is renumbered or retyped. The peer schema adds current message
and enum fields; `IdPk` lives in rendezvous upstream, so consumers import
it there. `PermissionInfo.Permission` value 8 is now `PrivacyMode`
rather than `Camera`; existing browser consumers handle keyboard,
clipboard and audio only. Both cursor identifier fields explicitly use
`jstype = JS_STRING`; preserve them as decimal strings through decoding,
session state and cache keys, without numeric conversion. Keep the existing
safe-number overflow policy for unannotated 64-bit fields.

No local schema forks, legacy aliases or shims. The original RustDesk 1.5.5
protocol is the baseline; existing WSS operation remains unchanged. Schema
availability does not imply implementation of new features. WebRTC signaling
and the browser direct transport are implemented and the direct attempt is
active by default when signaling is available; STUN is optional. Acceptance
evidence, live-peer limits and rollout status are tracked in
[WebRTC acceptance](../../../../../docs/WEBRTC-ACCEPTANCE.md).

## Regeneration

From `api/resources/web/js`:

```sh
bun install --frozen-lockfile --ignore-scripts
python3 ts_proto.py
```

Buf and ts-proto 2.25.0 are locked in `bun.lock`.
The generator writes one canonical pair:
`api/resources/web/js/src/{message,rendezvous}.ts`. The web client and
its golden-wire tests consume these files directly. Admin UI does not
implement the browser transport.

Options in `buf.gen.yaml`: flat oneof properties, snake_case fields and JSON
keys, safe numeric long handling with upstream JS type overrides. Do not edit
generated files by hand. CI checks generation drift and golden wire fixtures.

When advancing the pin, update both sources together, verify source blob
identity and protocol deltas, adapt affected consumers, regenerate the
browser codecs, and run regression tests. Historical pins and the earlier generator
migration are recorded in [the previous provenance](https://github.com/bashrusakh/DeskForge/blob/be77eea707a7b29b43b93ee8ec7c8952060ea434/api/resources/web/js/protos/PROVENANCE.md).
