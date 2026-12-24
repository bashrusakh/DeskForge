import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import * as peerPresence from '../src/utils/peerPresence.ts'
import { createLatestListLoader } from '../src/utils/serverSort.ts'

const { peerInstant, peerMatchStateKey, peerPresenceFromRows, peerPresenceValue, peerSnapshotAge, peerSnapshotStale } = peerPresence
const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('presence is the API classification; a missing value is unknown, never offline', () => {
  for (const [value, expected] of [
    ['online', 'online'], ['offline', 'offline'], ['unknown', 'unknown'],
    [undefined, 'unknown'], [null, 'unknown'], ['', 'unknown'], [0, 'unknown'], ['stale', 'unknown'],
  ]) {
    assert.equal(peerPresenceValue(value), expected)
  }
  const state = src('composables/usePeerSnapshot.ts')
  assert.match(state, /peerPresenceValue\(row\?\.presence\)/)
  assert.doesNotMatch(state, /peerPresence\(row\.last_online_time/)
})

test('the snapshot-age cue is informational and never gates a row presence', () => {
  // The composable has no presence timer of its own: the display clock is the
  // shared reactive-now composable and it cannot feed the presence function.
  const state = src('composables/usePeerSnapshot.ts')
  assert.doesNotMatch(state, /setInterval|clearInterval|performance\.now/)
  assert.match(state, /const presence = \(row[^)]*\) => peerPresenceValue\(row\?\.presence\)/)
  assert.match(state, /windowSeconds\.value = \w+\.presence_window_seconds/)
  assert.match(state, /peerSnapshotStale\(snapshot\.value, windowSeconds\.value, Math\.floor\(now\.value \/ 1000\)\)/)
  // Presence is a function of the server field alone: no snapshot age,
  // request time or activity timestamp can be passed in to flip it.
  assert.equal(peerPresenceValue.length, 1)
  const row = { presence: 'offline', last_online_time: 2_000_000_000, last_hbbs_seen: 2_000_000_000 }
  assert.equal(peerPresenceValue(row.presence), 'offline')
  const onlineRow = { ...row, presence: 'online' }
  assert.equal(peerPresenceValue(onlineRow.presence), 'online')
})

test('snapshot age and staleness come from the server snapshot and window', () => {
  assert.equal(peerSnapshotAge(0, 1000), null)
  assert.equal(peerSnapshotAge(1000, NaN), null)
  assert.equal(peerSnapshotAge(1000, 1029), 29)
  // A client clock behind the server snapshot is an age of zero, not negative.
  assert.equal(peerSnapshotAge(1000, 990), 0)
  assert.equal(peerSnapshotStale(1000, 30, 1029), false)
  assert.equal(peerSnapshotStale(1000, 30, 1030), true)
  // Missing values stay unknown instead of claiming staleness.
  assert.equal(peerSnapshotStale(0, 30, 1030), false)
  assert.equal(peerSnapshotStale(1000, 0, 1030), false)
  assert.equal(peerSnapshotStale(1000, undefined, 1030), false)
})

