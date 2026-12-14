import test from 'node:test'
import assert from 'node:assert/strict'
import { peerPresence, peerSnapshotStale, peerInstant } from '../src/utils/peerPresence.mjs'
import { createLatestListLoader } from '../src/utils/serverSort.mjs'

test('presence matches the server 60-second boundary and marks missing/future heartbeats unknown', () => {
  for (const [heartbeat, expected] of [[940,'offline'],[941,'online'],[1000,'online'],[1001,'unknown'],[0,'unknown'],[-1,'unknown'],[null,'unknown']]) {
    assert.equal(peerPresence(heartbeat, 1000, 60, 0), expected)
  }
  assert.equal(peerPresence(941, 1000, 60, 60000), 'unknown')
  assert.equal(peerPresence(1, null, null, 0), 'unknown')
  assert.equal(peerSnapshotStale(1000, 60, -1), true)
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
