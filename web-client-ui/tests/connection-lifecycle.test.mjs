import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL, fileURLToPath } from 'node:url'
import { rolldown } from 'rolldown'
import { challengeResponse, credentialHash } from '../../api/resources/web/js/src/password.ts'
import { ImageQuality } from '../../api/resources/web/js/src/message.ts'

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

const flush = async (rounds = 5) => {
  for (let i = 0; i < rounds; i++) await new Promise(resolve => setImmediate(resolve))
}

function deferred() {
  let resolve
  const promise = new Promise(r => { resolve = r })
  return { promise, resolve }
}

// One session context shared by the attempts a test creates, plus the sink's
// recorded events. Reuse is modelled as a fresh Connection over the same
// context, never as reopening a closed attempt.
function makeContext(overrides = {}) {
  const events = []
  const context = {
    id: 'peer',
    options: {},
    sink: { emit: e => events.push(e), msgbox: (...args) => events.push(args) },
    secure: false,
    established: false,
    ...overrides,
  }
  return { context, events }
}

function setup() {
  const { context, events } = makeContext()
  const c = new Connection(context)
  c.loadVideoDecoder = () => {}
  return { c, context, events }
}

function socket(next = async () => { throw Error('unexpected read') }) {
  return { sent: [], closed: false, next, sendMessage(msg) { this.sent.push(msg) }, setSecretKey(key) { this.key = key }, close() { this.closed = true } }
}

// One attempt fed a hash challenge; the read after it ends so the loop stops.
async function hashAttempt(context, hash) {
  let delivered = false
  const ws = socket(async () => {
    if (delivered) throw Error('unexpected read')
    delivered = true
    return { hash }
  })
  const c = new Connection(context)
  c.loadVideoDecoder = () => {}
  c._ws = ws
  void c.msgLoop(ws, c._attempt).catch(() => {})
  await flush()
  return { c, ws }
}

test('a late read from a closed attempt cannot update or send', async () => {
  const { c, events } = setup()
  const read = deferred()
  const old = socket(() => read.promise)
  c._ws = old
  const loop = c.msgLoop(old, c._attempt)
  c.close()
  read.resolve({ hash: { salt: 'stale', challenge: 'stale' } })
  await loop
  assert.equal(c._hash, undefined)
  assert.deepEqual(events, [])
  assert.deepEqual(old.sent, [])
})

test('a stale handshake is ignored before any socket I/O', async () => {
  const { c } = setup()
  const old = socket()
  const attempt = c._attempt
  c._ws = old
  c.close()
  await c.secure(undefined, old, attempt)
  assert.deepEqual(old.sent, [])
})

test('delayed OS-password input is cancelled by close()', async () => {
  const { c } = setup()
  const old = socket()
  c._ws = old
  c.inputMouse = (...args) => c._ws.sendMessage({ mouse: args })
  const pending = c.inputOsPassword('test-password')
  assert.equal(old.sent.length, 1)
  c.close()
  await pending
  assert.equal(old.sent.length, 1, 'no delayed key event after close')
})

test('a closed attempt is terminal: it starts once and never reopens', async () => {
  const { c } = setup()
  c._start = async () => {}
  await c.start()
  await assert.rejects(() => c.start(), /already started/)
  c.close()
  c.close()
  assert.equal(c._closed, true)
  await assert.rejects(() => c.start(), /already started/)
})

test('a completed old attempt cannot close or report into its successor', async () => {
  const { context, events } = makeContext()
  const waiting = deferred()
  const old = socket()
  const first = new Connection(context)
  first.loadVideoDecoder = () => {}
  first._start = async () => { first._ws = old; await waiting.promise }
  const firstDone = first.start()
  first.close()
  const fresh = socket()
  const newer = deferred()
  const second = new Connection(context)
  second.loadVideoDecoder = () => {}
  second._start = async () => {
    second._ws = fresh
    await newer.promise
    throw Error('network failure')
  }
  const secondDone = second.start()
  waiting.resolve()
  await firstDone
  assert.equal(fresh.closed, false, 'the old attempt never closes the new socket')
  assert.equal(second._ws, fresh)
  newer.resolve()
  await secondDone
  assert.equal(fresh.closed, true)
  assert.equal(second._ws, undefined)
  assert.equal(second._closed, true)
  assert.equal(events.length, 1)
  assert.match(events[0][2], /network failure/)
})

