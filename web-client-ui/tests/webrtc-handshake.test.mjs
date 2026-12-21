import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { createRequire } from 'node:module'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { rolldown } from 'rolldown'

const dir = mkdtempSync(join(tmpdir(), 'webrtc-handshake-'))
test.after(() => rmSync(dir, { recursive: true, force: true }))
const output = join(dir, 'handshake.mjs')
const bundle = await rolldown({ input: fileURLToPath(new URL('./webrtc-handshake-fixtures.mjs', import.meta.url)) })
try { await bundle.write({ file: output, format: 'esm' }) }
finally { await bundle.close() }
const { makeFixture, checkReply, createWebRtcKeyReply, WebRtcIdentityError, WebRtcTransportError } = await import(pathToFileURL(output).href)

const certificate = Uint8Array.of(1, 2, 3, 4).buffer
const fingerprint = 'sha-256 ' + createHash('sha256').update(new Uint8Array(certificate)).digest('hex').match(/../g).join(':').toUpperCase()
const f = await makeFixture(fingerprint)
const connected = () => ({ sctp: { transport: { state: 'connected', getRemoteCertificates: () => [certificate] } } })
const reply = (peer = connected(), key = f.serverKey, root = f.signedPeerKey, first = f.firstMessage, id = 'peer') =>
  createWebRtcKeyReply(peer, id, key, root, first)

test('verified identity yields the native version-zero key reply, decryptable by the device', async () => {
  const key = checkReply(await reply())
  const require = createRequire(new URL('../../api/resources/web/js/package.json', import.meta.url))
  const imported = await import(pathToFileURL(require.resolve('libsodium-wrappers')).href)
  const sodium = imported.default
  await sodium.ready
  const secret = new Uint8Array(await crypto.subtle.exportKey('pkcs8', f.box.privateKey)).slice(-32)
  assert.equal(sodium.crypto_box_open_easy(key.symmetric_value, new Uint8Array(24), key.asymmetric_value, secret).length, 32)
  checkReply(await reply(connected(), Buffer.from(f.serverKey).toString('base64')))
  checkReply(await reply(connected(), f.serverKey, f.signedPeerKey, await f.peerIdentity({ kx_version: 1 })))
})

test('missing, corrupt or wrong-server identity fails closed', async () => {
  const bad = f.signedPeerKey.slice()
  bad[0] ^= 1
  for (const root of [new Uint8Array(), bad, await f.rootIdentity({ id: 'other' }), await f.rootIdentity({ pk: new Uint8Array(31) })]) {
    await assert.rejects(reply(connected(), f.serverKey, root), WebRtcIdentityError)
  }
  await assert.rejects(reply(connected(), new Uint8Array(32)), WebRtcIdentityError)
  await assert.rejects(reply(connected(), 'invalid root key'), WebRtcIdentityError)
  await assert.rejects(reply(connected(), f.serverKey, f.signedPeerKey, f.firstMessage, 'other'), WebRtcIdentityError)
})

test('invalid signed device identity, message and fingerprint fail closed', async () => {
  const bad = f.firstMessage.slice()
  bad[5] ^= 1
  for (const first of [
    new Uint8Array(), Uint8Array.of(0xff), bad, Uint8Array.of(0x22, 0),
    await f.peerIdentity({ id: 'other' }),
    await f.peerIdentity({ pk: new Uint8Array(31) }),
    await f.peerIdentity({ pk: new Uint8Array(32) }),
    await f.peerIdentity({ dtls_fingerprint: '' }),
    await f.peerIdentity({ dtls_fingerprint: 'sha-1 ' + fingerprint.slice(8) }),
    await f.peerIdentity({ dtls_fingerprint: 'sha-256 ' + '00:'.repeat(31) + '00' }),
  ]) await assert.rejects(reply(connected(), f.serverKey, f.signedPeerKey, first), WebRtcIdentityError)
})

test('actual negotiated certificate and connected DTLS transport are required', async () => {
  const peer = connected()
  await assert.rejects(reply({ sctp: null }), WebRtcTransportError)
  await assert.rejects(reply({ sctp: { transport: { state: 'connecting' } } }), WebRtcTransportError)
  peer.sctp.transport.getRemoteCertificates = () => []
  await assert.rejects(reply(peer), WebRtcIdentityError)
  peer.sctp.transport.getRemoteCertificates = () => [Uint8Array.of(9).buffer, certificate]
  await assert.rejects(reply(peer), WebRtcIdentityError)
  const stale = connected()
  const pending = reply(stale)
  stale.sctp.transport.state = 'closed'
  await assert.rejects(pending, WebRtcIdentityError)
})
