import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL, fileURLToPath } from 'node:url'
import { rolldown } from 'rolldown'

const dir = mkdtempSync(join(tmpdir(), 'connection-lifecycle-'))
const outfile = join(dir, 'connection.mjs')
const bundle = await rolldown({ input: fileURLToPath(new URL('../../api/resources/web/js/src/connection.ts', import.meta.url)) })
try { await bundle.write({ file: outfile, format: 'esm' }) }
finally { await bundle.close() }
globalThis.localStorage = { getItem: () => null, setItem() {} }
globalThis.location = { protocol: 'https:', hostname: 'example.test', host: 'example.test' }
globalThis.window = { ArrayBuffer }
const { default: Connection } = await import(pathToFileURL(outfile).href)
test.after(() => rmSync(dir, { recursive: true, force: true }))

function deferred() {
  let resolve
  const promise = new Promise(r => { resolve = r })
  return { promise, resolve }
}
function setup() {
  const events = []
  const c = new Connection({ emit: e => events.push(e), msgbox: (...args) => events.push(args) })
  c.loadVideoDecoder = () => {}
  return { c, events }
}
function socket(next = async () => { throw Error('unexpected read') }) {
  return { sent: [], closed: false, next, sendMessage(msg) { this.sent.push(msg) }, setSecretKey(key) { this.key = key }, close() { this.closed = true } }
}

test('a late read from an old attempt cannot update or send into a new session', async () => {
  const { c, events } = setup()
  const read = deferred()
  const old = socket(() => read.promise)
  c._ws = old
  const loop = c.msgLoop(old, c._attempt)
  c.close()
  const fresh = socket()
  c._closed = false
  c._ws = fresh
  read.resolve({ hash: { salt: 'stale', challenge: 'stale' } })
  await loop
  assert.equal(c._hash, undefined)
  assert.deepEqual(events, [])
  assert.deepEqual(fresh.sent, [])
})

test('stale handshake is ignored before any socket I/O', async () => {
  const { c } = setup()
  const old = socket()
  const attempt = c._attempt
  c._ws = old
  c.close()
  const fresh = socket()
  c._closed = false
  c._ws = fresh
  await c.secure(undefined, old, attempt)
  assert.deepEqual(fresh.sent, [])
  assert.deepEqual(old.sent, [])
})

test('delayed OS-password input is cancelled before sending to the new peer', async () => {
  const { c } = setup()
  const old = socket()
  c._ws = old
  c.inputMouse = (...args) => c._ws.sendMessage({ mouse: args })
  const pending = c.inputOsPassword('test-password')
  assert.equal(old.sent.length, 1)
  c.close()
  const fresh = socket()
  c._closed = false
  c._ws = fresh
  await pending
  assert.deepEqual(fresh.sent, [])
  assert.equal(old.sent.length, 1)
})

test('old start completion does not close the new attempt; current failure does', async () => {
  const { c, events } = setup()
  const waiting = deferred()
  const old = socket()
  const fresh = socket()
  c._start = async id => {
    c._ws = id === 'old' ? old : fresh
    if (id === 'old') await waiting.promise
    else throw Error('network failure')
  }
  const first = c.start('old')
  c.close()
  // Keep the new attempt alive while the old one completes.
  const newer = deferred()
  c._start = async () => { c._ws = fresh; await newer.promise; throw Error('network failure') }
  const second = c.start('new')
  waiting.resolve()
  await first
  assert.equal(fresh.closed, false)
  assert.equal(c._ws, fresh)
  newer.resolve()
  await second
  assert.equal(fresh.closed, true)
  assert.equal(c._ws, undefined)
  assert.equal(c._closed, true)
  assert.equal(events.length, 1)
  assert.match(events[0][2], /network failure/)
})

test('relay socket is owned before open and a cancelled open cannot send or replace the active socket', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  class FakeWebSocket {
    static CONNECTING = 0
    static OPEN = 1
    static CLOSED = 3
    readyState = FakeWebSocket.CONNECTING
    sent = []
    close() { this.readyState = FakeWebSocket.CLOSED }
    send(data) { this.sent.push(data) }
  }
  globalThis.WebSocket = FakeWebSocket
  const { c, events } = setup()
  const pending = c.connectRelay({ uuid: 'relay', pk: new Uint8Array() }, c._attempt)
  const relay = c._ws
  assert.ok(relay)
  const raw = relay._websocket
  assert.equal(raw.readyState, FakeWebSocket.CONNECTING)
  c.close()
  assert.equal(raw.readyState, FakeWebSocket.CLOSED)
  const fresh = socket()
  c._closed = false
  c._ws = fresh
  // Simulate an already queued open callback delivered after local close.
  raw.onopen?.({})
  // Old Websock resolves on the queued callback; #485 rejects immediately
  // on close. The lifecycle guard must work with either implementation.
  await pending.catch(reason => { assert.equal(reason, '') })
  assert.equal(c._ws, fresh)
  assert.deepEqual(raw.sent, [])
  assert.deepEqual(fresh.sent, [])
  assert.deepEqual(events, [])
})

