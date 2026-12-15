import test from 'node:test'
import assert from 'node:assert/strict'
import { readLocalStorage, writeLocalStorage } from '../src/session/storage.ts'

function withStorage(storage, fn) {
  const previous = globalThis.localStorage
  try {
    if (storage === undefined) delete globalThis.localStorage
    else globalThis.localStorage = storage
    return fn()
  } finally {
    if (previous === undefined) delete globalThis.localStorage
    else globalThis.localStorage = previous
  }
}

test('reads and writes through an available storage', () => {
  const map = new Map()
  withStorage(
    {
      getItem: (key) => (map.has(key) ? map.get(key) : null),
      setItem: (key, value) => map.set(key, value),
    },
    () => {
      assert.equal(readLocalStorage('remote-id'), null)
      assert.equal(writeLocalStorage('remote-id', '123456'), true)
      assert.equal(readLocalStorage('remote-id'), '123456')
    }
  )
})

test('blocked storage degrades instead of throwing', () => {
  // Safari private mode / third-party-cookie blocking throws on access.
  const blocked = {
    getItem: () => {
      throw new Error('SecurityError')
    },
    setItem: () => {
      throw new Error('QuotaExceededError')
    },
  }
  withStorage(blocked, () => {
    assert.equal(readLocalStorage('remote-id'), null)
    assert.equal(writeLocalStorage('remote-id', '1'), false)
  })
})

test('missing storage (node, sandboxed frames) degrades too', () => {
  withStorage(undefined, () => {
    assert.equal(readLocalStorage('remote-id'), null)
    assert.equal(writeLocalStorage('remote-id', '1'), false)
  })
})
