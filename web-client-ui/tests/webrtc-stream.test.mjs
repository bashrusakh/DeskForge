import test from 'node:test'
import assert from 'node:assert/strict'
import { WebRtcStream } from '../../api/resources/web/js/src/webrtc-stream.ts'

class Channel extends EventTarget {
  readyState = 'open'
  bufferedAmount = 0
  sent = []
  failAt = -1
  send(bytes) {
    if (this.sent.length === this.failAt) throw new Error('send failed')
    this.sent.push(bytes.slice())
    this.bufferedAmount += bytes.length
  }
  drain() {
    const previous = this.bufferedAmount
    this.bufferedAmount = 0
    if (previous > this.bufferedAmountLowThreshold) this.dispatchEvent(new Event('bufferedamountlow'))
  }
  input(...bytes) {
    this.dispatchEvent(new MessageEvent('message', { data: Uint8Array.from(bytes).buffer }))
  }
}

function setup(max = 1_000_000, sctp = 65_536) {
  const channel = new Channel(), messages = [], errors = []
  const peer = { sctp: { maxMessageSize: sctp }, closes: 0, close() { this.closes++ } }
  const stream = new WebRtcStream(peer, channel, max, bytes => messages.push(bytes), error => errors.push(error))
  return { stream, channel, peer, messages, errors }
}

function payload(length) {
  return Uint8Array.from({ length }, (_, i) => i % 251)
}

test('matches RustDesk fragment boundaries, including an empty logical message', async () => {
  for (const size of [0, 1, 59_999, 60_000, 60_001, 120_000]) {
    const { stream, channel } = setup()
    const data = payload(size)
    await stream.send(data)
    const expected = Math.max(1, Math.ceil(size / 60_000))
    assert.equal(channel.sent.length, expected)
    let offset = 0
    for (const [i, frame] of channel.sent.entries()) {
      assert.equal(frame[0], i === expected - 1 ? 0 : 1)
      assert.deepEqual(frame.subarray(1), data.subarray(offset, offset + 60_000))
      offset += frame.length - 1
    }
    assert.equal(offset, size)
    stream.close()
  }
})

test('honors a smaller negotiated SCTP message size and preserves native order', async () => {
  const { stream, channel } = setup(100, 4)
  await stream.send(Uint8Array.of(10, 11, 12, 13, 14))
  assert.deepEqual(channel.sent.map(x => [...x]), [[1,10,11,12], [0,13,14]])
  stream.close()
})

test('backpressure bounds the native buffer and serializes whole logical messages', async () => {
  const { stream, channel } = setup()
  const first = payload(480_001), second = Uint8Array.of(255, 254)
  let settled = false
  const a = stream.send(first).then(() => { settled = true })
  const b = stream.send(second)
  await Promise.resolve()
  assert.equal(settled, false)
  assert.equal(channel.sent.length, 4)
  assert.ok(channel.bufferedAmount <= 256 * 1024)
  while (channel.sent.length < 10) {
    const before = channel.sent.length
    channel.drain()
    assert.ok(channel.sent.length > before)
    assert.ok(channel.bufferedAmount <= 256 * 1024)
  }
  await Promise.all([a,b])
  assert.deepEqual(channel.sent.map(x => x[0]), [1,1,1,1,1,1,1,1,0,0])
  assert.deepEqual(channel.sent.at(-1), Uint8Array.of(0,255,254))
  assert.deepEqual(Buffer.concat(channel.sent.slice(0,-1).map(x => x.subarray(1))), Buffer.from(first))
  stream.close()
})

test('queue limits reject new writes without corrupting accepted messages', async () => {
  const { stream, channel, errors } = setup(300_000)
  const a = stream.send(payload(300_000))
  await assert.rejects(stream.send(Uint8Array.of(1)), /queue full/)
  await assert.rejects(stream.send(payload(300_001)), /too large/)
  channel.drain()
  await a
  await stream.send(Uint8Array.of(9))
  assert.deepEqual(channel.sent.at(-1), Uint8Array.of(0,9))
  assert.deepEqual(errors, [])
  stream.close()
})

test('bounded reassembly handles short fragments, exact limit and adjacent messages', () => {
  const { stream, channel, messages } = setup(5)
  channel.input(1,1)
  channel.input(1,2,3)
  channel.input(0,4,5)
  channel.input(1,6)
  channel.input(0)
  channel.input(1,7)
  channel.input(0,8,9)
  channel.input(0)
  channel.input(0,10)
  assert.deepEqual(messages.map(x => [...x]), [[1,2,3,4,5],[6],[7,8,9],[],[10]])
  stream.close()
})

