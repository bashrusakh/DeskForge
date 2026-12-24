import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import {
  DIRECT_ATTEMPT_DEADLINE_MS,
  ICE_CANDIDATE_RESEND_MS,
  MAX_PENDING_CANDIDATES,
  PREFER_DIRECT_WINDOW_MS,
  WebRtcConnectError,
  createWebRtcOffer,
  decodeCandidate,
  encodeCandidate,
  iceServersFor,
  raceDirectRelay,
  sdpFingerprint,
  startDirectAttempt,
  trickleEndpoint,
  waitForVerifiedDirect,
} from '../../api/resources/web/js/src/webrtc-connect.ts'
import { decodeWebRtcEndpoint, encodeWebRtcEndpoint } from '../../api/resources/web/js/src/webrtc.ts'
import {
  formatTransportRoute,
  iceCandidateType,
  routeFromSelectedPair,
} from '../../api/resources/web/js/src/transport-route.ts'
import { makeFixture } from './webrtc-handshake-fixtures.mjs'

const OFFER_SDP = 'v=0\r\na=fingerprint:sha-256 AA:BB\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n'
const ANSWER = encodeWebRtcEndpoint({ type: 'answer', sdp: 'v=0\r\ns=answer\r\n' }, 'all')

const settle = async (rounds = 20) => {
  for (let i = 0; i < rounds; i++) await new Promise(resolve => setImmediate(resolve))
}
async function waitFor(predicate, label = 'condition') {
  for (let i = 0; i < 500; i++) {
    if (predicate()) return
    await new Promise(resolve => setImmediate(resolve))
  }
  throw Error('timed out waiting for ' + label)
}
function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

// Mock the clock while tracking which timer handles are still pending.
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

function statsReport({ local = 'host', remote = 'srflx' } = {}) {
  return new Map([
    ['transport', { type: 'transport', selectedCandidatePairId: 'pair' }],
    ['pair', { type: 'candidate-pair', localCandidateId: 'local', remoteCandidateId: 'remote' }],
    ['local', { type: 'local-candidate', candidateType: local }],
    ['remote', { type: 'remote-candidate', candidateType: remote }],
  ])
}

class FakePeer extends EventTarget {
  static failOffer = false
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
    this.stats = statsReport()
    this.sctp = { maxMessageSize: 65536, transport: { state: 'connected', getRemoteCertificates: () => [new ArrayBuffer(4)] } }
  }
  createDataChannel(label, options) { this.label = label; this.options = options; return this.channel }
  async createOffer() {
    if (FakePeer.failOffer) throw new Error('offer failed')
    return { type: 'offer', sdp: OFFER_SDP }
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
    // RTCPeerConnection.close() is idempotent; count distinct closes.
    if (this.connectionState === 'closed') return
    this.closes++
    this.connectionState = 'closed'
    this.iceConnectionState = 'closed'
    this.dispatchEvent(new Event('connectionstatechange'))
  }
  emitCandidate(candidate) { this.dispatchEvent(Object.assign(new Event('icecandidate'), { candidate })) }
}

function installPeer(t) {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'RTCPeerConnection')
  Object.defineProperty(globalThis, 'RTCPeerConnection', { configurable: true, value: FakePeer })
  t.after(() => {
    FakePeer.failOffer = false
    if (previous) Object.defineProperty(globalThis, 'RTCPeerConnection', previous)
    else delete globalThis.RTCPeerConnection
  })
}

class FakeSignaling {
  constructor() { this.sent = []; this.closed = 0; this.queue = []; this.waiters = [] }
  next() {
    if (this.queue.length) return Promise.resolve(this.queue.shift())
    return new Promise((resolve, reject) => this.waiters.push({ resolve, reject }))
  }
  sendRendezvous(value) { this.sent.push(value) }
  close() {
    this.closed++
    for (const waiter of this.waiters.splice(0)) waiter.reject(new Error('signaling closed'))
  }
  push(value) {
    if (this.waiters.length) this.waiters.shift().resolve(value)
    else this.queue.push(value)
  }
}

function attemptOptions(overrides = {}) {
  const peer = new FakePeer()
  const ws = new FakeSignaling()
  return {
    ws, peer, channel: peer.channel, sessionKey: 'sha-256 AA:BB', peerId: 'peer',
    serverKey: new Uint8Array(32), signedPeerKey: new Uint8Array(32), answer: ANSWER,
    isCurrent: () => true, ...overrides,
  }
}

