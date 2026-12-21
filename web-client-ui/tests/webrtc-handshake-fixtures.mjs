// Shared by the Node contract tests and the real Chromium peer check.
import { createWebRtcKeyReply, WebRtcIdentityError, WebRtcTransportError } from '../../api/resources/web/js/src/webrtc-handshake.ts'
import { IdPk } from '../../api/resources/web/js/src/rendezvous.ts'
import { Message } from '../../api/resources/web/js/src/message.ts'
import { WebRtcSession } from '../../api/resources/web/js/src/webrtc-session.ts'

export { createWebRtcKeyReply, WebRtcIdentityError, WebRtcTransportError, WebRtcSession, Message }

const bytes = value => new Uint8Array(value)
const assert = (ok, message) => { if (!ok) throw Error(message) }
const signed = async (key, payload) => {
  const signature = bytes(await crypto.subtle.sign('Ed25519', key, payload))
  const result = new Uint8Array(signature.length + payload.length)
  result.set(signature)
  result.set(payload, signature.length)
  return result
}
const rawPublic = async pair => bytes(await crypto.subtle.exportKey('raw', pair.publicKey))

export async function makeFixture(fingerprint) {
  const root = await crypto.subtle.generateKey('Ed25519', true, ['sign', 'verify'])
  const device = await crypto.subtle.generateKey('Ed25519', true, ['sign', 'verify'])
  const box = await crypto.subtle.generateKey('X25519', true, ['deriveBits'])
  const serverKey = await rawPublic(root), deviceKey = await rawPublic(device), boxKey = await rawPublic(box)
  const rootIdentity = async (fields = {}) => signed(root.privateKey,
    IdPk.encode(IdPk.fromPartial({ id: 'peer', pk: deviceKey, ...fields })).finish())
  const peerIdentity = async (fields = {}) => Message.encode(Message.fromPartial({
    signed_id: { id: await signed(device.privateKey, IdPk.encode(IdPk.fromPartial({
      id: 'peer', pk: boxKey, dtls_fingerprint: fingerprint, kx_version: 0, ...fields,
    })).finish()) },
  })).finish()
  return { serverKey, rootIdentity, peerIdentity,
    signedPeerKey: await rootIdentity(), firstMessage: await peerIdentity(), box }
}

export function checkReply(reply) {
  const key = Message.decode(reply).public_key
  assert(key?.asymmetric_value.length === 32 && key.symmetric_value.length === 48 &&
    key.kx_version === 0, 'invalid native PublicKey reply')
  return key
}

export async function checkBrowserHandshake(peer, fingerprint) {
  const f = await makeFixture(fingerprint)
  checkReply(await createWebRtcKeyReply(peer, 'peer', f.serverKey, f.signedPeerKey, f.firstMessage))
  const wrong = await f.peerIdentity({ dtls_fingerprint: 'sha-256 ' + '00:'.repeat(31) + '00' })
  try {
    await createWebRtcKeyReply(peer, 'peer', f.serverKey, f.signedPeerKey, wrong)
  } catch (error) {
    assert(error instanceof WebRtcIdentityError && error.message.includes('fingerprint'), 'wrong rejection classification')
    return
  }
  throw Error('mismatched certificate accepted')
}

export async function checkBrowserSession(peer, channel, remote, fingerprint) {
  const f = await makeFixture(fingerprint)
  const session = new WebRtcSession(peer, channel)
  const receive = () => new Promise(resolve => remote.addEventListener('message', event => {
    const bytes = new Uint8Array(event.data)
    assert(bytes[0] === 0, 'expected single final fragment')
    resolve(bytes.subarray(1))
  }, {once: true}))
  const send = bytes => {
    const frame = new Uint8Array(bytes.length + 1)
    frame.set(bytes, 1)
    remote.send(frame)
  }
  try {
    const response = receive()
    const start = performance.now()
    const ready = session.authenticate('peer', f.serverKey, f.signedPeerKey, () => true)
    send(f.firstMessage)
    await ready
    checkReply(await response)
    const handshakeMs = performance.now() - start
    const read = session.next()
    send(Message.encode(Message.fromPartial({misc: {chat_message: {text: 'from host'}}})).finish())
    assert((await read).misc.chat_message.text === 'from host', 'authenticated inbound message')
    const outbound = receive()
    session.sendMessage({misc: {chat_message: {text: 'from browser'}}})
    assert(Message.decode(await outbound).misc.chat_message.text === 'from browser', 'authenticated outbound message')
    return handshakeMs
  } finally { session.close() }
}