test('the snapshot time is informational and never gates presence', () => {
  assert.equal(peerInstant(0), null)
  assert.equal(peerInstant(1000, { locale: 'en', timeZone: 'UTC' }), '01/01/1970, 00:16:40')
  assert.equal(peerInstant(1000, { locale: 'ru', timeZone: 'Europe/Berlin', withTimeZone: true }), '01.01.1970, 01:16:40 (GMT+1)')
  assert.equal(peerInstant(Number.MAX_SAFE_INTEGER, { locale: 'en', timeZone: 'UTC' }), null)
  const state = src('composables/usePeerSnapshot.ts')
  assert.match(state, /useDisplayTime\(\)/)
  assert.match(state, /snapshotLabel = computed\(\(\) => peerInstant\(snapshot\.value, \{/)
  assert.match(state, /timeZone: display\.timeZone\.value/)
  assert.match(state, /const snapshotAt = computed\(\(\) =>/)
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    const text = src(path)
    assert.match(text, /DeviceSnapshotAt/)
    assert.match(text, /DashboardPresenceSnapshotUnavailable/)
    assert.match(text, /<cell-text[\s\S]*?T\('DeviceSnapshotAt', \{ time: snapshotShort \}\)/)
    assert.match(text, /T\('DeviceSnapshotAt', \{ time: snapshotFull \}\)/)
    assert.match(text, /display\.formatDateTime\(snapshotAt\.value/)
    // The stale cue sits with the snapshot metadata...
    assert.match(text, /v-if="snapshotStale[^"]*"[^>]*>[^<]*\{\{ T\('DeviceSnapshotStale'\) \}\}/)
    // ...and the status cell still renders only the server presence.
    const statusStart = text.indexOf('#status=')
    const statusSlot = text.slice(statusStart, text.indexOf('</template>', statusStart))
    assert.doesNotMatch(statusSlot, /snapshotStale|snapshotAge/)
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
  const state = src('composables/usePeerSnapshot.ts')
  assert.match(state, /peerInstant\(row\?\.last_hbbs_seen, displayOptions\(\)\)/)
  assert.match(state, /peerInstant\(row\?\.last_online_time, displayOptions\(\)\)/)
  assert.match(state, /peerInstant\(row\?\.last_sysinfo_at, displayOptions\(\)\)/)
  const admin = src('views/peer/index.vue')
  assert.match(admin, /peerInstant\(row\.hbbs_status_at, \{[\s\S]*?timeZone: display\.timeZone\.value/)
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    assert.match(src(path), /display\.formatDateTime\(item\.last_online_time, \{ withTimeZone: true, fallback: '-' \}\)/)
  }
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    const text = src(path)
    assert.match(text, /#status="\{ row \}"/)
    assert.match(text, /<peer-presence :status="presence\(row\)"/)
    assert.match(text, /DashboardPresenceSnapshotUnavailable/)
    for (const value of ['online', 'offline', 'unknown']) {
      assert.match(text, new RegExp(`value: '${value}'`))
    }
  }
  for (const [slot, label] of [
    ['lastHbbsSeen', 'hbbsSeenLabel'], ['lastOnlineTime', 'lastSeenAbsolute'], ['lastSysinfoAt', 'inventoryLabel'],
  ]) {
    assert.ok(admin.includes(`#${slot}="{ row }"`), slot)
    assert.match(admin, new RegExp(`#${slot}="\\{ row \\}"[\\s\\S]*?<cell-text :text="${label}\\(row\\) \\|\\| '—'"`), slot)
  }
  const my = src('views/my/peer/index.vue')
  assert.match(my, /#lastOnlineTime="\{ row \}"[\s\S]*?<cell-text :text="lastSeenAbsolute\(row\) \|\| '—'"/)
  // Shared defaults live in columnSettings.ts; device-management columns in
  // the page. Both are the All Devices column contract.
  const columnContract = admin + src('views/peer/columnSettings.ts')
  for (const name of ['last_hbbs_seen', 'last_online_time', 'last_sysinfo_at', 'match_state', 'guid']) {
    assert.ok(columnContract.includes(`name: '${name}'`), name)
  }
})

test('registration states and the unresolved filter are explicit', () => {
  assert.equal(peerMatchStateKey(0), 'PeerMatchStateUnreconciled')
  assert.equal(peerMatchStateKey(1), 'PeerMatchStateMatched')
  assert.equal(peerMatchStateKey(2), 'PeerMatchStateQuarantined')
  assert.equal(peerMatchStateKey(3), 'PeerMatchStateRegistrationGone')
  assert.equal(peerMatchStateKey(99), 'DashboardUnknown')
  const admin = src('views/peer/index.vue')
  assert.match(admin, /key: 'match_state'/)
  assert.match(admin, /label: T\('DeviceRegistrationState'\)/)
  assert.match(admin, /row\.quarantine_reason/)
})

test('the All Devices editor cannot create or rewrite registered identity', () => {
  const admin = src('views/peer/index.vue')
  assert.doesNotMatch(admin, /@click="toAdd"/)
  assert.doesNotMatch(admin, /const toAdd =/)
  // Read-only identity stays focusable and copyable: readonly, not disabled.
  assert.match(admin, /<el-input :model-value="formData\.id \|\| '—'" readonly\/>/)
  assert.match(admin, /<el-input :model-value="formData\.uuid \|\| '—'" readonly\/>/)
  assert.doesNotMatch(admin, /<el-input :model-value="[^"]*" disabled\/>/)
  const form = src('views/peer/peerForm.ts')
  for (const field of ['match_state', 'guid', 'quarantine_reason', 'last_hbbs_seen', 'last_online_time', 'last_sysinfo_at', 'presence']) {
    assert.ok(form.includes(field + ':'), field)
  }
})

test('selection counts stay in the toolbar instead of the action labels', () => {
  for (const [path, labels] of [
    ['views/peer/index.vue', ['BatchAddToAB', 'DeleteSelected']],
    ['views/my/peer/index.vue', ['BatchAddToAB', 'RevokeSelectedSessions']],
  ]) {
    const text = src(path)
    assert.match(text, /<actions-toolbar :selected="multipleSelection"/)
    for (const label of labels) {
      assert.doesNotMatch(text, new RegExp(`T\\('${label}'\\)[^<]*selected\\.length`), label)
    }
  }
})

test('owner verification is opt-in, never pre-selected from an unverified row', () => {
  const admin = src('views/peer/index.vue')
  // A group-only save must never verify or clear the owner as a side effect.
  assert.match(admin, /assignVerifyOwner\.value = false/)
  assert.match(admin, /batchAssignVerifyOwner\.value = false/)
  assert.doesNotMatch(admin, /VerifyOwner\.value = (assignCanVerifyOwner|batchAssignUnverifiedRows)/)
  // The bulk verify control is offered only while the owner is kept: an
  // explicit owner selection already decides the owner.
  assert.match(admin, /v-if="batchAssignVerifiableRows\.length && batchAssignForm\.user_id === PEER_ASSIGN_KEEP"/)
})

test('an ownerless unverified row is not rendered as unassigned and verified state stays text', () => {
  const admin = src('views/peer/index.vue')
  // The state line is outside the owner-only branch, so state 1 without an
  // owner stays visible; state 0 without an owner stays plain. Verified (2) is
  // shown too: its label is the primary non-color cue, not tag color alone.
  assert.match(admin, /row\.user_id \|\| row\.assignment_state/)
  assert.doesNotMatch(admin, /assignment_state !== 2/)
  assert.match(admin, /peerAssignmentStateKey\(row\.assignment_state\)/)
  assert.match(admin, /peerAssignmentStateTagType\(row\.assignment_state\)/)
})

test('device footers report an unknown count after a failed load', () => {
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    const text = src(path)
    assert.match(text, /listRes\.error \? T\('RecordCountUnknown'\) : T\('RecordCount', \{ count: listRes\.total \}\)/, path)
  }
})

test('supplemental device help is reachable without hover-only native titles', () => {
  const admin = src('views/peer/index.vue')
  // Values already shown in full need no native title.
  assert.doesNotMatch(admin, /:title="(hbbsSeenLabel|lastSeenAbsolute|inventoryLabel|serverTimeFullValue)\(row\)/)
  assert.doesNotMatch(src('views/my/peer/index.vue'), /:title="lastSeenAbsolute/)
  // HBBS status uses the shared disclosure around the status tag; the hint
  // carries the confirmed instant in the selected display time zone.
  const hbbsSlot = admin.slice(admin.indexOf('#hbbsStatus='), admin.indexOf('</template>', admin.indexOf('#hbbsStatus=')))
  assert.match(hbbsSlot, /<disclosure-tooltip[\s\S]*?:content="deviceStatusHint\(row\)"/)
  assert.match(hbbsSlot, /<el-tag :type="peerHbbsStatusTagType\(peerHbbsStatus\(row\)\)"/)
  assert.doesNotMatch(hbbsSlot, /<el-tooltip/)
  // The registration stack has one accessible disclosure for the quarantine
  // reason through CellText, not a second popper on the tag.
  const registration = admin.slice(admin.indexOf('#registration='), admin.indexOf('</template>', admin.indexOf('#registration=')))
  assert.match(registration, /class="data-table__cell-stack"/)
  assert.match(registration, /<cell-text :text="row\.quarantine_reason"/)
  assert.doesNotMatch(registration, /el-tooltip|disclosure-tooltip/)
  // Icon-only column controls keep an accessible name and a managed tooltip.
  assert.doesNotMatch(admin, /:title="T\('MoveColumn(Up|Down)'/)
  assert.match(admin, /:aria-label="T\('MoveColumnUp'/)
  assert.match(admin, /:aria-label="T\('MoveColumnDown'/)
})

test('the import result dialog offers one explicit Close action', () => {
  const admin = src('views/peer/index.vue')
  const dialog = admin.slice(admin.indexOf('v-model="importResultVisible"'), admin.indexOf('</app-dialog>', admin.indexOf('v-model="importResultVisible"')))
  assert.match(dialog, /:show-confirm="false"/)
  assert.match(dialog, /:cancel-text="T\('Close'\)"/)
  assert.match(dialog, /<data-table[\s\S]*density="compact"[\s\S]*:data="importResult\.failures"[\s\S]*:columns="importFailureColumns"/)
  assert.doesNotMatch(dialog, /<el-table/)
})

test('both address-book lists mark deleted rows and keep peer presence for live rows', () => {
  for (const path of ['views/address_book/index.vue', 'views/my/address_book/index.vue']) {
    const text = src(path)
    const statusStart = text.indexOf('#status=')
    assert.ok(statusStart >= 0, path)
    const status = text.slice(statusStart, text.indexOf('</template>', statusStart))
    assert.match(status, /<el-tag v-if="row\.deleted" type="warning">\{\{ T\('AddressBookDeviceDeleted'\) \}\}<\/el-tag>/, path)
    assert.match(status, /<peer-presence v-else :status="presence\(row\)"\/>/, path)
  }
  for (const [lang, label] of [['en', 'Deleted'], ['ru', 'Удалено'], ['zh_CN', '已删除']]) {
    const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
    assert.equal(catalog.AddressBookDeviceDeleted?.One, label, lang)
  }
})

test('deleted address-book rows skip peer enrichment and disable connect actions', async () => {
  const repoSource = src('views/address_book/index.ts')
  assert.match(repoSource, /\bdeleted\?: boolean/)
  const script = new Bun.Transpiler({ loader: 'ts' })
    .transformSync(repoSource.replace(/^import .*$/gm, '').replace(/^export /gm, ''))
  const requested = []
  const liveRows = [
    { id: 'live', alias: 'Live' },
    { id: 'gone', alias: 'Gone', deleted: true },
  ]
  let listRows = liveRows
  const emptyOptions = () => {
    const listQuery = { page: 1, page_size: 10, user_id: null, collection_id: null }
    const listRes = { list: [], total: 0, loading: false, error: false }
    return { listQuery, listRes, getList: createLatestListLoader(listQuery, listRes, () => Promise.resolve({ code: 0, data: { list: [], total: 0 } })) }
  }
  const context = {
    reactive: value => value, ref: value => ({ value }),
    computed: fn => ({ get value() { return fn() } }), watch: () => {},
    createLatestListLoader,
    createContactDraft: () => ({}), contactDraftFromPeer: () => ({}),
    contactCredentialScope: () => '', clearContactCredentials: () => {},
    ownerId: () => null, collectionId: () => null, reloadScopedOptions: async () => {}, directoryIssue: () => null,
    useCollectionRepositories: emptyOptions, useTagRepositories: emptyOptions,
    admin_list: () => Promise.resolve({ code: 0, data: { list: listRows, total: listRows.length } }),
    admin_create: () => Promise.resolve({}), admin_remove: () => Promise.resolve({}), admin_update: () => Promise.resolve({}),
    my_list: () => Promise.resolve({}), my_create: () => Promise.resolve({}), my_remove: () => Promise.resolve({}), my_update: () => Promise.resolve({}),
    ElMessage: { warning: () => {}, success: () => {} }, T: key => key,
    peerPresenceFromRows,
    simpleData: params => {
      requested.push(params.ids)
      return Promise.resolve({ code: 0, data: { list: [
        { id: 'live', version: '1.2.3', presence: 'online' },
        { id: 'gone', version: 'stale', presence: 'offline' },
      ] } })
    },
  }
  vm.createContext(context)
  vm.runInContext(script + "\n globalThis.repo = useRepositories('admin');", context)
  const repo = context.repo
  await repo.getList()
  assert.deepEqual(requested, [['live']])
  assert.equal(repo.listRes.list[0].peer.version, '1.2.3')
  assert.equal(repo.listRes.list[0].peer.presence, 'online')
  assert.equal(repo.listRes.list[1].deleted, true)
  assert.equal('peer' in repo.listRes.list[1], false)
  requested.length = 0
  listRows = [liveRows[1]]
  await repo.getList()
  assert.deepEqual(requested, [])
  assert.equal('peer' in repo.listRes.list[0], false)

  for (const [path, actionIds] of [
    ['views/address_book/index.vue', ['connectByClient', 'toWebClientLink']],
    ['views/my/address_book/index.vue', ['connectByClient', 'toShowShare', 'toWebClientLink']],
  ]) {
    const text = src(path)
    const actionsStart = text.indexOf('<row-actions :actions="[')
    assert.ok(actionsStart >= 0, path)
    const actions = text.slice(actionsStart, text.indexOf(']" />', actionsStart))
    for (const id of actionIds) {
      assert.match(actions, new RegExp(`id: '${id}'[^}]*disabled: row\\.deleted`), `${path} ${id}`)
    }
    const edit = actions.match(/\{ id: 'toEdit'[^}]*\}/)?.[0] || ''
    assert.ok(edit, `${path} toEdit`)
    assert.match(edit, /run: \(\) => toEdit\(row\)/)
    assert.doesNotMatch(edit, /disabled:/)
  }
})
