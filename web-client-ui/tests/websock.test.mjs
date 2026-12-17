import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL, fileURLToPath } from 'node:url'
import { rolldown } from 'rolldown'

// Bundle the actual transport and its protobuf/crypto dependencies, as the
// browser build does. No real network or browser is needed for these tests.
const dir = mkdtempSync(join(tmpdir(), 'websock-test-'))
const outfile = join(dir, 'websock.mjs')
const bundle = await rolldown({ input: fileURLToPath(new URL('../../api/resources/web/js/src/websock.ts', import.meta.url)) })
try {
  await bundle.write({ file: outfile, format: 'esm' })
} finally {
  await bundle.close()
}
const { default: Websock } = await import(pathToFileURL(outfile).href)
test.after(() => rmSync(dir, { recursive: true, force: true }))

class FakeWebSocket {
  static CONNECTING = 0
  static OPEN = 1
  static CLOSED = 3
  readyState = FakeWebSocket.CONNECTING
  closeCalls = 0
  close() {
    this.closeCalls++
    this.readyState = FakeWebSocket.CLOSED
  }
  opened() {
    this.readyState = FakeWebSocket.OPEN
    this.onopen?.({})
  }
  remoteClose(event) {
    this.readyState = FakeWebSocket.CLOSED
    this.onclose?.(event)
  }
  packet(id) {
    // RendezvousMessage.register_peer (field 6), serial (field 2).
    // Use the currently vendored browser schema, not the future WebRTC schema.
    this.onmessage?.({ data: Uint8Array.of(0x32, 2, 0x10, id).buffer })
  }
}
globalThis.WebSocket = FakeWebSocket
globalThis.window = { ArrayBuffer }

async function opened() {
  const ws = new Websock('wss://example.test')
  const opening = ws.open()
  ws._websocket.opened()
  assert.equal(await opening, ws)
  return ws
}
const state = packet => packet.register_peer.serial

test('waiter and buffered packets preserve FIFO order', async () => {
  const ws = await opened()
  try {
    const read = ws.next()
    ws._websocket.packet(1)
    ws._websocket.packet(2)
    ws._websocket.packet(3)
    assert.equal(state(await read), 1)
    assert.equal(state(await ws.next()), 2)
    assert.equal(state(await ws.next()), 3)
  } finally { ws.close() }
})

test('read timeout releases reader and does not consume later packets', async () => {
  const ws = await opened()
  try {
    await assert.rejects(ws.next(5), reason => reason === 'Timeout')
    const read = ws.next()
    ws._websocket.packet(4)
    assert.equal(state(await read), 4)
  } finally { ws.close() }
})

test('only one outstanding reader is accepted', async () => {
  const ws = await opened()
  try {
    const read = ws.next()
    await assert.rejects(ws.next(), /Concurrent WebSocket read/)
    ws._websocket.packet(5)
    assert.equal(state(await read), 5)
  } finally { ws.close() }
})

test('remote close rejects a pending read and preserves buffered packets', async () => {
  const ws = await opened()
  const event = { type: 'close', code: 1006 }
  const read = ws.next()
  const rejected = assert.rejects(read, reason => reason === event)
  ws._websocket.remoteClose(event)
  await rejected
  ws.close()

  const buffered = await opened()
  buffered._websocket.packet(6)
  buffered._websocket.remoteClose(event)
  assert.equal(state(await buffered.next()), 6)
  await assert.rejects(buffered.next(), reason => reason === event)
  buffered.close()
})

test('local close cancels open and read immediately and is idempotent', async () => {
  const pending = new Websock('wss://example.test')
  const rejected = assert.rejects(pending.open(), reason => reason === '')
  pending.close()
  pending.close()
  await rejected
  assert.equal(pending._websocket.closeCalls, 1)
  pending._websocket.onopen?.({})
  await assert.rejects(pending.next(), reason => reason === '')

  const ws = await opened()
  const read = assert.rejects(ws.next(), reason => reason === '')
  ws.close()
  await read
  assert.equal(ws._websocket.closeCalls, 1)
})

test('open timeout and connection error close abandoned sockets', async () => {
  const timed = new Websock('wss://example.test')
  await assert.rejects(timed.open(5), reason => reason === 'Timeout')
  assert.equal(timed._websocket.closeCalls, 1)

  const failed = new Websock('wss://example.test')
  const rejected = assert.rejects(failed.open(), reason => reason === 'Failed to connect to rendezvous server')
  failed._websocket.onerror?.({ type: 'error' })
  await rejected
  assert.equal(failed._websocket.closeCalls, 1)
})

test('socket error after open rejects a pending read', async () => {
  const ws = await opened()
  const event = { type: 'error' }
  const rejected = assert.rejects(ws.next(), reason => reason === event)
  ws._websocket.onerror?.(event)
  await rejected
  ws.close()
})

test('a remote close cannot resurrect an already opened socket', async () => {
  const ws = await opened()
  const event = { type: 'close', code: 1006 }
  const receive = ws._websocket.onmessage
  ws._websocket.remoteClose(event)
  ws._websocket.onopen?.({})
  receive({ data: Uint8Array.of(0x32, 2, 0x10, 7).buffer })
  await assert.rejects(ws.open(), reason => reason === event)
  await assert.rejects(ws.next(), reason => reason === event)
  ws.close()
})

test('remote close during open settles the attempt and ignores a late open', async () => {
  const ws = new Websock('wss://example.test')
  const opening = assert.rejects(ws.open(), reason => reason === 'Reset by the peer')
  const event = { type: 'close', code: 1006 }
  ws._websocket.remoteClose(event)
  ws._websocket.onopen?.({})
  await opening
  await assert.rejects(ws.open(), reason => reason === event)
  ws.close()
})
