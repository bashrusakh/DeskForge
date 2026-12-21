// Shared scaffolding for the Connection transport tests: the real Connection
// class bundled from source, fake signaling/socket/peer boundaries and timer
// helpers. File-specific helpers stay in their test file. Globals and the
// bundle are set up once per importing test file.
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { rolldown } from 'rolldown'
import { makeFixture } from './webrtc-handshake-fixtures.mjs'
import * as rendezvous from '../../api/resources/web/js/src/rendezvous.ts'
import * as message from '../../api/resources/web/js/src/message.ts'
import { encodeWebRtcEndpoint } from '../../api/resources/web/js/src/webrtc.ts'

globalThis.localStorage = { getItem: () => null, setItem() {} }
globalThis.location = { protocol: 'https:', hostname: 'example.test', host: 'example.test' }
// Minimal OGV decoder source for attempts that load a real video decoder;
// tests that assert loader behavior install their own.
globalThis.window = {
  ArrayBuffer,
  OGVLoader: {
    loadClass: (name, receive) => receive(() => Promise.resolve({
      init(done) { done() },
      processFrame() {},
      close() {},
    })),
  },
}

const dir = mkdtempSync(join(tmpdir(), 'connection-fixtures-'))
const bundle = await rolldown({ input: {
  connection: fileURLToPath(new URL('../../api/resources/web/js/src/connection.ts', import.meta.url)),
  cycle: fileURLToPath(new URL('../../api/resources/web/js/src/connection-cycle.ts', import.meta.url)),
} })
try { await bundle.write({ dir, format: 'esm', entryFileNames: '[name].mjs', chunkFileNames: '[name]-[hash].mjs' }) }
finally { await bundle.close() }
export const Connection = (await import(pathToFileURL(join(dir, 'connection.mjs')).href)).default
export const ConnectionCycle = (await import(pathToFileURL(join(dir, 'cycle.mjs')).href)).default
export function removeConnectionBundle() { rmSync(dir, { recursive: true, force: true }) }

export const flush = async (rounds = 20) => {
  for (let i = 0; i < rounds; i++) await new Promise(resolve => setImmediate(resolve))
}
export async function waitFor(predicate, label = 'condition') {
  for (let i = 0; i < 500; i++) {
    if (predicate()) return
    await new Promise(resolve => setImmediate(resolve))
  }
  throw Error('timed out waiting for ' + label)
}

// Track mock timer handles so a test can assert that nothing survives.
// `apis` extends the mocked clock (e.g. Date) when a deadline is checked
// against it rather than only against a timer firing.
export function trackTimers(t, apis = ['setTimeout']) {
  const originalSet = globalThis.setTimeout
  const originalClear = globalThis.clearTimeout
  t.mock.timers.enable({ apis })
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

export class FakeWebSocket {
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

export class FakeChannel extends EventTarget {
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

export function directStats({ local = 'host', remote = 'srflx' } = {}) {
  return new Map([
    ['transport', { type: 'transport', selectedCandidatePairId: 'pair' }],
    ['pair', { type: 'candidate-pair', localCandidateId: 'local', remoteCandidateId: 'remote' }],
    ['local', { type: 'local-candidate', candidateType: local }],
    ['remote', { type: 'remote-candidate', candidateType: remote }],
  ])
}

const certificateBytes = Uint8Array.of(1, 2, 3, 4)
const certificate = certificateBytes.buffer
const fingerprint = 'sha-256 ' + Array.from(
  new Uint8Array(await crypto.subtle.digest('SHA-256', certificateBytes)),
).map(b => b.toString(16).padStart(2, '0')).join(':')
export const answer = encodeWebRtcEndpoint({ type: 'answer', sdp: 'v=0\r\ns=answer\r\n' }, 'all')

export class FakePeer extends EventTarget {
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

export async function fixture(t) {
  const f = await makeFixture(fingerprint)
  const rootKey = Buffer.from(f.serverKey).toString('base64')
  const previous = globalThis.localStorage.getItem
  globalThis.localStorage.getItem = name => (name === 'key' ? rootKey : null)
  t.after(() => { globalThis.localStorage.getItem = previous })
  return f
}

// One session context shared by the attempts a test creates, plus the sink's
// recorded events. Tests that exercise retries share one context across
// Connection instances instead of reopening a closed attempt.
export function makeContext(overrides = {}) {
  const events = []
  const context = {
    id: 'peer',
    options: {},
    sink: { emit: event => events.push(event), msgbox: (...args) => events.push(args) },
    secure: false,
    established: false,
    ...overrides,
  }
  return { context, events }
}

export function setup() {
  FakeWebSocket.instances = []
  FakePeer.instances = []
  const { context, events } = makeContext()
  const c = new Connection(context)
  c.loadVideoDecoder = () => {}
  return { c, context, events }
}

export function setupCycle(overrides = {}) {
  FakeWebSocket.instances = []
  FakePeer.instances = []
  const { context, events } = makeContext(overrides)
  const cycle = new ConnectionCycle(context)
  return { cycle, context, events }
}

// Start a connection and drive the rendezvous socket to the first response.
export async function rendezvousStart(t, f, response) {
  const { c, context, events } = setup()
  const done = c.start()
  await waitFor(() => FakeWebSocket.instances.length === 1, 'rendezvous socket')
  const raw = FakeWebSocket.instances[0]
  raw.open()
  await flush()
  raw.deliverRendezvous(response)
  await flush()
  return { c, context, events, done, raw }
}

export const punchResponse = f => ({
  punch_hole_response: { webrtc_sdp_answer: answer, pk: f.signedPeerKey },
})
