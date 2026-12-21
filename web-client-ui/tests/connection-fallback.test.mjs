import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { inspect } from 'node:util'
import { rolldown } from 'rolldown'
import { makeFixture } from './webrtc-handshake-fixtures.mjs'
import * as rendezvous from '../../api/resources/web/js/src/rendezvous.ts'
import * as message from '../../api/resources/web/js/src/message.ts'
import { encodeWebRtcEndpoint } from '../../api/resources/web/js/src/webrtc.ts'
import { DIRECT_ATTEMPT_DEADLINE_MS, encodeCandidate } from '../../api/resources/web/js/src/webrtc-connect.ts'

const dir = mkdtempSync(join(tmpdir(), 'connection-fallback-'))
const outfile = join(dir, 'connection.mjs')
const bundle = await rolldown({ input: fileURLToPath(new URL('../../api/resources/web/js/src/connection.ts', import.meta.url)) })
try { await bundle.write({ file: outfile, format: 'esm' }) }
finally { await bundle.close() }
globalThis.localStorage = { getItem: () => null, setItem() {} }
globalThis.location = { protocol: 'https:', hostname: 'example.test', host: 'example.test' }
globalThis.window = { ArrayBuffer }
const { default: Connection } = await import(pathToFileURL(outfile).href)
test.after(() => rmSync(dir, { recursive: true, force: true }))

const flush = async (rounds = 20) => {
  for (let i = 0; i < rounds; i++) await new Promise(resolve => setImmediate(resolve))
}
async function waitFor(predicate, label = 'condition') {
  for (let i = 0; i < 500; i++) {
    if (predicate()) return
    await new Promise(resolve => setImmediate(resolve))
  }
  throw Error('timed out waiting for ' + label)
}

// Track mock timer handles so a test can assert that nothing survives close().
function trackTimers(t) {
  const originalSet = globalThis.setTimeout
  const originalClear = globalThis.clearTimeout
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const mockSet = globalThis.setTimeout
  const mockClear = globalThis.clearTimeout
  const pending = new Set()
  globalThis.setTimeout = (callback, delay, ...args) => {
    const handle = mockSet(() => {
      pending.delete(handle)
      callback()
    }, delay, ...args)
    pending.add(handle)
    return handle
  }
  globalThis.clearTimeout = handle => {
    pending.delete(handle)
    mockClear(handle)
  }
  t.after(() => {
    globalThis.setTimeout = originalSet
    globalThis.clearTimeout = originalClear
  })
  return pending
}

class FakeWebSocket {
  static CONNECTING = 0
  static OPEN = 1
  static CLOSING = 2
  static CLOSED = 3
  static instances = []
  constructor(uri) {
    this.uri = uri
    this.readyState = FakeWebSocket.CONNECTING
    this.sent = []
    this.closeCount = 0
    FakeWebSocket.instances.push(this)
  }
  send(data) { this.sent.push(new Uint8Array(data)) }
  close() {
    this.closeCount++
    this.readyState = FakeWebSocket.CLOSED
  }
  get closed() { return this.readyState === FakeWebSocket.CLOSED }
  open() {
    this.readyState = FakeWebSocket.OPEN
    this.onopen?.({})
  }
  deliver(bytes) {
    const data = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength)
    this.onmessage?.({ data })
  }
  deliverRendezvous(value) {
    this.deliver(rendezvous.RendezvousMessage.encode(rendezvous.RendezvousMessage.fromPartial(value)).finish())
  }
  deliverMessage(value) {
    this.deliver(message.Message.encode(message.Message.fromPartial(value)).finish())
  }
}
globalThis.WebSocket = FakeWebSocket

class FakeChannel extends EventTarget {
  readyState = 'open'
  bufferedAmount = 0
  binaryType = 'blob'
  bufferedAmountLowThreshold = 0
  sent = []
  listening = 0
  addEventListener(type, ...rest) {
    if (type === 'message') this.listening++
    super.addEventListener(type, ...rest)
  }
  send(bytes) { this.sent.push(new Uint8Array(bytes)) }
  deliver(bytes) {
    const frame = new Uint8Array(bytes.length + 1)
    frame.set(bytes, 1)
    this.dispatchEvent(new MessageEvent('message', { data: frame.buffer }))
  }
}

