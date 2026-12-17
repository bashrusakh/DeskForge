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
const bundle = await rolldown({ input: {
  websock: fileURLToPath(new URL('../../api/resources/web/js/src/websock.ts', import.meta.url)),
  crypto: fileURLToPath(new URL('../../api/resources/web/js/src/crypto.ts', import.meta.url)),
} })
try {
  await bundle.write({ dir, format: 'esm', entryFileNames: '[name].mjs', chunkFileNames: '[name]-[hash].mjs' })
} finally {
  await bundle.close()
}
const { default: Websock } = await import(pathToFileURL(outfile).href)
const { verify, genSecretKey } = await import(pathToFileURL(join(dir, 'crypto.mjs')).href)
test.after(() => rmSync(dir, { recursive: true, force: true }))

class FakeWebSocket {
  static CONNECTING = 0
  static OPEN = 1
  static CLOSED = 3
  readyState = FakeWebSocket.CONNECTING
  closeCalls = 0
  sent = []
  send(data) { this.sent.push(data) }
  receive(data) { this.onmessage?.({ data }) }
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

async function opened(isRendezvous = true) {
  const ws = new Websock('wss://example.test', isRendezvous)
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

test('idle reads use only one deadline and arrival cancels it', async (t) => {
  const ws = await opened()
  try {
    const timeout = t.mock.method(globalThis, 'setTimeout')
    const clear = t.mock.method(globalThis, 'clearTimeout')
    const read = ws.next()
    assert.equal(timeout.mock.callCount(), 1)
    assert.equal(timeout.mock.calls[0].arguments[1], 12000)
    ws._websocket.packet(9)
    assert.equal(state(await read), 9)
    assert.equal(clear.mock.callCount(), 1)
    assert.equal(clear.mock.calls[0].arguments[0], timeout.mock.calls[0].result)
    await new Promise(setImmediate)
    assert.equal(timeout.mock.callCount(), 1)
  } finally { ws.close() }
})

test('full queue drains and wraps without reordering or losing capacity', async () => {
  const ws = await opened()
  try {
    for (let i = 0; i < 1024; i++) ws._websocket.packet(i % 127)
    for (let i = 0; i < 700; i++) {
      assert.equal(state(await ws.next()), i % 127)
      ws._websocket.packet((1024 + i) % 127)
    }
    for (let i = 700; i < 1724; i++) assert.equal(state(await ws.next()), i % 127)
    const read = ws.next()
    ws._websocket.packet(42)
    assert.equal(state(await read), 42)
  } finally { ws.close() }
})

test('count overflow of tiny messages terminates the socket, clears its queue and ignores late events', async () => {
  const ws = await opened()
  const raw = ws._websocket
  const receive = raw.onmessage
  const errors = []
  ws.on('error', error => errors.push(error))
  for (let i = 0; i < 1024; i++) raw.receive(new ArrayBuffer(0))
  assert.equal(raw.closeCalls, 0)
  raw.receive(new ArrayBuffer(0))
  assert.equal(raw.closeCalls, 1)
  assert.equal(errors.length, 1)
  receive({ data: Uint8Array.of(0x32, 2, 0x10, 7).buffer })
  await assert.rejects(ws.next(), reason => reason === errors[0] && /queue overflow/.test(reason.message))
  await assert.rejects(ws.open(), reason => reason === errors[0])
  ws.close()
  assert.equal(raw.closeCalls, 1)
})

test('byte budget admits large valid relay messages, is reclaimed on dequeue and fails closed on overflow', async () => {
  const ws = await opened(false)
  const raw = ws._websocket
  try {
    // Real protobuf bytes, with a large Clipboard payload rather than a parser stub.
    ws.sendMessage({ clipboard: { content: new Uint8Array(8 * 1024 * 1024) } })
    const encoded = raw.sent.pop()
    const wire = encoded.buffer.slice(encoded.byteOffset, encoded.byteOffset + encoded.byteLength)
    const capacity = Math.floor(64 * 1024 * 1024 / wire.byteLength)
    assert.ok(capacity > 1 && capacity < 1024)
    for (let i = 0; i < capacity; i++) raw.receive(wire)
    assert.equal(raw.closeCalls, 0)
    assert.equal((await ws.next()).clipboard.content.byteLength, 8 * 1024 * 1024)
    raw.receive(wire)
    assert.equal(raw.closeCalls, 0)
    raw.receive(wire)
    assert.equal(raw.closeCalls, 1)
    await assert.rejects(ws.next(), /receive queue overflow/)
  } finally { ws.close() }
})

async function transportKey() {
  // Valid Ed25519-signed peer identity used by the existing handshake fixture.
  const key = 'iojj3XQJ8ZX9UtstPLpdcspnCb8dlBIb83SIAbQPb1w='
  const signed = Uint8Array.from(Buffer.from('7070e866f8ca145d702d690a5a8dbe7ceb2e2fe998d951ff8ae2e437982f3f300dd59b8cf9ff317a908bead410db31e1673f47403fc1017a55b51abd072000060a047065657212208139770ea87d175f56a35466c34c7ecccb8d8a91b4ee37a25df60f5b8fc9b394', 'hex'))
  await verify(signed, key)
  return genSecretKey()
}

test('queued plaintext survives key installation and encrypted relay messages preserve nonce order', async () => {
  const secret = await transportKey()
  const sender = await opened(false)
  const ws = await opened(false)
  const deliver = text => {
    sender.sendMessage({ misc: { chat_message: { text } } })
    const data = sender._websocket.sent.pop()
    ws._websocket.receive(data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength))
  }
  const text = packet => packet.misc.chat_message.text
  try {
    deliver('plaintext')
    sender.setSecretKey(secret)
    ws.setSecretKey(secret)
    deliver('first encrypted')
    deliver('second encrypted')
    assert.equal(text(await ws.next()), 'plaintext')
    assert.equal(text(await ws.next()), 'first encrypted')
    assert.equal(text(await ws.next()), 'second encrypted')
    const read = ws.next()
    deliver('third encrypted')
    assert.equal(text(await read), 'third encrypted')
    for (let i = 0; i < 1024; i++) deliver('queued encrypted')
    assert.equal(ws._websocket.closeCalls, 0)
    deliver('overflow')
    assert.equal(ws._websocket.closeCalls, 1)
    await assert.rejects(ws.next(), /receive queue overflow/)
  } finally { sender.close(); ws.close() }
})

test('local close discards queued packets and retired callbacks cannot fill the queue again', async () => {
  const ws = await opened()
  const raw = ws._websocket
  const receive = raw.onmessage
  raw.packet(1)
  ws.close()
  receive({ data: Uint8Array.of(0x32, 2, 0x10, 2).buffer })
  await assert.rejects(ws.next(), reason => reason === '')
})

test('invalid protobuf rejects both immediate and buffered reads without continuing the stream', async () => {
  for (const waiting of [true, false]) {
    const ws = await opened(false)
    try {
      const read = waiting ? assert.rejects(ws.next()) : undefined
      ws._websocket.receive(Uint8Array.of(0x1a, 0x7f).buffer)
      if (waiting) await read
      else await assert.rejects(ws.next())
      assert.equal(ws._websocket.closeCalls, 1)
      await assert.rejects(ws.next())
    } finally { ws.close() }
  }
})

test('authentication failure clears queued data and rejects pending reads without accepting later ciphertext', async () => {
  for (const waiting of [true, false]) {
    const secret = await transportKey()
    const sender = await opened(false)
    const ws = await opened(false)
    try {
      sender.setSecretKey(secret)
      ws.setSecretKey(secret)
      const raw = ws._websocket
      const receive = raw.onmessage
      const errors = []
      ws.on('error', error => errors.push(error))
      const packet = text => {
        sender.sendMessage({ misc: { chat_message: { text } } })
        const data = sender._websocket.sent.pop()
        return data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength)
      }
      if (!waiting) raw.receive(packet('queued'))
      const read = waiting ? assert.rejects(ws.next(), reason => reason === errors[0] && reason instanceof Error) : undefined
      const tampered = packet('corrupted')
      new Uint8Array(tampered)[0] ^= 1
      raw.receive(tampered)
      assert.equal(raw.closeCalls, 1)
      assert.equal(errors.length, 1)
      if (read) await read
      receive({ data: packet('late valid ciphertext') })
      await assert.rejects(ws.next(), reason => reason === errors[0] && reason instanceof Error)
      await assert.rejects(ws.open(), reason => reason === errors[0])
    } finally { sender.close(); ws.close() }
  }
})

