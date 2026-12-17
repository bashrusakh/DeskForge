import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import * as peerPresence from '../src/utils/peerPresence.mjs'
import { createLatestListLoader } from '../src/utils/serverSort.mjs'

const { peerInstant, peerMatchStateKey, peerPresenceValue } = peerPresence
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
  assert.doesNotMatch(state, /peerPresence\(row\.last_online_time/)
})

test('no client-side presence window or timer can keep a row online past the snapshot', () => {
  // The server owns the freshness window: the UI has no stale-snapshot
  // computation left to gate or override the row presence.
  assert.equal('peerSnapshotStale' in peerPresence, false)
  assert.equal('validPeerSnapshot' in peerPresence, false)
  const state = src('composables/usePeerSnapshot.js')
  for (const pattern of [
    /setInterval/, /clearInterval/, /performance\.now/,
    /presence_window_seconds/, /snapshotStale/, /elapsed/,
  ]) {
    assert.doesNotMatch(state, pattern)
  }
  // Presence is a function of the server field alone: no snapshot age,
  // request time or activity timestamp can be passed in to flip it.
  assert.equal(peerPresenceValue.length, 1)
  const row = { presence: 'offline', last_online_time: 2_000_000_000, last_hbbs_seen: 2_000_000_000 }
  assert.equal(peerPresenceValue(row.presence), 'offline')
  const onlineRow = { ...row, presence: 'online' }
  assert.equal(peerPresenceValue(onlineRow.presence), 'online')
})

test('the snapshot time is informational and never gates presence', () => {
  assert.equal(peerInstant(0), null)
  assert.equal(peerInstant(1000), '1970-01-01 00:16:40 UTC')
  const state = src('composables/usePeerSnapshot.js')
  assert.match(state, /snapshotLabel = computed\(\(\) => peerInstant\(snapshot\.value\)\)/)
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    const text = src(path)
    assert.match(text, /DeviceSnapshotAt/)
    assert.match(text, /DashboardPresenceSnapshotUnavailable/)
    assert.doesNotMatch(text, /DeviceSnapshotStale|snapshotStale/)
  }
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

test('device rows keep HBBS, HTTP and inventory times separate', () => {
  const state = src('composables/usePeerSnapshot.js')
  assert.match(state, /peerInstant\(row\?\.last_hbbs_seen\)/)
  assert.match(state, /peerInstant\(row\?\.last_online_time\)/)
  assert.match(state, /peerInstant\(row\?\.last_sysinfo_at\)/)
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    const text = src(path)
    assert.match(text, /#status="\{ row \}"/)
    assert.match(text, /<peer-presence :status="presence\(row\)"/)
    assert.match(text, /DashboardPresenceSnapshotUnavailable/)
    for (const value of ['online', 'offline', 'unknown']) {
      assert.match(text, new RegExp(`<el-option value="${value}"`))
    }
  }
  const admin = src('views/peer/index.vue')
  for (const slot of ['lastHbbsSeen', 'lastOnlineTime', 'lastSysinfoAt']) {
    assert.ok(admin.includes(`#${slot}="{ row }"`), slot)
  }
  for (const name of ['last_hbbs_seen', 'last_online_time', 'last_sysinfo_at', 'match_state', 'guid']) {
    assert.ok(admin.includes(`name: '${name}'`), name)
  }
})

test('registration states and the unresolved filter are explicit', () => {
  assert.equal(peerMatchStateKey(0), 'PeerMatchStateUnreconciled')
  assert.equal(peerMatchStateKey(1), 'PeerMatchStateMatched')
  assert.equal(peerMatchStateKey(2), 'PeerMatchStateQuarantined')
  assert.equal(peerMatchStateKey(3), 'PeerMatchStateRegistrationGone')
  assert.equal(peerMatchStateKey(99), 'DashboardUnknown')
  const admin = src('views/peer/index.vue')
  assert.match(admin, /v-model="listQuery\.match_state"/)
  assert.match(admin, /:label="T\('DeviceRegistrationState'\)"/)
  assert.match(admin, /row\.quarantine_reason/)
})

test('the All Devices editor cannot create or rewrite registered identity', () => {
  const admin = src('views/peer/index.vue')
  assert.doesNotMatch(admin, /@click="toAdd"/)
  assert.doesNotMatch(admin, /const toAdd =/)
  assert.match(admin, /<el-input :model-value="formData\.id \|\| '—'" disabled\/>/)
  assert.match(admin, /<el-input :model-value="formData\.uuid \|\| '—'" disabled\/>/)
  const form = src('views/peer/peerForm.mjs')
  for (const field of ['match_state', 'guid', 'quarantine_reason', 'last_hbbs_seen', 'last_online_time', 'last_sysinfo_at', 'presence']) {
    assert.ok(form.includes(field + ':'), field)
  }
})
