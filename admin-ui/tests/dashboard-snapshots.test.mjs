import test from 'node:test'
import assert from 'node:assert/strict'
import { createSnapshotLoader, readDashboardStats, readDashboardLogs } from '../src/utils/dashboardSnapshots.mjs'

const stats = {
  snapshot_at: 1000, presence_window_seconds: 30,
  total_users: 3, total_peers: 2, online_peers: 1, offline_peers: 1, unknown_peers: 0,
  total_groups: 1, recent_logins: 0, total_logins: 10,
}

test('dashboard reads the unified presence payload and preserves zero vs unknown', () => {
  assert.deepEqual(readDashboardStats({ code: 0, data: stats }), stats)
  const partial = readDashboardStats({ code: 0, data: { ...stats, online_peers: undefined } })
  assert.equal(partial.online_peers, null)
  assert.equal(partial.offline_peers, 1)
  assert.equal(partial.unknown_peers, 0)
  assert.equal(readDashboardStats({ code: 0, data: { ...stats, online_peers: 0, offline_peers: 0, unknown_peers: 2 } }).online_peers, 0)
  assert.throws(() => readDashboardStats({ code: 1, data: stats }))
  assert.throws(() => readDashboardStats({ code: 0, data: [] }))
  assert.deepEqual(readDashboardLogs({ code: 0, data: { total: 0 } }), [])
  assert.throws(() => readDashboardLogs({ code: 0, data: { total: 1, list: [] } }))
})

test('an absent presence snapshot is null, not time zero', () => {
  for (const snapshot_at of [0, undefined, null, -1, '1000']) {
    assert.equal(readDashboardStats({ code: 0, data: { ...stats, snapshot_at } }).snapshot_at, null)
  }
  assert.equal(readDashboardStats({ code: 0, data: { ...stats, presence_window_seconds: undefined } }).presence_window_seconds, null)
})

test('a contradictory presence partition is not shown as a total', () => {
  const actual = readDashboardStats({ code: 0, data: { ...stats, total_peers: 4 } })
  for (const key of ['total_peers', 'online_peers', 'offline_peers', 'unknown_peers']) {
    assert.equal(actual[key], null)
  }
  const missing = readDashboardStats({ code: 0, data: { ...stats, unknown_peers: undefined } })
  assert.equal(missing.unknown_peers, null)
  assert.equal(missing.total_peers, 2)
})

test('refresh failure preserves last successful receipt instant, then recovery updates it', async () => {
  const state = { data: {}, loading: false, error: false, receivedAt: null }
  let now = Date.parse('2026-01-10T09:00:00Z')
  let fail = false
  const load = createSnapshotLoader(state, async () => {
    if (fail) throw Error('offline')
    return { code: 0, data: stats }
  }, readDashboardStats, () => now)
  assert.equal(await load(), true)
  assert.equal(state.receivedAt, now)
  assert.equal(typeof state.receivedAt, 'number')
  const receivedBefore = state.receivedAt
  now += 60000
  fail = true
  assert.equal(await load(), false)
  assert.equal(state.error, true)
  assert.deepEqual(state.data, stats)
  assert.equal(state.receivedAt, receivedBefore)
  fail = false
  assert.equal(await load(), true)
  assert.equal(state.error, false)
  assert.equal(state.receivedAt, now)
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

test('duplicate history rows are rejected', () => {
  assert.throws(() => readDashboardLogs({ code: 0, data: { total: 2, list: [{ id: 1 }, { id: 1 }] } }))
})

test('snapshot receipt stores a raw instant, not a browser-formatted string', async () => {
  const { readFileSync } = await import('node:fs')
  const source = readFileSync(new URL('../src/utils/dashboardSnapshots.mjs', import.meta.url), 'utf8')
  assert.doesNotMatch(source, /toISOString|new Date\(|Intl\.DateTimeFormat|UTC/)
  assert.match(source, /const receivedAt = Number\(now\(\)\)/)
  assert.match(source, /state\.receivedAt = receivedAt/)
})

test('the dashboard shows the server presence snapshot alongside its tiles', async () => {
  const { readFileSync } = await import('node:fs')
  const view = readFileSync(new URL('../src/views/index/index.vue', import.meta.url), 'utf8')
  // Presence is the API's classification: the page renders the unknown count
  // and the snapshot instant it was computed from, never a client-side guess.
  assert.match(view, /stats\.unknown_peers \?\? '—'/)
  assert.match(view, /DashboardPresenceSnapshotAt/)
  assert.match(view, /presenceSnapshotShort/)
  assert.match(view, /presenceSnapshotFull/)
  assert.doesNotMatch(view, /peerInstant|toISOString|Intl\.DateTimeFormat|toLocaleString|UTC/)
})