// Deterministic test-only Ed25519 signatures over the legacy IdPk wire
// payloads, generated independently of the TypeScript crypto helpers.
const rootKey = 'iojj3XQJ8ZX9UtstPLpdcspnCb8dlBIb83SIAbQPb1w='
const rootSigned = Uint8Array.from(Buffer.from('7070e866f8ca145d702d690a5a8dbe7ceb2e2fe998d951ff8ae2e437982f3f300dd59b8cf9ff317a908bead410db31e1673f47403fc1017a55b51abd072000060a047065657212208139770ea87d175f56a35466c34c7ecccb8d8a91b4ee37a25df60f5b8fc9b394', 'hex'))
const peerSigned = Uint8Array.from(Buffer.from('6728341b38c5052347d4b16d6b4c330bbe6c2475d1d4712f69d8b01d86f34708b66275229293f98d624871090802fb466b84f7b68c1b61f5d19d75eb4d66fb050a047065657212205dfedd3b6bd47f6fa28ee15d969d5bb0ea53774d488bdaf9df1c6e0124b3ef22', 'hex'))

test('current WSS handshake still verifies the peer and installs the legacy stream key', async (t) => {
  t.mock.method(globalThis.localStorage, 'getItem', name => name === 'key' ? rootKey : null)
  const { c } = setup()
  c._id = 'peer'
  const ws = socket(async () => ({ signed_id: { id: peerSigned } }))
  c._ws = ws
  assert.equal(await c.secure(rootSigned, ws, c._attempt), true)
  assert.equal(ws.sent.length, 1)
  assert.equal(ws.sent[0].public_key.asymmetric_value.length, 32)
  assert.equal(ws.sent[0].public_key.symmetric_value.length, 48)
  assert.equal(ws.key.length, 32)
  c.close()
})

test('verified handshake awaiting the old peer cannot install keys or send after reconnect', async (t) => {
  t.mock.method(globalThis.localStorage, 'getItem', name => name === 'key' ? rootKey : null)
  const { c } = setup()
  c._id = 'peer'
  const entered = deferred()
  const read = deferred()
  const old = socket(() => { entered.resolve(); return read.promise })
  c._ws = old
  const handshake = c.secure(rootSigned, old, c._attempt)
  await Promise.race([entered.promise, handshake.then(() => assert.fail('handshake stopped before peer read'))])
  c.close()
  const fresh = socket()
  c._closed = false
  c._ws = fresh
  read.resolve({ signed_id: { id: peerSigned } })
  await handshake
  assert.deepEqual(old.sent, [])
  assert.deepEqual(fresh.sent, [])
  assert.equal(old.key, undefined)
  assert.equal(fresh.key, undefined)
})

test('terminal attempt releases decoders and invalidates their generation', async () => {
  const { c, events } = setup()
  const ws = socket()
  const before = c._decoderGeneration
  let ogvCloses = 0
  let webCodecsCloses = 0
  c._start = async () => {
    c._ws = ws
    c._videoDecoder = { close() { ogvCloses++ } }
    c._webcodecs = { close() { webCodecsCloses++ } }
    throw Error('network failure')
  }
  await c.start('peer')
  assert.equal(ws.closed, true)
  assert.equal(c._closed, true)
  assert.equal(c._ws, undefined)
  assert.equal(c._hash, undefined)
  assert.equal(c._videoDecoder, undefined)
  assert.equal(c._webcodecs, undefined)
  assert.ok(c._decoderGeneration > before)
  assert.equal(ogvCloses, 1)
  assert.equal(webCodecsCloses, 1)
  assert.equal(events.length, 1)
  c.login('stale input')
  assert.deepEqual(ws.sent, [])
})

test('login before a current challenge cannot send stale credentials', () => {
  const { c, events } = setup()
  const ws = socket()
  c._ws = ws
  c.login('stale input')
  assert.deepEqual(ws.sent, [])
  assert.deepEqual(events, [])
})

test('permission notifications do not terminate the message loop; close reason does', async () => {
  const { c, events } = setup()
  const messages = [
    { misc: { permission_info: { permission: 0, enabled: false } } },
    ...[4, 5, 6, 7, 8, 99].map(permission => ({ misc: { permission_info: { permission, enabled: false } } })),
    { misc: { chat_message: { text: 'still connected' } } },
    { misc: { close_reason: 'peer closed' } },
  ]
  const ws = socket(async () => {
    assert.ok(messages.length, 'read after terminal close')
    return messages.shift()
  })
  c._ws = ws
  await c.msgLoop(ws, c._attempt)
  assert.deepEqual(events, [
    { name: 'permission', payload: { keyboard: false } },
    { name: 'chat_client_mode', payload: 'still connected' },
    ['error', 'Connection Error', 'peer closed'],
  ])
  assert.equal(messages.length, 0)
  assert.equal(ws.closed, true)
})

