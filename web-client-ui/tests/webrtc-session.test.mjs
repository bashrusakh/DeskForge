import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { rolldown } from 'rolldown'

const dir = mkdtempSync(join(tmpdir(), 'webrtc-session-'))
test.after(() => rmSync(dir, {recursive: true, force: true}))
const bundle = await rolldown({ input: {
  fixture: fileURLToPath(new URL('./webrtc-handshake-fixtures.mjs', import.meta.url)),
  connection: fileURLToPath(new URL('../../api/resources/web/js/src/connection.ts', import.meta.url)),
} })
try { await bundle.write({dir, format: 'esm', entryFileNames: '[name].mjs', chunkFileNames: '[name]-[hash].mjs'}) }
finally { await bundle.close() }
globalThis.localStorage = {getItem: () => null, setItem() {}}
globalThis.location = {protocol: 'https:', hostname: 'example.test', host: 'example.test'}
globalThis.window = {ArrayBuffer}
const {WebRtcSession, Message, makeFixture, checkReply, WebRtcIdentityError} = await import(pathToFileURL(join(dir, 'fixture.mjs')).href)
const {default: Connection} = await import(pathToFileURL(join(dir, 'connection.mjs')).href)
const certificate = Uint8Array.of(1,2,3,4).buffer
const fingerprint = 'sha-256 ' + createHash('sha256').update(new Uint8Array(certificate)).digest('hex').match(/../g).join(':')
const f = await makeFixture(fingerprint)
const encode = value => Message.encode(Message.fromPartial(value)).finish()
class Peer extends EventTarget {
  connectionState = 'connected'
  sctp = {maxMessageSize: 65536, transport: {state: 'connected', getRemoteCertificates: () => [certificate]}}
  closes = 0
  close() { this.closes++; this.connectionState = 'closed'; this.dispatchEvent(new Event('connectionstatechange')) }
}
class Channel extends EventTarget {
  readyState = 'open'
  bufferedAmount = 0
  sent = []
  send(bytes) { this.sent.push(bytes.slice()) }
  receive(bytes, more = false) {
    const frame = new Uint8Array(bytes.length+1)
    frame[0] = Number(more)
    frame.set(bytes,1)
    this.dispatchEvent(new MessageEvent('message', {data:frame.buffer}))
  }
}
function setup() {
  const peer = new Peer(), channel = new Channel(), session = new WebRtcSession(peer,channel)
  return {peer,channel,session}
}
const auth = (session, first = f.signedPeerKey, current = () => true) =>
  session.authenticate('peer',f.serverKey,first,current)
const chat = text => ({misc: {chat_message: {text}}})
const sent = channel => channel.sent.map(frame => Message.decode(frame.subarray(1)))

test('first identity arriving before the consumer is preserved; application I/O requires authentication', async () => {
  const {peer,channel,session} = setup()
  session.sendMessage(chat('premature'))
  await assert.rejects(session.next(), /not authenticated/)
  channel.receive(f.firstMessage)
  await auth(session)
  assert.equal(channel.sent.length,1)
  checkReply(channel.sent[0].subarray(1))
  const read = session.next()
  channel.receive(encode(chat('host')))
  assert.equal((await read).misc.chat_message.text,'host')
  session.sendMessage(chat('client'))
  assert.equal(sent(channel)[1].misc.chat_message.text,'client')
  await assert.rejects(auth(session), /already started/)
  session.close()
  assert.equal(peer.closes,1)
})

test('identity failure rejects queued application messages without emitting a reply', async () => {
  const {peer,channel,session} = setup()
  channel.receive(await f.peerIdentity({id:'other'}))
  channel.receive(encode(chat('untrusted')))
  await assert.rejects(auth(session), WebRtcIdentityError)
  await assert.rejects(session.next(), WebRtcIdentityError)
  session.sendMessage(chat('blocked'))
  assert.equal(channel.sent.length,0)
  assert.equal(peer.closes,1)
})

test('handshake cancellation and timeout retire pending reads and prohibit late replies', async t => {
  t.mock.timers.enable({apis:['setTimeout']})
  for (const action of ['close','timeout','retired','remote failure']) {
    const {peer,channel,session} = setup()
    let current = true
    const pending = auth(session, f.signedPeerKey, () => current)
    const rejected = assert.rejects(pending)
    if (action === 'close') session.close()
    else if (action === 'timeout') t.mock.timers.tick(12_000)
    else if (action === 'remote failure') {
      peer.connectionState = 'failed'
      peer.dispatchEvent(new Event('connectionstatechange'))
    } else {
      channel.receive(f.firstMessage)
      current = false
    }
    await rejected
    channel.receive(f.firstMessage)
    assert.equal(channel.sent.length,0)
    assert.equal(peer.closes,1)
  }
})