test('paired WSS queue benchmark', {skip: !process.env.DESKFORGE_WSS_BENCH_BASE}, async () => {
  const {execFileSync} = await import('node:child_process')
  const base = process.env.DESKFORGE_WSS_BENCH_BASE
  assert.match(base,/^[0-9a-f]{40}$/)
  const root = fileURLToPath(new URL('../../',import.meta.url))
  const path = 'api/resources/web/js/src/websock.ts'
  const source = execFileSync('git',['show',base+':'+path],{cwd:root,encoding:'utf8'})
  const input = join(root,path), baseDir = join(dir,'base'), out = join(baseDir,'websock.mjs')
  let loaded = false
  const build = await rolldown({input:{websock:input,crypto:fileURLToPath(new URL('../../api/resources/web/js/src/crypto.ts',import.meta.url))},plugins:[{
    name:'exact-base-websocket', load(id) {if (id === input) {loaded = true; return source}},
  }]})
  try { await build.write({dir:baseDir,format:'esm',entryFileNames:'[name].mjs',chunkFileNames:'[name]-[hash].mjs'}) } finally {await build.close()}
  assert.ok(loaded,'exact base source was used')
  // Each sample has an independent heap, JIT warmup and identical workload.
  const worker = join(dir,'wss-bench-worker.mjs')
  const {writeFileSync} = await import('node:fs')
  writeFileSync(worker, `
    import assert from 'node:assert/strict'
    import {pathToFileURL} from 'node:url'
    ${FakeWebSocket.toString()}
    globalThis.WebSocket = FakeWebSocket
    globalThis.window = {ArrayBuffer}
    const [module,cryptoModule,mode,trial,scenario] = process.argv.slice(2)
    const {default:Socket} = await import(pathToFileURL(module).href)
    const ws = new Socket('wss://example.test',false)
    const opening = ws.open()
    ws._websocket.opened()
    await opening
    const {verify,genSecretKey}=await import(pathToFileURL(cryptoModule).href)
    ${transportKey.toString()}
    const secret=scenario==='encrypted' ? await transportKey() : undefined
    const sender=new Socket('wss://example.test',false)
    if(secret) sender.setSecretKey(secret)
    const packets=[]
    for(let n=0;n<64;n++){
      sender.sendMessage({clipboard:{content:new Uint8Array(64*1024)}})
      sender.sendMessage({misc:{chat_message:{text:'control'}}})
    }
    sender.sendMessage({misc:{chat_message:{text:'control'}}})
    packets.push(...sender._websocket.sent)
    sender.close()
    let bytes=0, frames=0
    const deliver = packet => {
      ws._websocket.receive(packet.slice().buffer)
      bytes += packet.byteLength
      frames++
    }
    const batch = async () => {
      // Replay one valid nonce sequence per synthetic batch; encryption of fixtures is outside timing.
      if(secret) ws.setSecretKey(secret)
      for(let i=0;i<128;i++) deliver(packets[i])
      for(let i=0;i<64;i++){
        assert.equal((await ws.next()).clipboard.content.byteLength,64*1024)
        assert.equal((await ws.next()).misc.chat_message.text,'control')
      }
      const pending=ws.next()
      deliver(packets[128])
      assert.equal((await pending).misc.chat_message.text,'control')
    }
    try {
      const warmup=performance.now()+2000
      do {await batch()} while(performance.now()<warmup)
      global.gc()
      bytes=0;frames=0
      const rssStart=process.memoryUsage.rss()
      let peakRss=rssStart
      const cpu=process.cpuUsage(),start=performance.now()
      do {
        await batch()
        peakRss=Math.max(peakRss,process.memoryUsage.rss())
      } while(performance.now()-start<5000)
      const elapsedMs=performance.now()-start
      const usage=process.cpuUsage(cpu)
      assert.equal(frames%129,0)
      console.log(JSON.stringify({mode,scenario,trial:Number(trial),elapsedMs,
        cpuMs:(usage.user+usage.system)/1000,peakRss,peakRssGrowth:peakRss-rssStart,
        bytes,frames,mibPerSecond:bytes/1048576/(elapsedMs/1000),
        messagesPerSecond:frames/(elapsedMs/1000)}))
    } finally {ws.close()}
  `)
  const variants = [[out,join(baseDir,'crypto.mjs'),'base'],[outfile,join(dir,'crypto.mjs'),'candidate']]
  for(const scenario of ['plaintext','encrypted']) {
    for(let trial=1;trial<=10;trial++) {
      for(const [module,cryptoModule,mode] of (trial%2 ? variants : [...variants].reverse())) {
        const result=execFileSync(process.execPath,['--expose-gc',worker,module,cryptoModule,mode,String(trial),scenario],{encoding:'utf8',timeout:60000})
        console.log('WSS_QUEUE_METRIC '+result.trim())
      }
    }
  }
})