test('clipboard operation receives the lifetime of the originating attempt', async () => {
  const { c, events } = setup()
  const waiting = deferred()
  let isCurrent
  c._sink.copyToClipboard = (text, owns) => {
    assert.equal(text, 'old')
    isCurrent = owns
  }
  let reads = 0
  const ws = socket(() => ++reads === 1
    ? Promise.resolve({ clipboard: { content: new TextEncoder().encode('old') } })
    : waiting.promise)
  c._ws = ws
  const loop = c.msgLoop(ws, c._attempt)
  await Promise.resolve()
  assert.equal(isCurrent(), true)
  c.close()
  c._closed = false
  c._ws = socket()
  assert.equal(isCurrent(), false)
  waiting.resolve({ misc: { chat_message: { text: 'stale' } } })
  await loop
  assert.deepEqual(events, [{ name: 'clipboard', payload: 'old' }])
})

test('a reconnect starts a fresh keyframe-refresh throttle window', async (t) => {
  let now = 1_700_000_000_000
  t.mock.method(Date, 'now', () => now)
  const { c } = setup()
  const old = socket()
  c._ws = old
  c._requestRefresh()
  assert.equal(old.sent.length, 1)
  const fresh = socket()
  c._start = async () => { c._ws = fresh; c.sessionAttempt = c._attempt }
  await c.reconnect()
  c._requestRefresh()
  assert.equal(fresh.sent.length, 1, 'the first refresh of a new attempt must not inherit the old window')
})

test('within one attempt the refresh throttle survives duplicates, the 1s window and display switches', async (t) => {
  let now = 1_700_000_000_000
  t.mock.method(Date, 'now', () => now)
  const loaders = []
  globalThis.window.OGVLoader = { loadClass: (name, cb) => loaders.push(cb) }
  t.after(() => { delete globalThis.window.OGVLoader })
  const events = []
  const c = new Connection({ emit: e => events.push(e), msgbox() {} })
  const ws = socket()
  c._ws = ws
  c._requestRefresh()
  assert.equal(ws.sent.length, 1)
  c._requestRefresh()
  assert.equal(ws.sent.length, 1, 'a duplicate request inside the window stays throttled')
  now += 999
  c._requestRefresh()
  assert.equal(ws.sent.length, 1, 'still inside the 1s window')
  now += 1
  c._requestRefresh()
  assert.equal(ws.sent.length, 2, 'a request at the 1s boundary sends')
  const display = { display: 1, width: 1920, height: 1080 }
  assert.equal(c.handleMisc({ switch_display: display }), true)
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(loaders.length, 1)
  assert.deepEqual(events.filter(e => e.name === 'switch_display'), [{ name: 'switch_display', payload: display }])
  c._requestRefresh()
  assert.equal(ws.sent.length, 2, 'a display switch does not reset the within-attempt window')
})

test('a stale OGV loader callback from an old attempt cannot refresh the new session', async (t) => {
  const loaders = []
  globalThis.window.OGVLoader = { loadClass: (name, cb) => loaders.push(cb) }
  t.after(() => { delete globalThis.window.OGVLoader })
  const c = new Connection({ emit() {}, msgbox() {} })
  c._id = 'peer'
  const sockets = [socket(), socket()]
  const fresh = sockets[1]
  let starts = 0
  // Stub only the transport: start()/reconnect() still own the real attempt
  // bookkeeping, and the decoder load under test stays explicit below.
  c._start = async () => {
    c._ws = sockets[starts++]
    c.sessionAttempt = c._attempt
  }
  await c.start('peer')
  c.loadVideoDecoder()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(loaders.length, 1)
  await c.reconnect()
  c.loadVideoDecoder()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(loaders.length, 2)
  assert.equal(c._ws, fresh)
  let staleClosed = 0
  c._ogvAwaitingKey = true
  // Attempt A's loader resolves late: its generation is stale, so it must
  // neither install its decoder nor request a refresh on attempt B.
  loaders[0](() => Promise.resolve({ init(done) { done() }, close() { staleClosed++ } }))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(staleClosed, 1)
  assert.equal(c._videoDecoder, undefined)
  assert.equal(fresh.sent.length, 0)
  // The current attempt's loader still requests a refresh while awaiting a key.
  loaders[1](() => Promise.resolve({ init(done) { done() }, close() {} }))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(fresh.sent.length, 1)
})