function directStats({ local = 'host', remote = 'srflx' } = {}) {
  return new Map([
    ['transport', { type: 'transport', selectedCandidatePairId: 'pair' }],
    ['pair', { type: 'candidate-pair', localCandidateId: 'local', remoteCandidateId: 'remote' }],
    ['local', { type: 'local-candidate', candidateType: local }],
    ['remote', { type: 'remote-candidate', candidateType: remote }],
  ])
}

let certificate
class FakePeer extends EventTarget {
  static instances = []
  constructor(configuration = {}) {
    super()
    this.configuration = configuration
    this.connectionState = 'new'
    this.iceConnectionState = 'new'
    this.localDescription = null
    this.remoteDescription = null
    this.addedCandidates = []
    this.closes = 0
    this.channel = new FakeChannel()
    this.stats = directStats()
    this.sctp = { maxMessageSize: 65536, transport: { state: 'connected', getRemoteCertificates: () => [certificate] } }
    FakePeer.instances.push(this)
  }
  createDataChannel(label, options) { this.label = label; this.options = options; return this.channel }
  async createOffer() {
    return { type: 'offer', sdp: 'v=0\r\na=fingerprint:sha-256 11:22\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n' }
  }
  async setLocalDescription(description) { this.localDescription = description }
  getConfiguration() { return this.configuration }
  async setRemoteDescription(description) { this.remoteDescription = description }
  async addIceCandidate(candidate) { this.addedCandidates.push(candidate) }
  async getStats() { return this.stats }
  connect() {
    this.connectionState = 'connected'
    this.iceConnectionState = 'connected'
    this.dispatchEvent(new Event('connectionstatechange'))
  }
  close() {
    if (this.connectionState === 'closed') return
    this.closes++
    this.connectionState = 'closed'
    this.iceConnectionState = 'closed'
    this.dispatchEvent(new Event('connectionstatechange'))
  }
  emitCandidate(candidate) { this.dispatchEvent(Object.assign(new Event('icecandidate'), { candidate })) }
}
globalThis.RTCPeerConnection = FakePeer

function setup(t) {
  FakeWebSocket.instances = []
  FakePeer.instances = []
  const events = []
  const c = new Connection({ emit: event => events.push(event), msgbox: (...args) => events.push(args) })
  c._options = {}
  c.loadVideoDecoder = () => {}
  return { c, events }
}

const certificateBytes = Uint8Array.of(1, 2, 3, 4)
certificate = certificateBytes.buffer
const fingerprint = 'sha-256 ' + createHash('sha256').update(certificateBytes).digest('hex').match(/../g).join(':')
const answer = encodeWebRtcEndpoint({ type: 'answer', sdp: 'v=0\r\ns=answer\r\n' }, 'all')

async function fixture(t) {
  const f = await makeFixture(fingerprint)
  const rootKey = Buffer.from(f.serverKey).toString('base64')
  const previous = globalThis.localStorage.getItem
  globalThis.localStorage.getItem = name => (name === 'key' ? rootKey : null)
  t.after(() => { globalThis.localStorage.getItem = previous })
  return f
}

// Start a connection and drive the rendezvous socket to the first response.
async function rendezvousStart(t, f, response) {
  const { c, events } = setup(t)
  const done = c.start('peer')
  await waitFor(() => FakeWebSocket.instances.length === 1, 'rendezvous socket')
  const raw = FakeWebSocket.instances[0]
  raw.open()
  await flush()
  const request = rendezvous.RendezvousMessage.decode(raw.sent[0]).punch_hole_request
  raw.deliverRendezvous(response)
  await flush()
  return { c, events, done, raw, request }
}

// Start a connection and stop while the rendezvous response is pending.
async function rendezvousPending(t) {
  const { c, events } = setup(t)
  const done = c.start('peer')
  await waitFor(() => FakeWebSocket.instances.length === 1, 'rendezvous socket')
  const raw = FakeWebSocket.instances[0]
  raw.open()
  await flush()
  const peer = FakePeer.instances[0]
  assert.ok(peer, 'offer peer created')
  return { c, events, done, raw, peer }
}

// How often one encoded candidate appears on the rendezvous socket.
const sentCandidates = (raw, json) => raw.sent
  .map(bytes => rendezvous.RendezvousMessage.decode(bytes).ice_candidate)
  .filter(ice => ice?.candidate === json).length

const relayResponse = f => ({
  relay_response: {
    uuid: 'relay', relay_server: 'relay.test', version: '1.5.5',
    pk: f.signedPeerKey, webrtc_sdp_answer: answer,
  },
})