test('send admission failure terminates the current read rather than dropping input silently', async () => {
  const {peer,channel,session} = setup()
  channel.receive(f.firstMessage)
  await auth(session)
  channel.bufferedAmount = 256*1024
  const read = assert.rejects(session.next(), /queue full/)
  for (let i=0;i<257;i++) session.sendMessage(chat('input'))
  await read
  assert.equal(peer.closes,1)
  assert.equal(channel.sent.length,1)
})

test('malformed messages and receive overflow fail closed', async () => {
  for (const overflow of [false,true]) {
    const {peer,channel,session} = setup()
    channel.receive(f.firstMessage)
    await auth(session)
    if (overflow) {
      for (let i=0;i<1025;i++) channel.receive(new Uint8Array())
    } else channel.receive(Uint8Array.of(0x1a,0x7f))
    await assert.rejects(session.next())
    assert.equal(peer.closes,1)
  }
})

test('Connection uses its existing message loop for an authenticated WebRTC attempt', async t => {
  t.mock.method(globalThis.localStorage,'getItem', name => name === 'key' ? Buffer.from(f.serverKey).toString('base64') : null)
  const {peer,channel,session} = setup()
  const events = []
  const audio = [], video = []
  const context = { id: 'peer', options: {}, secure: false, established: false,
    sink: {emit: event => events.push(event), msgbox: (...args) => events.push(args),
      playAudio: bytes => audio.push([...bytes])} }
  context.password = Uint8Array.of(7,8,9)
  const c = new Connection(context)
  c.handleVideoFrame = frame => video.push(frame.display)
  c._start = async attempt => {
    await c.connectWebRtc(session,f.signedPeerKey,attempt,false)
  }
  const done = c.start()
  assert.equal(c._ws,session)
  c.refresh()
  assert.equal(channel.sent.length,0)
  channel.receive(f.firstMessage)
  channel.receive(encode({hash:{salt:'salt',challenge:'challenge'}}))
  channel.receive(encode({video_frame:{display:2}}))
  channel.receive(encode({audio_frame:{data:Uint8Array.of(1,2)}}))
  channel.receive(encode({misc:{permission_info:{permission:0,enabled:false}}}))
  channel.receive(encode(chat('host')))
  channel.receive(encode({misc:{close_reason:'done'}}))
  await done
  assert.deepEqual(events,[
    {name:'connection_ready',payload:{secure:true,direct:false}},
    {name:'permission',payload:{keyboard:false}},
    {name:'chat_client_mode',payload:'host'},
    ['error','Connection Error','done'],
  ])
  checkReply(channel.sent[0].subarray(1))
  const login = sent(channel)[1].login_request
  assert.equal(login.username,'peer')
  assert.deepEqual(Buffer.from(login.password),createHash('sha256').update(Uint8Array.of(7,8,9)).update('challenge').digest())
  assert.deepEqual(video,[2])
  assert.deepEqual(audio,[[1,2]])
  assert.equal(peer.closes,1)
  assert.equal(c._ws,undefined)
})

test('a fresh attempt retires the previous WebRTC authentication', async () => {
  const {peer,channel,session} = setup()
  const events = []
  const context = { id: 'peer', options: {}, secure: false, established: false,
    sink: {emit:e=>events.push(e), msgbox:(...a)=>events.push(a)} }
  const first = new Connection(context)
  first._start = async attempt => { await first.connectWebRtc(session,f.signedPeerKey,attempt,true) }
  const started = first.start()
  first.close()
  let release
  const replacement = {close() {},sendMessage() {assert.fail('stale write')}}
  const second = new Connection(context)
  second._start = async () => { second._ws=replacement; await new Promise(resolve => { release=resolve }) }
  const secondDone = second.start()
  channel.receive(f.firstMessage)
  await started
  assert.equal(second._ws,replacement)
  assert.deepEqual(events,[])
  assert.equal(channel.sent.length,0)
  assert.equal(peer.closes,1)
  release()
  await secondDone
})

test('a replaced transport cannot report errors or close its successor in the same attempt', async t => {
  t.mock.method(globalThis.localStorage,'getItem', name => name === 'key' ? Buffer.from(f.serverKey).toString('base64') : null)
  for (const ready of [false,true]) {
    const a=setup(), b=setup(), events=[]
    const context = { id: 'peer', options: {}, secure: false, established: false,
      sink: {emit:e=>events.push(e), msgbox:(...args)=>events.push(args)} }
    const c=new Connection(context)
    c._start=async attempt=>{ await c.connectWebRtc(a.session,f.signedPeerKey,attempt,true) }
    const first=c.start()
    if (ready) {
      a.channel.receive(f.firstMessage)
      while (!events.length) await new Promise(setImmediate)
    }
    const second=c.connectWebRtc(b.session,f.signedPeerKey,c._attempt,false)
    await first
    assert.equal(c._ws,b.session)
    assert.equal(a.peer.closes,1)
    assert.equal(b.peer.closes,0)
    b.channel.receive(f.firstMessage)
    b.channel.receive(encode(chat('replacement')))
    b.channel.receive(encode({misc:{close_reason:'done'}}))
    await second
    assert.deepEqual(events.slice(ready?1:0),[
      {name:'connection_ready',payload:{secure:true,direct:false}},
      {name:'chat_client_mode',payload:'replacement'},
      ['error','Connection Error','done'],
    ])
    assert.equal(b.peer.closes,1)
  }
})