// --- constants and endpoint helpers -------------------------------------

test('transport constants match the RustDesk 1.5.5 timing contract', () => {
  assert.equal(DIRECT_ATTEMPT_DEADLINE_MS, 15_000)
  assert.equal(PREFER_DIRECT_WINDOW_MS, 2_500)
  assert.equal(ICE_CANDIDATE_RESEND_MS, 400)
  assert.equal(MAX_PENDING_CANDIDATES, 64)
})

test('STUN derives the hbbs UDP port from the signaling URI and never leaves the deployment', () => {
  assert.deepEqual(iceServersFor('wss://rd.example.test:21118/ws/id', false), [{ urls: 'stun:rd.example.test:21116' }])
  assert.deepEqual(iceServersFor('ws://rd.example.test:21120/', false), [{ urls: 'stun:rd.example.test:21118' }])
  assert.deepEqual(iceServersFor('wss://rd.example.test/ws/id', false), [{ urls: 'stun:rd.example.test:21116' }])
  assert.deepEqual(iceServersFor('wss://[::1]:21118/', false), [{ urls: 'stun:[::1]:21116' }])
  assert.deepEqual(iceServersFor('wss://rd.example.test:21118/ws/id', true), [])
  assert.deepEqual(iceServersFor('https://rd.example.test/', false), [])
  assert.deepEqual(iceServersFor('not a uri', false), [])
  assert.deepEqual(iceServersFor('wss://rd.example.test:1/', false), [])
})

test('gateway STUN uses only the injected origin host and port', () => {
  assert.deepEqual(iceServersFor('wss://rd.example.test/ws/id', true, { host: 'rd.example.test', port: 21116 }),
    [{ urls: 'stun:rd.example.test:21116' }])
  assert.deepEqual(iceServersFor('wss://rd.example.test/ws/id', true, { host: 'origin.example.test', port: 23456 }),
    [{ urls: 'stun:origin.example.test:23456' }])
  assert.deepEqual(iceServersFor('wss://rd.example.test/ws/id', true, { host: '[2001:db8::1]', port: 21116 }),
    [{ urls: 'stun:[2001:db8::1]:21116' }])
  assert.deepEqual(iceServersFor('wss://rd.example.test/ws/id', true, { host: '2001:db8::1', port: 21116 }),
    [{ urls: 'stun:[2001:db8::1]:21116' }])
  for (const gatewayStun of [
    null, undefined,
    { host: '', port: 21116 },
    { host: 'bad host', port: 21116 },
    { host: 'rd.example.test', port: 0 },
    { host: 'rd.example.test', port: 65536 },
    { host: 'rd.example.test', port: 21116.5 },
    { host: 'rd.example.test', port: Number.NaN },
    { host: 'rd.example.test' },
  ]) {
    assert.deepEqual(iceServersFor('wss://rd.example.test/ws/id', true, gatewayStun), [],
      JSON.stringify(gatewayStun))
  }
})

test('SDP fingerprint mirrors hbbs: session level first, then the application m-line', () => {
  const session = 'v=0\r\na=fingerprint:sha-256 SESSION\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=fingerprint:sha-256 MEDIA\r\n'
  assert.equal(sdpFingerprint(session), 'sha-256 SESSION')
  const application = 'v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=fingerprint:sha-256 VIDEO\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=fingerprint:sha-256 APP\r\n'
  assert.equal(sdpFingerprint(application), 'sha-256 APP')
  assert.equal(sdpFingerprint('v=0\r\na=fingerprint:sha-256  PADDED \r\n'), 'sha-256  PADDED')
  for (const sdp of ['', 'v=0\r\n', 'v=0\r\na=fingerprint:\r\n', 'v=0\r\na=fingerprint:no-space\r\n',
    'v=0\r\na=fingerprint:sha-256 \r\n',
    'v=0\r\na=fingerprint:sha-256 ' + 'A'.repeat(250) + '\r\n']) {
    assert.throws(() => sdpFingerprint(sdp), /fingerprint/, JSON.stringify(sdp.slice(0, 40)))
  }
})

