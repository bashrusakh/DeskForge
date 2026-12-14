import test from 'node:test'
import assert from 'node:assert/strict'
import { createSnapshotLoader, readDashboardStats, readDashboardLogs } from '../src/utils/dashboardSnapshots.mjs'

const stats = { online_ids: null, registered_ids: null, online_peers: 0, total_peers: 2, total_users: 3, total_groups: 1, recent_logins: 0, total_logins: 10 }

test('dashboard rejects incomplete counters and preserves real zero vs unknown', () => {
  assert.deepEqual(readDashboardStats({ code: 0, data: stats }), stats)
  assert.throws(() => readDashboardStats({ code: 0, data: {} }))
  assert.throws(() => readDashboardStats({ code: 1, data: stats }))
  assert.deepEqual(readDashboardLogs({ code: 0, data: { total: 0 } }), [])
  assert.throws(() => readDashboardLogs({ code: 0, data: { total: 1, list: [] } }))
})

test('refresh failure preserves last successful receipt time, then recovery updates it', async () => {
  const state = { data: {}, loading: false, error: false, receivedAt: null }
  let now = Date.parse('2026-01-10T09:00:00Z')
  let fail = false
  const load = createSnapshotLoader(state, async () => {
    if (fail) throw Error('offline')
    return { code: 0, data: stats }
  }, readDashboardStats, () => now)
  assert.equal(await load(), true)
  assert.equal(state.receivedAt, '2026-01-10 09:00:00')
  now += 60000
  fail = true
  assert.equal(await load(), false)
  assert.equal(state.error, true)
  assert.deepEqual(state.data, stats)
  assert.equal(state.receivedAt, '2026-01-10 09:00:00')
  fail = false
  assert.equal(await load(), true)
  assert.equal(state.error, false)
  assert.equal(state.receivedAt, '2026-01-10 09:01:00')
})

test('metrics and activity refresh independently with no overlapping calls', async () => {
  let release
  let calls = 0
  const state = { data: {}, loading: false, error: false, receivedAt: null }
  const logs = { data: [], loading: false, error: false, receivedAt: null }
  const load = createSnapshotLoader(state, () => {
    calls++
    return new Promise(resolve => { release = resolve })
  }, readDashboardStats)
  const pending = load()
  assert.equal(await load(), false)
  assert.equal(calls, 1)
  assert.equal(await createSnapshotLoader(logs, async () => ({ code: 0, data: { total: 0, list: [] } }), readDashboardLogs)(), true)
  assert.equal(state.loading, true)
  release({ code: 0, data: stats })
  assert.equal(await pending, true)
})

test('HBBS partial or contradictory measurements stay unknown; duplicate history rows are rejected', () => {
  for (const pair of [{ online_ids: 5, registered_ids: null }, { online_ids: 4, registered_ids: 3 }]) {
    const actual = readDashboardStats({ code: 0, data: { ...stats, ...pair } })
    assert.equal(actual.online_ids, null)
    assert.equal(actual.registered_ids, null)
  }
  assert.equal(readDashboardStats({ code: 0, data: { ...stats, online_ids: 0, registered_ids: 0 } }).online_ids, 0)
  assert.throws(() => readDashboardLogs({ code: 0, data: { total: 2, list: [{ id: 1 }, { id: 1 }] } }))
})