test('orderly remote close drains complete messages; local close and faults discard them', async () => {
  for (const ending of ['remote','local','error','partial']) {
    const {peer,channel,session}=setup()
    channel.receive(f.firstMessage)
    await auth(session)
    channel.receive(encode(chat('first')))
    channel.receive(encode(chat('second')))
    if (ending==='partial') channel.receive(Uint8Array.of(1),true)
    if (ending==='local') session.close()
    else channel.dispatchEvent(new Event(ending==='error'?'error':'close'))
    if (ending==='remote') {
      assert.equal((await session.next()).misc.chat_message.text,'first')
      assert.equal((await session.next()).misc.chat_message.text,'second')
    }
    await assert.rejects(session.next())
    session.close()
    assert.equal(peer.closes,1)
  }
  const {channel,session}=setup()
  channel.receive(f.firstMessage)
  await auth(session)
  const pending=session.next()
  channel.receive(encode(chat('delivered')))
  channel.dispatchEvent(new Event('close'))
  assert.equal((await pending).misc.chat_message.text,'delivered')
  await assert.rejects(session.next(),/channel closed/)
})

test('fragmented receive charges backing capacity, reclaims it on read and fails closed on overflow', async () => {
  const {peer,channel,session}=setup()
  channel.receive(f.firstMessage)
  await auth(session)
  const size=17*1024*1024
  const packet=encode({clipboard:{content:new Uint8Array(size)}})
  const deliver=()=>{
    for(let offset=0;offset<packet.length;offset+=60000){
      const end=Math.min(offset+60000,packet.length)
      channel.receive(packet.subarray(offset,end),end<packet.length)
    }
  }
  deliver(); deliver()
  assert.equal(peer.closes,0)
  assert.equal((await session.next()).clipboard.content.byteLength,size)
  deliver()
  assert.equal(peer.closes,0)
  deliver()
  assert.equal(peer.closes,0)
  // Three queued logical payloads fit 64 MiB; the fourth overflows.
  deliver()
  assert.equal(peer.closes,1)
  await assert.rejects(session.next(),/queue overflow/)
})

test('WebRtcSession transport stats stay nullable on missing, failed and closed peers', async () => {
  const { peer, session } = setup()
  assert.equal(await session.getTransportStats(), null)
  peer.getStats = async () => { throw new Error('stats unavailable') }
  assert.equal(await session.getTransportStats(), null)
  peer.getStats = async () => new Map([
    ['transport', { type: 'transport', selectedCandidatePairId: 'pair', bytesSent: 10, bytesReceived: 20, packetsSent: 1, packetsReceived: 2 }],
    ['pair', { type: 'candidate-pair', currentRoundTripTime: 0.02, availableOutgoingBitrate: 64000, localCandidateId: 'local', remoteCandidateId: 'remote' }],
    ['local', { type: 'local-candidate', candidateType: 'host' }],
    ['remote', { type: 'remote-candidate', candidateType: 'srflx' }],
    ['channel', { type: 'data-channel', messagesSent: 3, messagesReceived: 4, bytesSent: 5, bytesReceived: 6 }],
  ])
  const stats = await session.getTransportStats()
  assert.equal(stats.candidatePair.rttMs, 20)
  assert.equal(stats.candidatePair.availableOutgoingBitrateBps, 64000)
  assert.equal(stats.transport.bytesSent, 10)
  assert.equal(stats.dataChannel.messagesReceived, 4)
  session.close()
  assert.equal(await session.getTransportStats(), null)
})

test('Connection transport stats getter is nullable and read-only', async () => {
  const context = { id: 'peer', options: {}, secure: false, established: false,
    sink: { emit() {}, msgbox() {} } }
  const c = new Connection(context)
  assert.equal(await c.getTransportStats(), null)
  const stats = { candidatePair: null, transport: null, dataChannel: null }
  c._ws = { next: async () => ({}), sendMessage() {}, close() {}, getTransportStats: async () => stats }
  assert.equal(await c.getTransportStats(), stats)
  c._ws.getTransportStats = async () => { throw new Error('closed') }
  assert.equal(await c.getTransportStats(), null)
  c.close()
  assert.equal(await c.getTransportStats(), null)
})
