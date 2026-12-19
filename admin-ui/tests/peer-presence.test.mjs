import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { peerInstant, peerMatchStateKey, peerPresenceValue, peerSnapshotStale } from '../src/utils/peerPresence.mjs'
import { createLatestListLoader } from '../src/utils/serverSort.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('presence is the API classification; a missing value is unknown, never offline', () => {
  for (const [value, expected] of [
    ['online', 'online'], ['offline', 'offline'], ['unknown', 'unknown'],
    [undefined, 'unknown'], [null, 'unknown'], ['', 'unknown'], [0, 'unknown'], ['stale', 'unknown'],
  ]) {
    assert.equal(peerPresenceValue(value), expected)
  }
  const state = src('composables/usePeerSnapshot.js')
  assert.match(state, /peerPresenceValue\(row\?\.presence\)/)
  assert.match(state, /snapshotStale\.value/)
  assert.doesNotMatch(state, /peerPresence\(row\.last_online_time/)
})

test('snapshot metadata is stale when absent or older than the server presence window', () => {
  assert.equal(peerSnapshotStale(1000, 30, 0), false)
  assert.equal(peerSnapshotStale(1000, 30, 29999), false)
  assert.equal(peerSnapshotStale(1000, 30, 30000), true)
  assert.equal(peerSnapshotStale(0, 30, 0), true)
  assert.equal(peerSnapshotStale(1000, null, 0), true)
  assert.equal(peerInstant(0), null)
  assert.equal(peerInstant(1000), '1970-01-01 00:16:40 UTC')
})

test('only the accepted list generation may publish its snapshot metadata', async () => {
  const pending = [], observed = []
  const state = { list: [], total: 0 }
  const load = createLatestListLoader({}, state, () => new Promise(resolve => pending.push(resolve)), rows => rows, data => observed.push(data.snapshot_at))
  const old = load(), next = load()
  pending[1]({ code: 0, data: { list: [{ id: 'new' }], total: 1, snapshot_at: 20 } })
  await next
  pending[0]({ code: 0, data: { list: [{ id: 'old' }], total: 1, snapshot_at: 10 } })
  await old
  assert.deepEqual(observed, [20])
  assert.deepEqual(state.list, [{ id: 'new' }])
})