// A punch-only answer: no relay leg is offered alongside the direct attempt.
const punchResponse = f => ({
  punch_hole_response: { webrtc_sdp_answer: answer, pk: f.signedPeerKey },
})

test('a verified direct attempt wins the race over a ready relay', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, relayResponse(f))
  assert.ok(raw.sent.length >= 1)
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  assert.ok(relayRaw, 'relay socket created for the race')
  peer.connect()
  relayRaw.open()
  await flush()
  // The relay finishes its legacy key exchange first, then direct verifies.
  relayRaw.deliver(f.firstMessage)
  await flush()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: true } })
  assert.equal(relayRaw.closed, true, 'losing relay socket is closed')
  c.close()
  await done
})

test('a relay ready first wins after the window and retires the direct attempt', async t => {
  const pending = trackTimers(t)
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, relayResponse(f))
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  relayRaw.open()
  await flush()
  relayRaw.deliver(f.firstMessage)
  await flush()
  assert.equal(events.some(event => event.name === 'connection_ready'), false)
  t.mock.timers.tick(2500)
  await flush()
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: false } })
  assert.ok(peer.closes >= 1, 'direct peer closed')
  assert.equal(raw.closed, true, 'rendezvous signaling socket closed')
  c.close()
  await done
  assert.equal(pending.size, 0, 'no timer survives the race')
})

test('a direct identity failure is terminal: no relay session, error reported, both legs closed', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, relayResponse(f))
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  peer.connect()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(await f.peerIdentity({ id: 'other' }))
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /identity/i)
  assert.equal(events.some(event => event.name === 'connection_ready'), false)
  assert.ok(peer.closes >= 1, 'direct peer closed')
  assert.equal(relayRaw.closed, true, 'relay socket closed')
  assert.equal(raw.closed, true, 'rendezvous signaling socket closed')
  await done
})

test('a direct network failure falls back to the relay session', async t => {
  const f = await fixture(t)
  const { c, events, done } = await rendezvousStart(t, f, relayResponse(f))
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  peer.stats = directStats({ local: 'relay', remote: 'relay' })
  peer.connect()
  relayRaw.open()
  await flush()
  relayRaw.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: false } })
  assert.ok(peer.closes >= 1, 'failed direct peer closed')
  c.close()
  await done
})

test('close() during the race releases both legs, both sockets, the peer and its timers', async t => {
  const pending = trackTimers(t)
  const f = await fixture(t)
  const { c, done, raw } = await rendezvousStart(t, f, relayResponse(f))
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  assert.ok(relayRaw)
  c.close()
  await flush()
  assert.equal(raw.closed, true, 'rendezvous socket closed')
  assert.equal(relayRaw.closed, true, 'relay socket closed')
  assert.ok(peer.closes >= 1, 'peer closed')
  assert.equal(pending.size, 0, 'no timer survives close()')
  await done
})

test('without a WebRTC answer the legacy relay path is unchanged', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, {
    relay_response: { uuid: 'relay', relay_server: 'relay.test', version: '1.5.5', pk: f.signedPeerKey },
  })
  assert.equal(raw.closed, true, 'rendezvous socket closed before relay connect')
  await waitFor(() => FakeWebSocket.instances.length === 2, 'relay socket')
  const relayRaw = FakeWebSocket.instances[1]
  relayRaw.open()
  await flush()
  const request = rendezvous.RendezvousMessage.decode(relayRaw.sent[0]).request_relay
  assert.equal(request.uuid, 'relay')
  relayRaw.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: false } })
  c.close()
  await done
})

test('a punch failure closes the offer peer exactly once', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, {
    punch_hole_response: { failure: rendezvous.PunchHoleResponse_Failure.OFFLINE },
  })
  const peer = FakePeer.instances[0]
  assert.equal(peer.closes, 1, 'offer peer closed')
  assert.equal(raw.closed, true, 'rendezvous socket closed')
  assert.ok(events.some(event => Array.isArray(event) && event[2] === 'Remote desktop is offline'))
  c.close()
  await done
})

test('a punch-only answer authenticates the direct session without creating a relay socket', async t => {
  const f = await fixture(t)
  const { c, events, done } = await rendezvousStart(t, f, punchResponse(f))
  const peer = FakePeer.instances[0]
  peer.connect()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: true } })
  assert.equal(FakeWebSocket.instances.length, 1, 'no relay socket for a punch-only answer')
  c.close()
  await done
})