test('trickle endpoint strips candidates and end-of-candidates while keeping CRLF SDP', () => {
  const sdp = 'v=0\r\na=ice-ufrag:u\r\na=candidate:1 1 udp 1 192.0.2.1 5000 typ host\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\na=candidate:2 1 udp 1 192.0.2.1 5001 typ host\r\na=end-of-candidates\r\n'
  for (const policy of ['all', 'relay']) {
    const decoded = decodeWebRtcEndpoint(trickleEndpoint({ type: 'offer', sdp }, policy), 'offer')
    assert.equal(decoded.description.sdp,
      'v=0\r\na=ice-ufrag:u\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n')
    assert.equal(decoded.declaresAllIce, policy === 'all')
  }
  assert.throws(() => trickleEndpoint({ type: 'offer', sdp: '' }, 'all'))
})

test('ICE candidates round-trip the W3C spelling and accept the native snake_case one', () => {
  const candidate = { candidate: 'candidate:1 1 udp 1 192.0.2.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: 'ufrag' }
  assert.deepEqual(JSON.parse(encodeCandidate(candidate)), candidate)
  assert.deepEqual(decodeCandidate(JSON.stringify(candidate)), candidate)
  const native = { candidate: candidate.candidate, sdp_mid: 'data', sdp_m_line_index: 3, username_fragment: 'native' }
  assert.deepEqual(decodeCandidate(JSON.stringify(native)), {
    candidate: candidate.candidate, sdpMid: 'data', sdpMLineIndex: 3, usernameFragment: 'native',
  })
  assert.deepEqual(decodeCandidate(JSON.stringify({ candidate: 'c', sdpMid: 'm', sdp_m_line_index: 2 })), {
    candidate: 'c', sdpMid: 'm', sdpMLineIndex: 2, usernameFragment: null,
  })
  for (const json of ['{', 'null', '[]', '42', '{"sdpMid":"0"}', '{"candidate":42}']) {
    assert.throws(() => decodeCandidate(json), json)
  }
})

// --- offer --------------------------------------------------------------

test('offer creation trickles candidates and reports the wire session key', async t => {
  installPeer(t)
  const candidates = []
  const configuration = { iceServers: [], iceTransportPolicy: 'all' }
  const { peer, channel, endpoint, sessionKey } = await createWebRtcOffer(configuration, candidate => candidates.push(candidate))
  assert.equal(peer.label, 'bootstrap')
  assert.deepEqual(peer.options, { ordered: true })
  assert.equal(channel.binaryType, 'arraybuffer')
  assert.equal(sessionKey, 'sha-256 AA:BB')
  const decoded = decodeWebRtcEndpoint(endpoint, 'offer')
  assert.equal(decoded.description.sdp.includes('a=candidate:'), false)
  assert.equal(decoded.declaresAllIce, true)
  peer.emitCandidate({ candidate: 'candidate:1', sdpMid: null, sdpMLineIndex: null, usernameFragment: null })
  assert.equal(candidates.length, 1)
  peer.emitCandidate(null)
  assert.equal(candidates.length, 1)
})

test('offer failure closes the peer and rejects', async t => {
  installPeer(t)
  FakePeer.failOffer = true
  await assert.rejects(createWebRtcOffer({}, () => {}), /offer failed/)
  FakePeer.failOffer = false
  Object.defineProperty(globalThis, 'RTCPeerConnection', { configurable: true, value: class extends FakePeer {
    async createOffer() { return { type: 'offer', sdp: 'v=0\r\n' } }
  } })
  await assert.rejects(createWebRtcOffer({}, () => {}), /fingerprint/)
})

// --- verified direct ----------------------------------------------------

test('verified direct resolves only for a connected non-relay selected pair', async () => {
  for (const [local, remote] of [['host', 'srflx'], ['srflx', 'host'], ['prflx', 'host']]) {
    const peer = new FakePeer()
    peer.stats = statsReport({ local, remote })
    peer.connect()
    assert.deepEqual(await waitForVerifiedDirect(peer, 1000), { transport: 'direct', local, remote })
  }
})

test('verified direct rejects relayed and unknown stats', async () => {
  for (const [local, remote] of [['relay', 'host'], ['host', 'relay'], ['relay', 'relay']]) {
    const peer = new FakePeer()
    peer.stats = statsReport({ local, remote })
    peer.connect()
    await assert.rejects(waitForVerifiedDirect(peer, 1000),
      error => error instanceof WebRtcConnectError && error.kind === 'network' &&
        /relayed/.test(error.message) && error.message.includes(local) && error.message.includes(remote))
  }
  // A missing or incomplete snapshot is retried, so it fails at the deadline.
  const missing = new FakePeer()
  missing.stats = new Map()
  missing.connect()
  await assert.rejects(waitForVerifiedDirect(missing, 50),
    error => error instanceof WebRtcConnectError && error.kind === 'network' && /timed out/.test(error.message))
  const incomplete = new FakePeer()
  incomplete.stats = new Map([['pair', { type: 'candidate-pair', selected: true }]])
  incomplete.connect()
  await assert.rejects(waitForVerifiedDirect(incomplete, 50), /timed out/)
  const unknown = new FakePeer()
  unknown.connect()
  unknown.getStats = async () => { throw new Error('stats failed') }
  await assert.rejects(waitForVerifiedDirect(unknown, 1000), /statistics/)
})

test('an unknown candidate type is retried until the deadline and never reported as direct', async t => {
  const pending = trackTimers(t)
  // A connected pair that never names its types proves nothing, even though
  // the connection itself looks healthy.
  const peer = new FakePeer()
  peer.stats = statsReport({ remote: 'host' })
  peer.stats.get('local').candidateType = undefined
  peer.connect()
  const attempt = waitForVerifiedDirect(peer, 1000)
  await settle()
  assert.equal(peer.connectionState, 'connected', 'the transport itself is healthy')
  t.mock.timers.tick(1000)
  await assert.rejects(attempt,
    error => error instanceof WebRtcConnectError && error.kind === 'network' && /timed out/.test(error.message))
  assert.equal(pending.size, 0, 'no timer survives the deadline')
})

test('route classification reports the actual pair and never assumes direct', () => {
  assert.equal(iceCandidateType('host'), 'host')
  assert.equal(iceCandidateType('srflx'), 'srflx')
  assert.equal(iceCandidateType('prflx'), 'prflx')
  assert.equal(iceCandidateType('relay'), 'relay')
  for (const value of [undefined, null, '', 'unknown', 'server-reflexive']) {
    assert.equal(iceCandidateType(value), 'unknown', String(value))
  }
  for (const [local, remote] of [['host', 'srflx'], ['srflx', 'prflx'], ['prflx', 'host']]) {
    assert.deepEqual(routeFromSelectedPair(local, remote), { transport: 'direct', local, remote })
  }
  assert.deepEqual(routeFromSelectedPair('relay', 'host'), { transport: 'relay', local: 'relay', remote: 'host' })
  assert.deepEqual(routeFromSelectedPair('host', 'relay'), { transport: 'relay', local: 'host', remote: 'relay' })
  // Relay on one side stays decisive even when the other side is unknown.
  assert.deepEqual(routeFromSelectedPair('unknown', 'relay'), { transport: 'relay', local: 'unknown', remote: 'relay' })
  for (const [local, remote] of [['unknown', 'host'], ['host', 'unknown'], ['unknown', 'unknown']]) {
    assert.equal(routeFromSelectedPair(local, remote), undefined)
  }
  assert.equal(formatTransportRoute({ transport: 'direct', local: 'host', remote: 'srflx' }),
    'direct (local host, remote srflx)')
  assert.equal(formatTransportRoute({ transport: 'relay' }), 'relay')
  assert.equal(formatTransportRoute({ transport: 'relay', local: 'relay', remote: 'host' }),
    'relay (local relay, remote host)')
})

test('verified direct retries an incomplete snapshot until the selected pair appears', async t => {
  const pending = trackTimers(t)
  const peer = new FakePeer()
  peer.connect()
  let calls = 0
  peer.getStats = async () => (++calls === 1 ? new Map() : statsReport())
  const verified = waitForVerifiedDirect(peer, 5000)
  await settle()
  assert.equal(calls, 1)
  t.mock.timers.tick(100)
  await settle()
  assert.equal(calls, 2)
  await verified
  assert.equal(pending.size, 0, 'no timer survives verification')
})

test('verified direct revalidates the transport after getStats resolves', async () => {
  const peer = new FakePeer()
  peer.connect()
  let release
  peer.getStats = () => new Promise(resolve => { release = () => resolve(statsReport()) })
  const verified = waitForVerifiedDirect(peer, 1000)
  await settle()
  // The peer dies while the snapshot is still resolving.
  peer.connectionState = 'failed'
  release()
  await assert.rejects(verified,
    error => error instanceof WebRtcConnectError && error.kind === 'network' && /failed/.test(error.message))
})

test('verified direct waits through disconnected and fails on a terminal state', async () => {
  const peer = new FakePeer()
  peer.connectionState = 'disconnected'
  peer.iceConnectionState = 'disconnected'
  let resolved = false
  const pending = waitForVerifiedDirect(peer, 1000).then(() => { resolved = true })
  await settle()
  assert.equal(resolved, false)
  peer.connect()
  await pending
  assert.equal(resolved, true)

  const failed = new FakePeer()
  failed.connectionState = 'failed'
  await assert.rejects(waitForVerifiedDirect(failed, 1000), /failed/)
})

test('verified direct timeout leaves no pending timer', async t => {
  const pending = trackTimers(t)
  const peer = new FakePeer()
  const attempt = waitForVerifiedDirect(peer, 1000)
  t.mock.timers.tick(1000)
  await assert.rejects(attempt, error => error instanceof WebRtcConnectError && error.kind === 'network')
  assert.equal(pending.size, 0)
})

// --- direct attempt -----------------------------------------------------

test('foreign session keys and malformed candidates never reach the peer', async () => {
  const options = attemptOptions()
  const attempt = startDirectAttempt(options)
  options.ws.push({ ice_candidate: { session_key: 'sha-256 OTHER', candidate: '{"candidate":"c"}' } })
  options.ws.push({ ice_candidate: { session_key: options.sessionKey, candidate: 'not json' } })
  options.ws.push({ ice_candidate: { session_key: options.sessionKey, candidate: '{"sdpMid":"0"}' } })
  options.ws.push({ punch_hole_response: {} })
  await settle()
  assert.deepEqual(options.peer.addedCandidates, [])
  attempt.cancel()
  await assert.rejects(attempt.promise, error => error instanceof WebRtcConnectError && error.kind === 'network')
})

test('remote candidates arriving before the answer are buffered and flushed in order', async () => {
  const options = attemptOptions()
  const gate = deferred()
  options.peer.setRemoteDescription = async description => { options.peer.remoteDescription = description; await gate.promise }
  const attempt = startDirectAttempt(options)
  const first = { candidate: 'candidate:1', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null }
  const second = { candidate: 'candidate:2', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null }
  options.ws.push({ ice_candidate: { session_key: options.sessionKey, candidate: JSON.stringify(first) } })
  options.ws.push({ ice_candidate: { session_key: options.sessionKey, candidate: JSON.stringify(second) } })
  await settle()
  assert.deepEqual(options.peer.addedCandidates, [])
  gate.resolve()
  await settle()
  assert.deepEqual(options.peer.addedCandidates, [first, second])
  attempt.cancel()
  await attempt.promise.catch(() => {})
})

test('pre-answer candidate buffering is bounded, evicting the oldest', async () => {
  const options = attemptOptions()
  const gate = deferred()
  options.peer.setRemoteDescription = async () => { await gate.promise }
  const attempt = startDirectAttempt(options)
  const total = MAX_PENDING_CANDIDATES + 6
  for (let i = 0; i < total; i++) {
    options.ws.push({ ice_candidate: { session_key: options.sessionKey, candidate: JSON.stringify({ candidate: 'candidate:' + i }) } })
  }
  await settle()
  gate.resolve()
  await settle()
  assert.equal(options.peer.addedCandidates.length, MAX_PENDING_CANDIDATES)
  assert.equal(options.peer.addedCandidates[0].candidate, 'candidate:6')
  assert.equal(options.peer.addedCandidates.at(-1).candidate, 'candidate:' + (total - 1))
  attempt.cancel()
  await attempt.promise.catch(() => {})
})

test('local candidates are re-sent once after 400ms and stop on cancel', async t => {
  const pendingTimers = trackTimers(t)
  const options = attemptOptions()
  const attempt = startDirectAttempt(options)
  const outcome = attempt.promise.catch(error => error)
  await settle()
  options.peer.emitCandidate({ candidate: 'candidate:1 1 udp 1 192.0.2.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null })
  await settle()
  assert.equal(options.ws.sent.length, 1)
  assert.equal(options.ws.sent[0].ice_candidate.session_key, options.sessionKey)
  assert.equal(options.ws.sent[0].ice_candidate.id, 'peer')
  assert.deepEqual(JSON.parse(options.ws.sent[0].ice_candidate.candidate),
    { candidate: 'candidate:1 1 udp 1 192.0.2.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null })
  t.mock.timers.tick(ICE_CANDIDATE_RESEND_MS)
  await settle()
  assert.equal(options.ws.sent.length, 2)
  t.mock.timers.tick(ICE_CANDIDATE_RESEND_MS)
  await settle()
  assert.equal(options.ws.sent.length, 2, 're-sent only once per candidate')
  attempt.cancel()
  options.peer.emitCandidate({ candidate: 'candidate:2', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null })
  await settle()
  assert.equal(options.ws.sent.length, 2)
  assert.equal(pendingTimers.size, 0, 'no timer survives cancel')
  assert.equal(await outcome instanceof WebRtcConnectError, true)
})

test('offer-phase initial candidates enter the queue and get exactly one re-send', async t => {
  const pendingTimers = trackTimers(t)
  const early = { candidate: 'candidate:early 1 udp 1 192.0.2.1 5000 typ host', sdpMid: '0', sdpMLineIndex: 0, usernameFragment: null }
  const options = attemptOptions({ initialCandidates: [encodeCandidate(early)] })
  const attempt = startDirectAttempt(options)
  await settle()
  assert.equal(options.ws.sent.length, 1)
  assert.deepEqual(JSON.parse(options.ws.sent[0].ice_candidate.candidate), early)
  t.mock.timers.tick(ICE_CANDIDATE_RESEND_MS)
  await settle()
  assert.equal(options.ws.sent.length, 2)
  t.mock.timers.tick(ICE_CANDIDATE_RESEND_MS)
  await settle()
  assert.equal(options.ws.sent.length, 2, 'initial candidates are re-sent only once')
  attempt.cancel()
  await attempt.promise.catch(() => {})
  assert.equal(pendingTimers.size, 0, 'no timer survives cancel')
})

test('the attempt deadline rejects as network and releases the peer and socket', async t => {
  trackTimers(t)
  const options = attemptOptions()
  const attempt = startDirectAttempt(options)
  await settle()
  t.mock.timers.tick(DIRECT_ATTEMPT_DEADLINE_MS)
  await assert.rejects(attempt.promise,
    error => error instanceof WebRtcConnectError && error.kind === 'network' && /timed out/.test(error.message))
  assert.equal(options.peer.closes, 1)
  assert.equal(options.ws.closed, 1)
})

test('a relayed selected pair is a network failure, not a direct win', async () => {
  const options = attemptOptions()
  options.peer.stats = statsReport({ local: 'relay', remote: 'relay' })
  options.peer.connect()
  const attempt = startDirectAttempt(options)
  await assert.rejects(attempt.promise,
    error => error instanceof WebRtcConnectError && error.kind === 'network' && /relayed/.test(error.message))
  assert.equal(options.peer.closes, 1)
})

test('an identity failure is classified as identity', async () => {
  const fingerprint = 'sha-256 ' + '00:'.repeat(31) + '00'
  const f = await makeFixture(fingerprint)
  const options = attemptOptions({ serverKey: f.serverKey, signedPeerKey: f.signedPeerKey })
  options.peer.connect()
  const attempt = startDirectAttempt(options)
  await waitFor(() => options.channel.listening > 0, 'session channel')
  options.channel.deliver(await f.peerIdentity({ id: 'other' }))
  await assert.rejects(attempt.promise,
    error => error instanceof WebRtcConnectError && error.kind === 'identity')
  assert.equal(options.peer.closes, 1)
})

test('an identity error on a dead transport is a network failure, so the relay can win', async () => {
  const fingerprint = 'sha-256 ' + '00:'.repeat(31) + '00'
  const f = await makeFixture(fingerprint)
  const options = attemptOptions({ serverKey: f.serverKey, signedPeerKey: f.signedPeerKey })
  options.peer.connect()
  const attempt = startDirectAttempt(options)
  await waitFor(() => options.channel.listening > 0, 'session channel')
  // DTLS dies after the direct path was verified: the handshake reports an
  // unavailable transport, which must stay a network failure for the race.
  options.peer.sctp.transport.state = 'connecting'
  options.channel.deliver(f.firstMessage)
  const relay = manualAttempt()
  const race = raceDirectRelay({ promise: attempt.promise, cancel: () => attempt.cancel() }, relay)
  relay.resolve('relay')
  assert.deepEqual(await race, { winner: 'relay', value: 'relay' })
})

test('the first handshake message is received before the answer is applied', async () => {
  // FakePeer's DTLS certificate is four zero bytes; the fixture must match it.
  const fingerprint = 'sha-256 ' + createHash('sha256').update(new Uint8Array(4)).digest('hex').match(/../g).join(':')
  const f = await makeFixture(fingerprint)
  const options = attemptOptions({ serverKey: f.serverKey, signedPeerKey: f.signedPeerKey })
  const attempt = startDirectAttempt(options)
  // The host sends SignedId as soon as its channel opens: deliver it before
  // the peer connects, ICE verifies and the signaling socket is released.
  options.channel.deliver(f.firstMessage)
  options.peer.connect()
  const { session, route } = await attempt.promise
  assert.deepEqual(route, { transport: 'direct', local: 'host', remote: 'srflx' })
  assert.equal(options.channel.sent.length, 1, 'the identity reply was sent')
  session.close()
})

test('a late success after cancel is closed, never handed out', async () => {
  const certificate = Uint8Array.of(1, 2, 3, 4).buffer
  const fingerprint = 'sha-256 ' + createHash('sha256').update(new Uint8Array(certificate)).digest('hex').match(/../g).join(':')
  const f = await makeFixture(fingerprint)
  const options = attemptOptions({ serverKey: f.serverKey, signedPeerKey: f.signedPeerKey })
  options.peer.connect()
  options.peer.sctp.transport.getRemoteCertificates = () => [certificate]
  const attempt = startDirectAttempt(options)
  await waitFor(() => options.channel.listening > 0, 'session channel')
  attempt.cancel()
  attempt.cancel()
  options.channel.deliver(f.firstMessage)
  await assert.rejects(attempt.promise, error => error instanceof WebRtcConnectError && error.kind === 'network')
  await settle()
  assert.ok(options.peer.closes >= 1)
})

// --- race ---------------------------------------------------------------

function manualAttempt() {
  const control = deferred()
  let cancels = 0
  return {
    promise: control.promise,
    resolve: value => control.resolve(value),
    reject: reason => control.reject(reason),
    cancel: () => { cancels++ },
    get cancels() { return cancels },
  }
}

test('direct wins outright and cancels relay', async () => {
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  direct.resolve('direct')
  assert.deepEqual(await race, { winner: 'direct', value: 'direct' })
  assert.equal(relay.cancels, 1)
})

test('relay is held for the window and direct wins inside it', async t => {
  trackTimers(t)
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  relay.resolve('relay')
  await settle()
  direct.resolve('direct')
  assert.deepEqual(await race, { winner: 'direct', value: 'direct' })
  assert.equal(relay.cancels, 1)
})

test('relay wins after the window expires and cancels direct', async t => {
  const pending = trackTimers(t)
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  relay.resolve('relay')
  await settle()
  t.mock.timers.tick(PREFER_DIRECT_WINDOW_MS)
  assert.deepEqual(await race, { winner: 'relay', value: 'relay' })
  assert.equal(direct.cancels, 1)
  assert.equal(pending.size, 0)
})

test('a direct network or non-identity failure leaves the relay to decide', async () => {
  const failures = [
    () => new WebRtcConnectError('network', 'direct failed'),
    () => new Error('direct failed'),
  ]
  for (const failure of failures) {
    const direct = manualAttempt(), relay = manualAttempt()
    const race = raceDirectRelay(direct, relay)
    direct.reject(failure())
    await settle()
    relay.resolve('relay')
    assert.deepEqual(await race, { winner: 'relay', value: 'relay' })
  }
})

test('a direct network failure after relay resolved returns the relay', async () => {
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  relay.resolve('relay')
  await settle()
  direct.reject(new WebRtcConnectError('network', 'ice failed'))
  assert.deepEqual(await race, { winner: 'relay', value: 'relay' })
})

test('a direct identity failure is terminal and cancels both legs', async () => {
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  const error = new WebRtcConnectError('identity', 'bad identity')
  direct.reject(error)
  await assert.rejects(race, reason => reason === error)
  assert.equal(relay.cancels, 1)
})

test('a relay failure leaves direct running', async () => {
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  relay.reject(new Error('relay failed'))
  await settle()
  direct.resolve('direct')
  assert.deepEqual(await race, { winner: 'direct', value: 'direct' })
})

test('both failures reject the race without unhandled rejections', async () => {
  const direct = manualAttempt(), relay = manualAttempt()
  const race = raceDirectRelay(direct, relay)
  direct.reject(new WebRtcConnectError('network', 'direct failed'))
  await settle()
  relay.reject(new Error('relay failed'))
  await assert.rejects(race, /direct failed/)
})
