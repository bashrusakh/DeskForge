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
  return { sent: [], closed: false, next, sendMessage(msg) { this.sent.push(msg) }, close() { this.closed = true } }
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