test('a punch-only direct failure reports an error, never a session, and closes the offer peer', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, punchResponse(f))
  const peer = FakePeer.instances[0]
  peer.stats = directStats({ local: 'relay', remote: 'relay' })
  peer.connect()
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /relayed/i)
  assert.equal(events.some(event => event.name === 'connection_ready'), false)
  assert.ok(peer.closes >= 1, 'offer peer closed')
  assert.equal(raw.closed, true, 'rendezvous signaling socket closed')
  assert.equal(FakeWebSocket.instances.length, 1, 'still punch-only: no relay socket')
  await done
})

test('close() during a punch-only direct attempt releases the peer, the rendezvous socket and its timers', async t => {
  const pending = trackTimers(t)
  const f = await fixture(t)
  const { c, done, raw } = await rendezvousStart(t, f, punchResponse(f))
  const peer = FakePeer.instances[0]
  assert.ok(pending.size > 0, 'attempt timers are running before close()')
  c.close()
  await flush()
  assert.equal(raw.closed, true, 'rendezvous socket closed')
  assert.ok(peer.closes >= 1, 'peer closed')
  assert.equal(pending.size, 0, 'no timer survives close()')
  await done
})

test('a relay response without a WebRTC answer closes the offer peer', async t => {
  const f = await fixture(t)
  const { c, done } = await rendezvousStart(t, f, {
    relay_response: { uuid: 'relay', relay_server: 'relay.test', version: '1.5.5', pk: f.signedPeerKey },
  })
  const peer = FakePeer.instances[0]
  assert.equal(peer.closes, 1, 'offer peer closed before the relay session')
  c.close()
  await done
})

test('close() while waiting for the rendezvous response closes the offer peer', async t => {
  const { c, done } = await rendezvousPending(t)
  const peer = FakePeer.instances[0]
  c.close()
  await flush()
  assert.equal(peer.closes, 1, 'offer peer closed')
  await done
})

test('a candidate gathered while the response is pending reaches the direct attempt', async t => {
  const pending = trackTimers(t)
  const f = await fixture(t)
  const { c, done, raw, peer } = await rendezvousPending(t)
  const candidate = { candidate: 'candidate:early 1 udp 1 192.0.2.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null }
  const json = encodeCandidate(candidate)
  peer.emitCandidate(candidate)
  await flush()
  assert.equal(sentCandidates(raw, json), 0, 'held until the attempt owns the peer')
  raw.deliverRendezvous(relayResponse(f))
  await flush()
  assert.equal(sentCandidates(raw, json), 1, 'sent when the attempt starts')
  t.mock.timers.tick(400)
  await flush()
  assert.equal(sentCandidates(raw, json), 2, 're-sent once')
  t.mock.timers.tick(400)
  await flush()
  assert.equal(sentCandidates(raw, json), 2, 'never re-sent twice')
  c.close()
  await done
  assert.equal(pending.size, 0, 'no timer survives close')
})

test('a candidate emitted after the attempt starts is never sent by two collectors', async t => {
  const pending = trackTimers(t)
  const f = await fixture(t)
  const { c, done, raw, peer } = await rendezvousPending(t)
  raw.deliverRendezvous(relayResponse(f))
  await flush()
  const candidate = { candidate: 'candidate:late 1 udp 1 192.0.2.1 5001 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null }
  const json = encodeCandidate(candidate)
  peer.emitCandidate(candidate)
  await flush()
  assert.equal(sentCandidates(raw, json), 1)
  t.mock.timers.tick(400)
  await flush()
  assert.equal(sentCandidates(raw, json), 2, 'one re-send')
  t.mock.timers.tick(400)
  await flush()
  assert.equal(sentCandidates(raw, json), 2, 'never sent twice for one candidate')
  c.close()
  await done
  assert.equal(pending.size, 0, 'no timer survives close')
})

test('an unauthenticated relay never wins the race while direct is pending', async t => {
  const f = await fixture(t)
  const { c, events, done } = await rendezvousStart(t, f, relayResponse(f))
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  relayRaw.open()
  await flush()
  // Only the relay's key exchange is unauthenticated: its SignedId does not
  // verify, so secure() falls back to a non-secure session.
  relayRaw.deliverMessage({ signed_id: { id: Uint8Array.of(1, 2, 3) } })
  await flush()
  assert.equal(relayRaw.closed, true, 'unauthenticated relay leg closed')
  assert.equal(events.some(event => event.name === 'connection_ready'), false, 'no relay session selected')
  // The race keeps waiting for direct, which still wins.
  peer.connect()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: true } })
  c.close()
  await done
})

