import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'

globalThis.localStorage = { getItem: () => null, setItem() {}, removeItem() {} }
globalThis.location = { protocol: 'https:', hostname: 'example.test', host: 'example.test' }
globalThis.window = { ArrayBuffer, addEventListener() {} }
const { RemoteSession } = await import('../src/session/remote-session.ts')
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