test('relay socket is owned before open and a cancelled open cannot send', async (t) => {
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
  // Simulate an already queued open callback delivered after local close.
  raw.onopen?.({})
  // Old Websock resolves on the queued callback; #485 rejects immediately
  // on close. The lifecycle guard must work with either implementation.
  await pending.catch(reason => { assert.equal(reason, '') })
  assert.equal(c._ws, undefined)
  assert.deepEqual(raw.sent, [])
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
  const ws = socket(async () => ({ signed_id: { id: peerSigned } }))
  c._ws = ws
  assert.equal(await c.secure(rootSigned, ws, c._attempt), true)
  assert.equal(ws.sent.length, 1)
  assert.equal(ws.sent[0].public_key.asymmetric_value.length, 32)
  assert.equal(ws.sent[0].public_key.symmetric_value.length, 48)
  assert.equal(ws.key.length, 32)
  c.close()
})

test('verified handshake awaiting the old peer cannot install keys or send after close', async (t) => {
  t.mock.method(globalThis.localStorage, 'getItem', name => name === 'key' ? rootKey : null)
  const { c } = setup()
  const entered = deferred()
  const read = deferred()
  const old = socket(() => { entered.resolve(); return read.promise })
  c._ws = old
  const handshake = c.secure(rootSigned, old, c._attempt)
  await Promise.race([entered.promise, handshake.then(() => assert.fail('handshake stopped before peer read'))])
  c.close()
  read.resolve({ signed_id: { id: peerSigned } })
  await handshake
  assert.deepEqual(old.sent, [])
  assert.equal(old.key, undefined)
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
  await c.start()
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
  c.context.sink.copyToClipboard = (text, owns) => {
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
  assert.equal(isCurrent(), false)
  waiting.resolve({ misc: { chat_message: { text: 'stale' } } })
  await loop
  assert.deepEqual(events, [{ name: 'clipboard', payload: 'old' }])
})

test('a fresh attempt starts a fresh keyframe-refresh throttle window', async (t) => {
  let now = 1_700_000_000_000
  t.mock.method(Date, 'now', () => now)
  const { context } = makeContext()
  const first = new Connection(context)
  first.loadVideoDecoder = () => {}
  const old = socket()
  first._ws = old
  first._requestRefresh()
  assert.equal(old.sent.length, 1)
  first.close()
  const second = new Connection(context)
  second.loadVideoDecoder = () => {}
  const fresh = socket()
  second._ws = fresh
  second._requestRefresh()
  assert.equal(fresh.sent.length, 1, 'the first refresh of a new attempt must not inherit the old window')
})

test('within one attempt the refresh throttle survives duplicates, the 1s window and display switches', async (t) => {
  let now = 1_700_000_000_000
  t.mock.method(Date, 'now', () => now)
  const loaders = []
  globalThis.window.OGVLoader = { loadClass: (name, cb) => loaders.push(cb) }
  t.after(() => { delete globalThis.window.OGVLoader })
  const { context, events } = makeContext()
  const c = new Connection(context)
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

test('a stale OGV loader callback from the same attempt cannot install or refresh', async (t) => {
  const loaders = []
  globalThis.window.OGVLoader = { loadClass: (name, cb) => loaders.push(cb) }
  t.after(() => { delete globalThis.window.OGVLoader })
  const { context } = makeContext()
  const c = new Connection(context)
  const ws = socket()
  c._ws = ws
  c.loadVideoDecoder()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(loaders.length, 1)
  // A display switch retires the first decoder generation.
  c.loadVideoDecoder()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(loaders.length, 2)
  let staleClosed = 0
  c._ogvAwaitingKey = true
  loaders[0](() => Promise.resolve({ init(done) { done() }, close() { staleClosed++ } }))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(staleClosed, 1, 'the stale loader closes its decoder')
  assert.equal(c._videoDecoder, undefined, 'and never installs it')
  assert.equal(ws.sent.length, 0, 'nor requests a refresh')
  // The current attempt's loader still requests a refresh while awaiting a key.
  loaders[1](() => Promise.resolve({ init(done) { done() }, close() {} }))
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(ws.sent.length, 1)
})

test('an unsaved password survives a retry: no new prompt and the same challenge response', async () => {
  const { context, events } = makeContext()
  const hash = { salt: 'salt', challenge: 'challenge' }
  const prompts = () => events.filter(e => Array.isArray(e) && e[0] === 'input-password')
  const lastLogin = ws => ws.sent.filter(m => m.login_request).at(-1).login_request

  const first = await hashAttempt(context, hash)
  assert.equal(prompts().length, 1, 'the first attempt asks for the password')
  first.c.login('secret')
  const firstLogin = lastLogin(first.ws)
  assert.ok(context.password?.length, 'the typed password is kept on the context')
  first.c.close()

  const second = await hashAttempt(context, hash)
  assert.equal(prompts().length, 1, 'the retry is not prompted again')
  assert.deepEqual(lastLogin(second.ws).password, firstLogin.password,
    'the same stored hash answers the same challenge')
  second.c.close()
})

test('a retry attempt over the same context resolves and sends the live-only override', async () => {
  const { context } = makeContext({ options: { 'image-quality': 'best' } })
  const first = new Connection(context)
  first.setImageQuality('low', false)
  first.close()
  assert.equal(context.imageQualityOverride, 'low')
  const { c, ws } = await hashAttempt(context, { salt: 'salt', challenge: 'challenge' })
  assert.equal(c.getImageQuality(), 'low')
  const option = c.getOptionMessage()
  assert.equal(option.image_quality, ImageQuality.Low)
  assert.equal(option.custom_fps, 15)
  const login = ws.sent.filter(m => m.login_request).at(-1).login_request
  assert.equal(login.option.image_quality, ImageQuality.Low)
  assert.equal(login.option.custom_fps, 15)
  c.setImageQuality('best', false)
  assert.equal(c.getImageQuality(), 'best')
  assert.equal(context.options['image-quality'], 'best')
  assert.equal(context.imageQualityOverride, 'best')
  c.setImageQuality('smooth')
  assert.equal(context.imageQualityOverride, undefined)
  assert.equal(c.getImageQuality(), 'smooth')
  c.close()
})

test('a guest credential survives until the first hash, is consumed, and guest options stay in memory', async (t) => {
  const persisted = []
  const originalSet = globalThis.localStorage.setItem
  globalThis.localStorage.setItem = name => persisted.push(name)
  t.after(() => { globalThis.localStorage.setItem = originalSet })

  const options = { info: { id: 'peer' }, 'view-style': 'original' }
  const { context } = makeContext({
    options,
    guest: { idServer: 'rs.test', key: 'guest-key', peer: { info: { id: 'peer' } } },
  })
  const credential = { kind: 'password', value: 'guest-pass' }
  context.pendingShareCredential = credential
  const hash = { salt: 'salt', challenge: 'challenge' }

  // A retry before the challenge leaves the credential untouched.
  const early = new Connection(context)
  early.loadVideoDecoder = () => {}
  early.close()
  assert.deepEqual(context.pendingShareCredential, credential)

  const { c, ws } = await hashAttempt(context, hash)
  assert.equal(context.pendingShareCredential, undefined, 'consumed by the first hash')
  assert.ok(context.password?.length, 'the share credential became the password hash')
  assert.deepEqual(
    Buffer.from(ws.sent.filter(m => m.login_request).at(-1).login_request.password),
    Buffer.from(challengeResponse(credentialHash(credential, hash.salt), hash.challenge)),
  )
  c.setOption('view-style', 'changed')
  assert.equal(context.options['view-style'], 'changed', 'in-memory guest options carry the change')
  assert.deepEqual(persisted, [], 'guest options are never written to the peer store')
  c.close()
})

test('Connection keeps only attempt-scoped state; session state lives on the context', () => {
  const source = readFileSync(new URL('../../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8')
  const start = source.indexOf('export default class Connection')
  const end = source.indexOf('// Server config is loaded', start)
  assert.ok(start >= 0 && end > start, 'class body found')
  // Comments contain legacy code fragments; only real members count.
  const body = source.slice(start, end)
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '')

  // Attempt-scoped fields: everything an attempt owns and retires with it.
  const ATTEMPT_FIELDS = new Set([
    '_ws', '_hash', '_peerInfo', '_firstFrame', '_videoDecoder', '_webcodecs',
    '_probedDecoding', '_codecRanking', '_display', '_capabilityRevision',
    '_capabilitiesCurrent', '_deadCodecs', '_usedCodecs', '_warnedCodecs',
    '_supportedDecoding', '_loginSent', '_webcodecsFailureLogged',
    '_decodePathLogged', '_ogvAwaitingKey', '_decoderGeneration',
    '_presentationSource', '_presentationRevision',
    '_lastRefreshMs', '_videoTestSpeed', '_quality', '_closed', '_attempt',
    '_started', 'sessionAttempt', 'cancelRace', 'offerPeer',
  ])
  // The explicit shared-session reference is the only session-level member an
  // attempt may hold; it is never a copy of the state.
  const CONTEXT_REFERENCES = new Set(['context', 'hooks'])
  // The transfer surface is the ConnectionContext contract every attempt of a
  // cycle shares. Parse it from the interface instead of restating it, so an
  // accidental edit to what a retry inherits cannot pass unnoticed.
  const contextInterface = source.match(/export interface ConnectionContext \{([\s\S]*?)\n\}/)
  assert.ok(contextInterface, 'ConnectionContext interface found')
  const contextBody = contextInterface[1]
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '')
  const SESSION_FIELDS = [...contextBody.matchAll(/^\s*(?:readonly\s+)?([A-Za-z_$][\w$]*)\??\s*:/gm)]
    .map(match => match[1])
  assert.deepEqual(
    SESSION_FIELDS.slice().sort(),
    ['established', 'guest', 'id', 'imageQualityOverride', 'options', 'password', 'pendingShareCredential', 'secure', 'sink'],
    'ConnectionContext is the transfer contract between attempts: update it deliberately when a field is added, renamed or removed',
  )

  // d24d569c (before this refactor): Connection owned 40 mutable session
  // fields, each needing a manual reset/keep/shared/cycle decision. Now the
  // manual cross-attempt surface is only the transfer contract above plus the
  // cycle's persistent retry policy (connection-cycle.ts).
  const MANUAL_FIELDS_AT_D24D569C = 40
  const CYCLE_POLICY_FIELDS = ['budget', 'retryActive', 'pendingFailure']
  const manualFields = SESSION_FIELDS.length + CYCLE_POLICY_FIELDS.length
  assert.ok(manualFields < MANUAL_FIELDS_AT_D24D569C,
    `manual cross-attempt field surface must shrink: ${manualFields} >= ${MANUAL_FIELDS_AT_D24D569C}`)
  const RETIRED_FIELDS = [
    '_id', '_options', '_sink', '_password', 'sessionSecure', 'reconnectBudget',
    'reconnectActive', 'reconnectWanted', 'scheduleReconnect',
  ]
  // The key-exchange method keeps its legacy name; the context field is only
  // ever reached as context.secure.
  const SESSION_METHODS = new Set(['secure'])

  // Class members are the two-space indented declarations; nested object
  // literals inside methods are deeper and never counted.
  const declared = new Set()
  for (const match of body.matchAll(/^ {2}(?:(?:private|public|protected|readonly|static)\s+)*([A-Za-z_$][\w$]*)\??\s*[:=]/gm)) {
    declared.add(match[1])
  }
  // Fields the class assigns on itself (this.x =, this.x++, ...).
  const assigned = new Set()
  for (const match of body.matchAll(/this\.([A-Za-z_$][\w$]*)\s*(?:=|\+\+|--|\+=)/g)) {
    assigned.add(match[1])
  }
  for (const name of [...declared, ...assigned]) {
    assert.equal(RETIRED_FIELDS.includes(name), false, 'retired field is back on Connection: ' + name)
    assert.equal(SESSION_FIELDS.includes(name), false, 'session state is shadowed on Connection: ' + name)
    assert.ok(ATTEMPT_FIELDS.has(name) || CONTEXT_REFERENCES.has(name),
      'unclassified Connection field (attempt-scoped allowlist): ' + name)
  }
  // No read of session or retired state through the attempt either.
  for (const match of body.matchAll(/this\.([A-Za-z_$][\w$]*)/g)) {
    const name = match[1]
    assert.equal(RETIRED_FIELDS.includes(name), false, 'retired field referenced on Connection: ' + name)
    if (SESSION_FIELDS.includes(name) && !SESSION_METHODS.has(name)) {
      assert.fail('session state referenced directly on Connection: ' + name)
    }
  }
})

test('a successor attempt over the same context inherits no attempt-scoped state', () => {
  const { context } = makeContext()
  const first = new Connection(context)
  // _codecRanking starts at CODEC_PREFERENCE, a module-level immutable
  // constant that is never mutated in place: sharing it is not attempt state.
  const immutable = new Set([first._codecRanking])

  // Dirty one representative of each attempt-scoped state family.
  first._lastRefreshMs = 1_700_000_000_000
  first._firstFrame = true
  first._videoTestSpeed = [7, 8]
  first._deadCodecs.add('vp8')
  first._hash = { salt: 'salt', challenge: 'challenge' }
  first._ws = socket()
  first.close()

  const second = new Connection(context)
  assert.equal(second._lastRefreshMs, 0, 'refresh throttle is fresh')
  assert.equal(second._firstFrame, undefined, 'first-frame flag is fresh')
  assert.deepEqual(second._videoTestSpeed, [0, 0], 'speed samples are fresh')
  assert.equal(second._deadCodecs.size, 0, 'dead codecs are fresh')
  assert.equal(second._hash, undefined, 'hash is fresh')
  assert.equal(second._ws, undefined, 'socket is fresh')

  // The metric: between consecutive attempts the only shared mutable
  // references are the context (and immutable module constants).
  const shared = []
  const names = new Set([...Object.getOwnPropertyNames(first), ...Object.getOwnPropertyNames(second)])
  for (const name of names) {
    const value = second[name]
    if (value === null || (typeof value !== 'object' && typeof value !== 'function')) continue
    if (!Object.is(value, first[name])) continue
    if (name === 'context' || immutable.has(value)) continue
    shared.push(name)
  }
  assert.deepEqual(shared, [], 'attempts share mutable attempt state: ' + shared.join(', '))
})