test('single fragments remain zero-copy views on the event buffer', () => {
  const { stream, channel, messages } = setup()
  const frames = [Uint8Array.of(0, 7, 8, 9), Uint8Array.of(0)]
  for (const frame of frames) channel.dispatchEvent(new MessageEvent('message', { data: frame.buffer }))
  assert.equal(messages.length, frames.length)
  messages.forEach((message, i) => {
    assert.equal(message.buffer, frames[i].buffer)
    assert.equal(message.byteOffset, 1)
    assert.deepEqual(message, frames[i].subarray(1))
  })
  stream.close()
})

test('enforces the message bound on MORE fragments before retaining them', () => {
  const { stream, channel, peer, messages, errors } = setup(5)
  channel.input(1,1,2)
  channel.input(1,3,4)
  channel.input(1,5,6)
  assert.equal(messages.length, 0)
  assert.equal(errors.length, 1)
  assert.match(errors[0].message, /too large/)
  assert.equal(peer.closes, 1)
  channel.input(0,7)
  stream.close()
  assert.equal(messages.length, 0)
  assert.equal(errors.length, 1)
  assert.equal(peer.closes, 1)
})

test('channel close or error during a fragmented message fails once and discards partial data', () => {
  for (const ending of ['close', 'error']) {
    const { stream, channel, peer, messages, errors } = setup(10)
    channel.input(1,1,2)
    channel.dispatchEvent(new Event(ending))
    channel.input(0,3,4)
    stream.close()
    assert.equal(messages.length, 0)
    assert.equal(errors.length, 1)
    assert.match(errors[0].message, ending === 'close'
      ? /closed during fragmented message/
      : /channel error/)
    assert.equal(peer.closes, 1)
  }
})

test('malformed fragments and overflow terminate once and discard partial messages', () => {
  for (const invalid of [[], [1], [2,3], [0,4,5,6], [1,4,5,6], 'text', new Uint8Array(60_002).buffer]) {
    const { stream, channel, peer, messages, errors } = setup(5)
    channel.input(1,1,2,3)
    if (Array.isArray(invalid)) channel.input(...invalid)
    else channel.dispatchEvent(new MessageEvent('message', { data: invalid }))
    channel.input(0,4)
    channel.dispatchEvent(new Event('close'))
    assert.equal(peer.closes, 1)
    assert.equal(errors.length, 1)
    assert.deepEqual(messages, [])
    stream.close()
  }
})

test('send failure after a prefix closes the peer and rejects all pending writes', async () => {
  const { stream, channel, peer, errors } = setup()
  const a = stream.send(payload(480_001)), b = stream.send(Uint8Array.of(9))
  channel.failAt = 5
  const rejected = Promise.all([assert.rejects(a, /send failed/), assert.rejects(b, /send failed/)])
  channel.drain()
  await rejected
  await assert.rejects(stream.send(Uint8Array.of(7)), /not open/)
  channel.drain()
  assert.equal(channel.sent.length, 5)
  assert.equal(peer.closes, 1)
  assert.equal(errors.length, 1)
})

test('local cancellation and remote close release pending work without duplicate notification', async () => {
  for (const remote of [false,true]) {
    const { stream, channel, peer, errors } = setup()
    const a = stream.send(payload(480_001))
    const rejected = assert.rejects(a, /closed/)
    if (remote) channel.dispatchEvent(new Event('close'))
    else stream.close()
    await rejected
    channel.drain()
    stream.close()
    assert.equal(channel.sent.length, 4)
    assert.equal(peer.closes, 1)
    assert.equal(errors.length, remote ? 1 : 0)
  }
})

test('stalled writes time out even when new writes are queued', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { stream, peer, errors } = setup()
  const a = stream.send(payload(480_001))
  const rejected = assert.rejects(a, /timeout/)
  t.mock.timers.tick(6_000)
  const b = stream.send(Uint8Array.of(9))
  const rejected2 = assert.rejects(b, /timeout/)
  t.mock.timers.tick(6_000)
  await Promise.all([rejected,rejected2])
  assert.equal(peer.closes, 1)
  assert.equal(errors.length, 1)
})

test('empty messages also consume queue slots and a drained queue admits new work', async () => {
  const { stream, channel } = setup()
  channel.bufferedAmount = 256 * 1024
  const writes = Array.from({ length: 256 }, () => stream.send(new Uint8Array(0)))
  await assert.rejects(stream.send(new Uint8Array(0)), /queue full/)
  channel.drain()
  await Promise.all(writes)
  assert.equal(channel.sent.length, 256)
  assert.ok(channel.sent.every(frame => frame.length === 1 && frame[0] === 0))
  await stream.send(Uint8Array.of(42))
  assert.deepEqual(channel.sent.at(-1), Uint8Array.of(0,42))
  stream.close()
})
