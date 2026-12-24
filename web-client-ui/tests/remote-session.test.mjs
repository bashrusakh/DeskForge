import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'

globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} }
globalThis.location = { protocol: 'https:', hostname: 'example.test', host: 'example.test' }
globalThis.window = { ArrayBuffer, addEventListener() {} }
const { RemoteSession, remoteSession } = await import('../src/session/remote-session.ts')
const { useSessionStore } = await import('../src/store/session.ts')

test('a failing session-end listener cannot break teardown or later listeners', (t) => {
  const warnings = []
  t.mock.method(console, 'warn', (...args) => warnings.push(args))
  setActivePinia(createPinia())
  const store = useSessionStore()
  store.beginConnect('peer')
  const session = new RemoteSession()
  let later = 0
  session.onSessionEnd(() => {
    throw new Error('listener boom')
  })
  session.onSessionEnd(() => {
    later++
  })
  assert.doesNotThrow(() => session.close())
  assert.equal(later, 1)
  assert.equal(store.phase, 'idle')
  assert.ok(warnings.length > 0)
})

test('manual reconnect mirrors the live override into the store without persisting', (t) => {
  const hadStorage = Object.prototype.hasOwnProperty.call(globalThis, 'localStorage')
  const previousStorage = globalThis.localStorage
  const peers = JSON.stringify({ peer: { 'image-quality': 'best' } })
  globalThis.localStorage = {
    getItem: name => (name === 'peers' ? peers : null),
    setItem() {},
    removeItem() {},
  }
  t.after(() => {
    if (hadStorage) globalThis.localStorage = previousStorage
    else delete globalThis.localStorage
  })
  setActivePinia(createPinia())
  const store = useSessionStore()
  store.beginConnect('peer')
  store.setSetting('image-quality', 'best')
  const session = new RemoteSession()
  let connection = { getImageQuality: () => 'best' }
  session.cycle = {
    get connection() { return connection },
    reconnect() { connection = { getImageQuality: () => 'low' } },
  }
  session.reconnect()
  assert.equal(store.phase, 'connecting')
  assert.equal(store.settings['image-quality'], 'low')
  assert.equal(globalThis.localStorage.getItem('peers'), peers)
})

test('manual reconnect without a live override keeps stored settings unchanged', (t) => {
  const hadStorage = Object.prototype.hasOwnProperty.call(globalThis, 'localStorage')
  const previousStorage = globalThis.localStorage
  const peers = JSON.stringify({ peer: { 'image-quality': 'best' } })
  globalThis.localStorage = {
    getItem: name => (name === 'peers' ? peers : null),
    setItem() {},
    removeItem() {},
  }
  t.after(() => {
    if (hadStorage) globalThis.localStorage = previousStorage
    else delete globalThis.localStorage
  })
  setActivePinia(createPinia())
  const store = useSessionStore()
  store.beginConnect('peer')
  store.setSetting('image-quality', 'best')
  const session = new RemoteSession()
  session.cycle = {
    connection: { getImageQuality: () => 'best' },
    reconnect() {},
  }
  session.reconnect()
  assert.equal(store.settings['image-quality'], 'best')
})

test('diagnostics capture prefers the live effective image quality over the store fallback', async () => {
  const { currentImageQuality } = await import('../src/session/diagnostics-controller.ts')
  const original = remoteSession.getImageQuality
  try {
    remoteSession.getImageQuality = () => 'low'
    assert.equal(currentImageQuality({ settings: { 'image-quality': 'best' } }), 'low')
    remoteSession.getImageQuality = () => undefined
    assert.equal(currentImageQuality({ settings: { 'image-quality': 'best' } }), 'best')
    remoteSession.getImageQuality = () => ''
    assert.equal(currentImageQuality({ settings: {} }), 'balanced')
  } finally {
    remoteSession.getImageQuality = original
  }
})

test('diagnostics capture the effective codec preference when the peer cannot encode it', async () => {
  const { currentCodecPreference } = await import('../src/session/diagnostics-controller.ts')
  const state = (settings, encoding) => ({
    settings,
    peerInfo: encoding === undefined ? null : { encoding },
  })
  assert.equal(currentCodecPreference(state({}, undefined)), 'auto')
  assert.equal(currentCodecPreference(state({ 'codec-preference': '' }, undefined)), 'auto')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'auto' }, { h264: false })), 'auto')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'h264' }, undefined)), 'h264')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'h264' }, { h264: true })), 'h264')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'h264' }, { h264: false })), 'auto')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'vp8' }, { vp8: false })), 'auto')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'vp9' },
    { h264: false, h265: false, vp8: false, av1: false })), 'vp9')
  assert.equal(currentCodecPreference(state({ 'codec-preference': 'future-codec' }, { h264: true })),
    'future-codec')
})

test('setImageQuality defaults to persistence and passes live-only mode through', () => {
  setActivePinia(createPinia())
  const store = useSessionStore()
  const session = new RemoteSession()
  const calls = []
  let effective
  let stored
  session.cycle = {
    connection: {
      setImageQuality(value, persist = true) {
        calls.push([value, persist])
        if (persist) stored = value
        effective = value
      },
      getImageQuality: () => effective,
      getOption: () => stored,
    },
  }
  session.setImageQuality('low', false)
  assert.deepEqual(calls, [['low', false]])
  assert.equal(store.settings['image-quality'], 'low')
  assert.equal(stored, undefined)
  session.setImageQuality('best')
  assert.deepEqual(calls, [['low', false], ['best', true]])
  assert.equal(store.settings['image-quality'], 'best')
  assert.equal(stored, 'best')
})
