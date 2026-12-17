// Run with: node --test tests/protobuf-compat.test.mjs   (from admin-ui/, after npm ci)
//
// Golden-wire regression tests for the pinned RustDesk schema. Retain
// unchanged wire fixtures from earlier generator migrations, and assert
// current schema semantics, including explicit JS_STRING cursor ids.
//
// The generated TypeScript is bundled for Node into a temp directory with
// esbuild when available, otherwise with rolldown (both come from the Vite
// toolchain already in the tree); nothing is written to src.

import assert from 'node:assert/strict'
import { test } from 'node:test'
import { mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'

const outDir = mkdtempSync(join(tmpdir(), 'protobuf-compat-'))
const bundle = async (entry, outfile) => {
  const src = new URL(entry, import.meta.url).pathname
  const outfilePath = join(outDir, outfile)
  try {
    const esbuild = await import('esbuild')
    await esbuild.build({ entryPoints: [src], bundle: true, format: 'esm', outfile: outfilePath, logLevel: 'silent' })
  } catch {
    // Vite 8 (rolldown) no longer ships esbuild.
    const { rolldown } = await import('rolldown')
    const build = await rolldown({ input: src })
    await build.write({ file: outfilePath, format: 'esm' })
    await build.close()
  }
  return import(pathToFileURL(outfilePath).href)
}

const message = await bundle('../src/utils/webclient/message.ts', 'message.mjs')
const rendezvous = await bundle('../src/utils/webclient/rendezvous.ts', 'rendezvous.mjs')
const { BackNotification_BlockInputState: BIS, BackNotification_PrivacyModeState: PMS, OptionMessage_BoolOption: BoolOpt, ControlKey } = message
const { ConnType, NatType } = rendezvous

const bytes = (...xs) => new Uint8Array(xs)
const fromHex = (hex) => Buffer.from(hex, 'hex')
const toHex = (u8) => Buffer.from(u8).toString('hex')

// Normalize decoded objects (Uint8Array -> array, sorted keys, drop undefined)
// so deepEqual compares values, not prototypes/key order from createBase.
const norm = (v) => {
  if (v instanceof Uint8Array) return [...v]
  if (Array.isArray(v)) return v.map(norm)
  if (v && typeof v === 'object') {
    const o = {}
    for (const k of Object.keys(v).sort()) if (v[k] !== undefined) o[k] = norm(v[k])
    return o
  }
  return v
}

// [name, codec, wireHex, literalForFromPartial, byteExactReEncode]
const cases = [
  ['message-signed-id', 'Message', '1a060a04090807ff', { signed_id: { id: bytes(9, 8, 7, 255) } }, true],
  ['message-public-key', 'Message', '22090a0301020312020405', { public_key: { asymmetric_value: bytes(1, 2, 3), symmetric_value: bytes(4, 5) } }, true],
  ['message-test-delay-int64', 'Message', '2a0908fbe0f4bf87321001', { test_delay: { time: 1720000000123, from_client: true } }, true],
  ['message-empty-defaults', 'Message', '', {}, true],
  ['message-cursor-id-uint64', 'Message', '70cb89ec8ff723', { cursor_id: '1234567890123' }, true],
  ['message-cursor-data-uint64-sint', 'Message', '621508cae7a3a6df1c1005180e2020282032040a141e28', { cursor_data: { id: '987654321098', hotx: -3, hoty: 7, width: 32, height: 32, colors: bytes(10, 20, 30, 40) } }, true],
  ['message-cursor-position-sint', 'Message', '6a0608c70110f403', { cursor_position: { x: -100, y: 250 } }, true],
  ['message-key-event-chr-modifiers', 'Message', '7a0a0801100120614202011d', { key_event: { down: true, press: true, chr: 97, modifiers: [ControlKey.Alt, ControlKey.Shift] } }, true],
  // v1 wrote an empty packed `modifiers` field; v2 omits it. Decode-equal, not byte-exact.
  ['message-key-event-controlkey', 'Message', '7a0418044200', { key_event: { control_key: ControlKey.Control } }, false],
  ['message-key-event-unicode', 'Message', '7a062880ec074200', { key_event: { unicode: 0x1F600 } }, false],
  ['message-mouse-event', 'Message', '5209080110131828220104', { mouse_event: { mask: 1, x: -10, y: 20, modifiers: [ControlKey.Control] } }, true],
  ['message-misc-option', 'Message', '9a010c3a0a08021002200128023058', { misc: { option: { image_quality: 2, lock_after_session_end: BoolOpt.Yes, privacy_mode: BoolOpt.No, block_input: BoolOpt.Yes, custom_image_quality: 88 } } }, true],
  ['message-misc-back-privacy', 'Message', '9a01046a020804', { misc: { back_notification: { privacy_mode_state: PMS.PrvOnSucceeded } } }, true],
  ['message-misc-back-block', 'Message', '9a01046a021004', { misc: { back_notification: { block_input_state: BIS.BlkOffSucceeded } } }, true],
  ['message-misc-chat', 'Message', '9a010a22080a0668c3a96c6c6f', { misc: { chat_message: { text: 'héllo' } } }, true],
  ['message-misc-switch-display', 'Message', '9a010e2a0c08011009180c20800f28b808', { misc: { switch_display: { display: 1, x: -5, y: 6, width: 1920, height: 1080 } } }, true],
  ['message-misc-permission', 'Message', '9a0106320408041001', { misc: { permission_info: { permission: message.PermissionInfo_Permission.File, enabled: true } } }, true],
  ['message-misc-audio-format', 'Message', '9a010842060880f7021002', { misc: { audio_format: { sample_rate: 48000, channels: 2 } } }, true],
  ['message-misc-close-reason', 'Message', '9a01054a03627965', { misc: { close_reason: 'bye' } }, true],
  ['message-hash', 'Message', '4a150a0b7333637265742d73616c7412066368616c2d31', { hash: { salt: 's3cret-salt', challenge: 'chal-1' } }, true],
  ['message-login-request', 'Message', '3a2e0a05616c69636512030101012206706565722d612a08416c696365205043320208013a080a042f746d7010014801', { login_request: { username: 'alice', password: bytes(1, 1, 1), my_id: 'peer-a', my_name: 'Alice PC', option: { image_quality: 1 }, file_transfer: { dir: '/tmp', show_hidden: true }, video_ack_required: true } }, true],
  ['message-login-request-port-forward', 'Message', '3a180a03626f62120102420e0a093132372e302e302e3110bd1a', { login_request: { username: 'bob', password: bytes(2), port_forward: { host: '127.0.0.1', port: 3389 } } }, true],
  ['message-login-response-peerinfo', 'Message', '425712530a056361726f6c1205686f7374311a054c696e7578221b08ff1d18800f20b8082a0444502d3130013801420608800f10b80830013a05312e352e354a0408011001520208015a080a0608800f10b80862027b7d2001', { login_response: { peer_info: { username: 'carol', hostname: 'host1', platform: 'Linux', displays: [{ x: -1920, width: 1920, height: 1080, name: 'DP-1', online: true, cursor_embedded: true, original_resolution: { width: 1920, height: 1080 } }], sas_enabled: true, version: '1.5.5', features: { privacy_mode: true, terminal: true }, encoding: { h264: true }, resolutions: { resolutions: [{ width: 1920, height: 1080 }] }, platform_additions: '{}' }, trusted_device_v2_supported: true } }, true],
  ['message-video-frame-vp9', 'Message', '321332110a0f0a0401020304100118e7e7f4bf8732', { video_frame: { vp9s: { frames: [{ data: bytes(1, 2, 3, 4), key: true, pts: 1720000000999 }] } } }, true],
  ['message-video-frame-rgb', 'Message', '32043a020801', { video_frame: { rgb: { compress: true } } }, true],
  ['message-audio-frame', 'Message', '5a040a020909', { audio_frame: { data: bytes(9, 9) } }, true],
  ['message-clipboard', 'Message', '820106080112026869', { clipboard: { compress: true, content: bytes(104, 105) } }, true],
  ['message-file-response-digest', 'Message', '9201162a14080310011880e0f4bf87322094b4e4f4cb032801', { file_response: { digest: { id: 3, file_num: -1, file_size: 123456789012, last_modified: 1720000000000, is_upload: true } } }, true],
  ['message-file-action-read-dir', 'Message', '8a010e0a0c0a0a2f686f6d652f75736572', { file_action: { read_dir: { path: '/home/user', include_hidden: false } } }, true],
  ['message-cliprdr-format-list', 'Message', 'a2010c120a1208100d1a0474657874', { cliprdr: { format_list: { formats: [{ id: 13, format: 'text' }] } } }, true],
  ['idpk', 'IdPk', '0a08706565722d3132331204000102ff', { id: 'peer-123', pk: bytes(0, 1, 2, 255) }, true],
  ['option-message', 'OptionMessage', '1802', { image_quality: 0, show_remote_cursor: BoolOpt.Yes }, true],
  ['punch-hole-request-direct', 'PunchHoleRequest', '0a06706565722d3910021a036c696320012a03746f6b', { id: 'peer-9', nat_type: NatType.SYMMETRIC, licence_key: 'lic', conn_type: ConnType.FILE_TRANSFER, token: 'tok' }, true],
  ['rendezvous-punch-hole-request', 'RendezvousMessage', '42160a06706565722d3910021a036c696320012a03746f6b', { punch_hole_request: { id: 'peer-9', nat_type: NatType.SYMMETRIC, licence_key: 'lic', conn_type: ConnType.FILE_TRANSFER, token: 'tok' } }, true],
  ['rendezvous-punch-hole-response-enum', 'RendezvousMessage', '5a210a057f0000017e12030707071802220d72656c61792e6578616d706c6528013001', { punch_hole_response: { socket_addr: bytes(127, 0, 0, 1, 21118 & 255), pk: bytes(7, 7, 7), failure: rendezvous.PunchHoleResponse_Failure.OFFLINE, relay_server: 'relay.example', nat_type: NatType.ASYMMETRIC, is_local: true, other_failure: '' } }, true],
  ['rendezvous-request-relay-conntype', 'RendezvousMessage', '9201200a06706565722d311206757569642d311a020102220572656c6179280132016b', { request_relay: { id: 'peer-1', uuid: 'uuid-1', socket_addr: bytes(1, 2), relay_server: 'relay', secure: true, licence_key: 'k', conn_type: ConnType.DEFAULT_CONN, token: '' } }, true],
  ['rendezvous-relay-response', 'RendezvousMessage', '9a01170a0205061203752d321a0272322a01033a05312e352e35', { relay_response: { socket_addr: bytes(5, 6), uuid: 'u-2', relay_server: 'r2', pk: bytes(3), version: '1.5.5' } }, true],
  ['rendezvous-register-peer-response', 'RendezvousMessage', '3a021001', { register_peer_response: { request_pk: true } }, true],
  ['rendezvous-register-pk', 'RendezvousMessage', '7a190a06706565722d331201091a0208082208706565722d6f6c64', { register_pk: { id: 'peer-3', uuid: bytes(9), pk: bytes(8, 8), old_id: 'peer-old' } }, true],
  ['rendezvous-register-pk-response-enum', 'RendezvousMessage', '8201020803', { register_pk_response: { result: rendezvous.RegisterPkResponse_Result.ID_EXISTS } }, true],
  ['rendezvous-test-nat-response-config', 'RendezvousMessage', 'aa012a08fea4011224082a120f612e6578616d706c653a3231313136120f622e6578616d706c653a3231313136', { test_nat_response: { port: 21118, cu: { serial: 42, rendezvous_servers: ['a.example:21116', 'b.example:21116'] } } }, true],
  ['rendezvous-configure-update', 'RendezvousMessage', '720d08031209632e6578616d706c65', { configure_update: { serial: 3, rendezvous_servers: ['c.example'] } }, true],
  ['rendezvous-empty-defaults', 'RendezvousMessage', '', {}, true],
  ['rendezvous-software-update', 'RendezvousMessage', '8a01200a1e68747470733a2f2f6578616d706c652e696e76616c69642f757064617465', { software_update: { url: 'https://example.invalid/update' } }, true],
  ['rendezvous-peer-discovery', 'RendezvousMessage', 'b201250a066f6e6c696e65120561613a62621a01702201752a0168320757696e646f77733a027b7d', { peer_discovery: { cmd: 'online', mac: 'aa:bb', id: 'p', username: 'u', hostname: 'h', platform: 'Windows', misc: '{}' } }, true],
  // Unknown enum wire value 99: decode keeps the raw number (as v1 did).
  ['rendezvous-unknown-enum-conntype', 'RendezvousMessage', '42050a01782063', { punch_hole_request: { id: 'x', conn_type: 99 } }, true],
]

const codecs = {
  Message: message.Message,
  RendezvousMessage: rendezvous.RendezvousMessage,
  IdPk: rendezvous.IdPk,
  OptionMessage: message.OptionMessage,
  PunchHoleRequest: rendezvous.PunchHoleRequest,
}

test('current codecs preserve golden wire bytes and semantics', () => {
  for (const [name, kind, hex, literal, exact] of cases) {
    const Mod = codecs[kind]
    const decoded = Mod.decode(fromHex(hex))
    assert.deepEqual(norm(decoded), norm(Mod.fromPartial(literal)), `${name}: decode(wire bytes) mismatch`)
    const reEncoded = Mod.encode(decoded).finish()
    assert.deepEqual(norm(Mod.decode(reEncoded)), norm(decoded), `${name}: decode(re-encoded) mismatch`)
    if (exact) assert.equal(toHex(reEncoded), hex, `${name}: re-encoded bytes differ from fixture`)
    // Reverse direction: encoding the literal from scratch matches the fixture too.
    if (exact) assert.equal(toHex(Mod.encode(Mod.fromPartial(literal)).finish()), hex, `${name}: encode(fromPartial) mismatch`)
  }
})

test('unknown fields are skipped on decode (IdPk with fields 99/100)', () => {
  const withUnknown = fromHex('0a08706565722d3132331204000102ff9806b960a20603aabbcc')
  const decoded = rendezvous.IdPk.decode(withUnknown)
  assert.deepEqual(norm(decoded), norm(rendezvous.IdPk.fromPartial({ id: 'peer-123', pk: bytes(0, 1, 2, 255) })))
  // Re-encoding drops unknown fields, as v1 did.
  assert.deepEqual(norm(rendezvous.IdPk.decode(rendezvous.IdPk.encode(decoded).finish())), norm(decoded))
})

test('64-bit decode beyond MAX_SAFE_INTEGER throws (forceLong=number)', () => {
  // Message.test_delay.time (int64 field 1) = 2^63-1, captured from hand-built varint;
  // v1 threw "Value is larger than Number.MAX_SAFE_INTEGER" on this input.
  assert.throws(() => message.Message.decode(fromHex('2a0a08ffffffffffffffff7f')), /MAX_SAFE_INTEGER/)
})

test('unknown enum wire values stay raw; JSON helpers map to UNRECOGNIZED', () => {
  const decoded = rendezvous.RendezvousMessage.decode(fromHex('42050a01782063'))
  assert.equal(decoded.punch_hole_request.conn_type, 99)
  assert.equal(rendezvous.connTypeFromJSON(99), ConnType.UNRECOGNIZED)
  assert.equal(ConnType.UNRECOGNIZED, -1)
  assert.equal(rendezvous.connTypeToJSON(ConnType.UNRECOGNIZED), 'UNRECOGNIZED')
})

// Expected enum members are parsed from the vendored proto instead of being
// restated here, so this guard fails if either the proto or the generated code
// drifts. UNRECOGNIZED (-1) is a ts-proto sentinel, not a proto enum member.
const protoSource = readFileSync(new URL('../../api/resources/web/js/protos/message.proto', import.meta.url), 'utf8')
const protoEnumMembers = (enumName) => {
  const block = protoSource.match(new RegExp(`enum ${enumName} \\{([\\s\\S]*?)\\}`))
  assert.ok(block, `enum ${enumName} not found in message.proto`)
  return [...block[1].matchAll(/^\s*(\w+)\s*=\s*(\d+)\s*;/gm)].map(([, member, value]) => [member, Number(value)])
}
const generatedEnumMembers = (e) => Object.entries(e).filter(([name, value]) => typeof value === 'number' && name !== 'UNRECOGNIZED')

test('BackNotification enums match the vendored proto (names and numbers)', () => {
  for (const [enumName, generated, toJSON, fromJSON] of [
    ['BlockInputState', BIS, message.backNotification_BlockInputStateToJSON, message.backNotification_BlockInputStateFromJSON],
    ['PrivacyModeState', PMS, message.backNotification_PrivacyModeStateToJSON, message.backNotification_PrivacyModeStateFromJSON],
  ]) {
    const expected = protoEnumMembers(enumName)
    assert.ok(expected.length > 0, `${enumName}: no members parsed from message.proto`)
    assert.deepEqual(generatedEnumMembers(generated), expected, `${enumName}: generated members differ from message.proto`)
    for (const [member, value] of expected) {
      assert.equal(toJSON(value), member, `${enumName}.${member}: toJSON(${value})`)
      assert.equal(fromJSON(member), value, `${enumName}.${member}: fromJSON(name)`)
      assert.equal(fromJSON(value), value, `${enumName}.${member}: fromJSON(${value})`)
    }
    assert.equal(fromJSON('UNRECOGNIZED'), generated.UNRECOGNIZED)
    assert.equal(generated.UNRECOGNIZED, -1)
  }
})

test('toJSON/fromJSON use snake_case keys (protoJsonFormat=false)', () => {
  const opt = message.OptionMessage.fromPartial({ image_quality: 2, lock_after_session_end: BoolOpt.Yes })
  assert.deepEqual(Object.keys(message.OptionMessage.toJSON(opt)).sort(), ['image_quality', 'lock_after_session_end'])
  assert.equal(message.OptionMessage.fromJSON({ image_quality: 'Low', lock_after_session_end: 'Yes' }).lock_after_session_end, BoolOpt.Yes)
  // CamelCase JSON keys are NOT read (v1 behavior with snakeToCamel=false).
  assert.equal(message.OptionMessage.fromJSON({ imageQuality: 4 }).image_quality, 0)
  const msg = message.Message.fromPartial({ misc: { back_notification: { privacy_mode_state: PMS.PrvOnSucceeded } } })
  assert.deepEqual(message.Message.toJSON(msg), { misc: { back_notification: { privacy_mode_state: 'PrvOnSucceeded' } } })
  assert.equal(message.Message.fromJSON({ misc: { back_notification: { privacy_mode_state: 'PrvOnSucceeded' } } }).misc.back_notification.privacy_mode_state, PMS.PrvOnSucceeded)
  assert.deepEqual(rendezvous.IdPk.toJSON(rendezvous.IdPk.fromPartial({ id: 'x', pk: bytes(1, 2) })), { id: 'x', pk: 'AQI=' })
})

test('consumer-facing API shape is preserved', () => {
  // websock.ts usage: encode(fromPartial(json)).finish(), decode(bytes)
  const data = message.Message.encode(message.Message.fromPartial({ public_key: { asymmetric_value: bytes(1) } })).finish()
  assert.ok(data instanceof Uint8Array)
  assert.deepEqual(norm(message.Message.decode(data).public_key.asymmetric_value), [1])
  // connection.ts usage: IdPk.decode(signed bytes)
  const idpk = rendezvous.IdPk.decode(rendezvous.IdPk.encode(rendezvous.IdPk.fromPartial({ id: 'peer-1', pk: bytes(2) })).finish())
  assert.equal(idpk.id, 'peer-1')
  // common.ts usage: enum helper + UNRECOGNIZED compare
  assert.equal(message.controlKeyFromJSON('Shift'), ControlKey.Shift)
  assert.equal(message.controlKeyFromJSON('no-such-key'), ControlKey.UNRECOGNIZED)
})

// Independent wire fixtures derived from the pinned upstream field numbers.
test('WebRTC rendezvous fixtures decode and re-encode exactly', () => {
  const fixtures = [
    ['offer', '421f0a047065657210023205312e352e35620e7765627274633a2f2f6f66666572', { punch_hole_request: { id: 'peer', nat_type: NatType.SYMMETRIC, version: '1.5.5', webrtc_sdp_offer: 'webrtc://offer' } }],
    ['punch answer', '5a11620f7765627274633a2f2f616e73776572', { punch_hole_response: { webrtc_sdp_answer: 'webrtc://answer' } }],
    ['relay answer', '9a011e1204757569643a05312e352e35620f7765627274633a2f2f616e73776572', { relay_response: { uuid: 'uuid', version: '1.5.5', webrtc_sdp_answer: 'webrtc://answer' } }],
    ['ICE candidate', 'ea01120a0470656572120201021a02667022027b7d', { ice_candidate: { id: 'peer', socket_addr: bytes(1, 2), session_key: 'fp', candidate: '{}' } }],
    ['key exchange', 'ca010a0a02010210011a020304', { key_exchange: { keys: [bytes(1, 2)], version: 1, signed_params: bytes(3, 4) } }],
  ]
  for (const [name, wire, literal] of fixtures) {
    const decoded = rendezvous.RendezvousMessage.decode(fromHex(wire))
    assert.deepEqual(norm(decoded), norm(rendezvous.RendezvousMessage.fromPartial(literal)), name)
    assert.equal(toHex(rendezvous.RendezvousMessage.encode(decoded).finish()), wire, name)
  }
})

test('signed identity preserves the legacy fields and new fingerprint/version', () => {
  const wire = '0a0470656572120201021a0d7368612d3235362041413a42422001'
  const decoded = rendezvous.IdPk.decode(fromHex(wire))
  assert.deepEqual(norm(decoded), norm(rendezvous.IdPk.fromPartial({ id: 'peer', pk: bytes(1, 2), dtls_fingerprint: 'sha-256 AA:BB', kx_version: 1 })))
  assert.equal(toHex(rendezvous.IdPk.encode(decoded).finish()), wire)
})

test('peer key exchange version is additive and version zero preserves the legacy wire', () => {
  const legacy = { asymmetric_value: bytes(1, 2), symmetric_value: bytes(3, 4) }
  const oldWire = '0a02010212020304'
  assert.equal(message.PublicKey.decode(fromHex(oldWire)).kx_version, 0)
  assert.equal(toHex(message.PublicKey.encode(message.PublicKey.fromPartial({ ...legacy, kx_version: 0 })).finish()), oldWire)
  const newWire = oldWire + '1801'
  assert.deepEqual(norm(message.PublicKey.decode(fromHex(newWire))), norm(message.PublicKey.fromPartial({ ...legacy, kx_version: 1 })))
  assert.equal(toHex(message.PublicKey.encode(message.PublicKey.decode(fromHex(newWire))).finish()), newWire)
})

// Cursor handles are opaque uint64 identifiers, not JS numeric quantities.
test('current cursor ids are exact decimal strings over the full uint64 range', () => {
  for (const [wire, id] of [
    ['7000', '0'],
    ['708080808080808010', '9007199254740992'],
    ['70ffffffffffffffffff01', '18446744073709551615'],
  ]) {
    const decoded = message.Message.decode(fromHex(wire))
    assert.equal(decoded.cursor_id, id)
    assert.equal(toHex(message.Message.encode(decoded).finish()), wire)
  }
  const shape = message.CursorData.decode(fromHex('08ffffffffffffffffff01'))
  assert.equal(shape.id, '18446744073709551615')
  assert.equal(toHex(message.CursorData.encode(shape).finish()), '08ffffffffffffffffff01')
  assert.equal(message.PermissionInfo_Permission.PrivacyMode, 8)
})