test('a rejected unauthenticated relay plus a failed direct reports an error, never a session', async t => {
  const f = await fixture(t)
  const response = relayResponse(f)
  response.relay_response.pk = Uint8Array.of(1, 2, 3)
  const { c, events, done } = await rendezvousStart(t, f, response)
  const peer = FakePeer.instances[0]
  const relayRaw = FakeWebSocket.instances[1]
  relayRaw.open()
  await flush()
  peer.stats = directStats({ local: 'relay', remote: 'relay' })
  peer.connect()
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  assert.equal(events.some(event => event.name === 'connection_ready'), false, 'no relay session')
  assert.equal(relayRaw.closed, true, 'relay leg closed')
  await done
})

test('an ICE candidate forwarded before the relay response reaches the direct attempt', async t => {
  const f = await fixture(t)
  const { c, events, done, raw, peer } = await rendezvousPending(t)
  const candidate = {
    candidate: 'candidate:remote 1 udp 1 192.0.2.1 6000 typ host',
    sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null,
  }
  raw.deliverRendezvous({
    ice_candidate: { id: 'peer', session_key: 'sha-256 11:22', candidate: encodeCandidate(candidate) },
  })
  await flush()
  assert.deepEqual(peer.addedCandidates, [], 'held until the answer is applied')
  raw.deliverRendezvous(relayResponse(f))
  await waitFor(() => peer.addedCandidates.length === 1, 'buffered remote candidate')
  assert.deepEqual(peer.addedCandidates[0], candidate)
  peer.connect()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: true } })
  c.close()
  await done
})

test('the rendezvous response log never includes the answer SDP or ICE credentials', async t => {
  const f = await fixture(t)
  const secretAnswer = encodeWebRtcEndpoint({
    type: 'answer',
    sdp: 'v=0\r\na=ice-ufrag:ufrag-secret\r\na=ice-pwd:pwd-secret\r\na=fingerprint:sha-256 12:34\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n',
  }, 'all')
  const response = relayResponse(f)
  response.relay_response.webrtc_sdp_answer = secretAnswer
  const logged = []
  const original = console.log
  console.log = (...args) => { logged.push(args) }
  t.after(() => { console.log = original })
  const { c, done } = await rendezvousStart(t, f, response)
  c.close()
  await done
  const responseLogs = logged.filter(args => String(args[0]).includes('Got '))
  assert.equal(responseLogs.length, 1, 'one response summary')
  assert.equal(responseLogs[0].length, 1, 'the response message itself is never logged')
  const text = responseLogs
    .map(args => args.map(value => typeof value === 'string' ? value : inspect(value, { depth: null })).join(' '))
    .join('\n')
  for (const marker of ['ice-ufrag', 'ice-pwd', 'a=fingerprint', 'webrtc://']) {
    assert.equal(text.includes(marker), false, 'the summary must not contain ' + marker)
  }
})

test('a response timeout with only ICE candidates reports an error and closes the offer peer', async t => {
  const pending = trackTimers(t)
  const { c, events, done, raw, peer } = await rendezvousPending(t)
  raw.deliverRendezvous({
    ice_candidate: {
      id: 'peer', session_key: 'sha-256 11:22',
      candidate: encodeCandidate({ candidate: 'candidate:1 1 udp 1 192.0.2.1 6000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null }),
    },
  })
  await flush()
  t.mock.timers.tick(DIRECT_ATTEMPT_DEADLINE_MS)
  await flush()
  await done
  const error = events.find(event => Array.isArray(event))
  assert.ok(error, 'the existing error path reported the timeout')
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /timeout/i)
  assert.equal(peer.closes, 1, 'offer peer closed')
  assert.equal(pending.size, 0, 'no timer survives the timeout')
})

test('the legacy relay keeps its non-secure fallback when no WebRTC answer was offered', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, {
    relay_response: { uuid: 'relay', relay_server: 'relay.test', version: '1.5.5', pk: Uint8Array.of(1, 2, 3) },
  })
  assert.equal(raw.closed, true)
  await waitFor(() => FakeWebSocket.instances.length === 2, 'relay socket')
  const relayRaw = FakeWebSocket.instances[1]
  relayRaw.open()
  await flush()
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: false, direct: false } })
  c.close()
  await done
})
