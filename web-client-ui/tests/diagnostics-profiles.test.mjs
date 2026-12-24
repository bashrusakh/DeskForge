import test from 'node:test'
import assert from 'node:assert/strict'
import * as message from '../../api/resources/web/js/src/message.ts'
import { Connection, makeContext, removeConnectionBundle } from './connection-test-fixtures.mjs'

test.after(removeConnectionBundle)

function memoryStorage(initialPeers) {
  const values = new Map([['peers', JSON.stringify(initialPeers)]])
  const writes = []
  return {
    writes,
    getItem: key => (values.has(key) ? values.get(key) : null),
    setItem: (key, value) => {
      values.set(key, String(value))
      writes.push([key, String(value)])
    },
    removeItem: key => values.delete(key),
  }
}

function setup({ peers = {}, options = {} } = {}) {
  const storage = memoryStorage(peers)
  globalThis.localStorage = storage
  const { context } = makeContext({ id: 'peer', options })
  const connection = new Connection(context)
  const sent = []
  connection._ws = { next: async () => ({}), sendMessage: msg => sent.push(msg), close() {} }
  return { connection, context, sent, storage }
}

test('transient and persistent image-quality changes send the same OptionMessage', () => {
  const live = setup()
  live.connection.setImageQuality('low', false)
  const persisted = setup()
  persisted.connection.setImageQuality('low')
  assert.deepEqual(live.sent[0], persisted.sent[0])
  assert.equal(persisted.sent[0].misc.option.custom_fps, 15)
  assert.equal(persisted.context.options['image-quality'], 'low')
  assert.equal(JSON.parse(persisted.storage.getItem('peers')).peer['image-quality'], 'low')
})

test('transient image-quality changes never touch peer options even after another toggle', () => {
  const options = { 'image-quality': 'best', 'privacy-mode': true }
  const { connection, context, storage } = setup({
    peers: { peer: { ...options } },
    options: { ...options },
  })
  const before = storage.getItem('peers')
  const writes = storage.writes.length
  connection.setImageQuality('low', false)
  assert.equal(connection.getImageQuality(), 'low')
  assert.equal(connection.getOption('image-quality'), 'best')
  assert.equal(storage.getItem('peers'), before)
  assert.equal(storage.writes.length, writes)
  connection.toggleOption('privacy-mode')
  const persisted = JSON.parse(storage.getItem('peers'))
  assert.equal(persisted.peer['image-quality'], 'best')
  assert.equal(persisted.peer['privacy-mode'], false)
  assert.equal(connection.getImageQuality(), 'low')
  assert.equal(context.options['image-quality'], 'best')
  connection.setImageQuality('best', false)
  assert.equal(connection.getImageQuality(), 'best')
  assert.equal(JSON.parse(storage.getItem('peers')).peer['image-quality'], 'best')
})

test('a fresh retry attempt resolves and sends the session-scoped live override without persisting', () => {
  const options = { 'image-quality': 'best' }
  const { connection: first, context, storage } = setup({
    peers: { peer: { ...options } },
    options: { ...options },
  })
  const before = storage.getItem('peers')
  first.setImageQuality('low', false)
  assert.equal(context.imageQualityOverride, 'low')
  first.close()
  assert.equal(context.imageQualityOverride, 'low', 'closing an attempt keeps the session override')
  assert.equal(storage.getItem('peers'), before)

  const sent = []
  const second = new Connection(context)
  second._ws = { next: async () => ({}), sendMessage: msg => sent.push(msg), close() {} }
  assert.equal(second.getImageQuality(), 'low')
  const option = second.getOptionMessage()
  assert.ok(option)
  assert.equal(option.image_quality, message.ImageQuality.Low)
  assert.equal(option.custom_fps, 15)
  second._hash = { salt: 'salt', challenge: 'challenge' }
  context.password = Uint8Array.of(1)
  second.login()
  const loginOption = sent.at(-1).login_request.option
  assert.equal(loginOption.image_quality, message.ImageQuality.Low)
  assert.equal(loginOption.custom_fps, 15)

  second.setImageQuality('best', false)
  assert.equal(second.getImageQuality(), 'best')
  assert.equal(context.options['image-quality'], 'best')
  assert.equal(storage.getItem('peers'), before)
  assert.equal(sent.at(-1).misc.option.custom_fps, 30)

  second.setImageQuality('smooth')
  assert.equal(context.imageQualityOverride, undefined)
  assert.equal(second.getImageQuality(), 'smooth')
  assert.equal(context.options['image-quality'], 'smooth')
  assert.equal(JSON.parse(storage.getItem('peers')).peer['image-quality'], 'smooth')
})

test('persistent selection clears a transient override and restores balanced live-only', () => {
  const { connection, context, storage } = setup()
  const before = storage.getItem('peers')
  connection.setImageQuality('low', false)
  connection.setImageQuality('balanced', false)
  assert.equal(connection.getImageQuality(), 'balanced')
  assert.equal(connection.getOption('image-quality'), undefined)
  assert.equal(JSON.parse(storage.getItem('peers'))['peer'], undefined)
  assert.equal(storage.getItem('peers'), before)
  connection.setImageQuality('low', false)
  connection.setImageQuality('smooth')
  assert.equal(connection.getImageQuality(), 'smooth')
  assert.equal(context.options['image-quality'], 'smooth')
  assert.equal(JSON.parse(storage.getItem('peers')).peer['image-quality'], 'smooth')
})
