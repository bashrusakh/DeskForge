import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { peerCsvRows } from '../src/views/peer/peerManagement.mjs'
import { serverTimeStateKey } from '../src/utils/serverTime.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const peer = () => src('views/peer/index.vue')
const my = () => src('views/my/peer/index.vue')
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}

test('peer views use the shared table density, server dates and no local date/owner styles', () => {
  for (const [name, text] of [['All Devices', peer()], ['My Devices', my()]]) {
    assert.doesNotMatch(text, /size="small"/, name)
    assert.doesNotMatch(text, /class="last_oline_time"|\.last_oline_time\b/, name)
    assert.match(text, /<data-table\b/, name)
    assert.match(text, /<server-date :value="row\.last_online_time"/, name)
    assert.doesNotMatch(text, /new Date\([^\n]*toLocaleString/, name)
    assert.doesNotMatch(text, /peerInstant/, name)
  }
  const admin = peer()
  for (const local of ['device-owner-group', 'device-registration', 'device-quarantine']) {
    assert.doesNotMatch(admin, new RegExp(`class="[^"]*${local}|\\.${local}\\b`), local)
  }
  assert.match(admin, /import ServerDate from '@\/components\/ui\/ServerDate\.vue'/)
  assert.match(admin, /import CellText from '@\/components\/ui\/CellText\.vue'/)
  assert.match(admin, /import DisclosureTooltip from '@\/components\/ui\/DisclosureTooltip\.vue'/)
  const myView = my()
  assert.match(myView, /import ServerDate from '@\/components\/ui\/ServerDate\.vue'/)
  assert.match(myView, /import CellText from '@\/components\/ui\/CellText\.vue'/)
})

test('All Devices date slots and read-only dialog use ServerDate/server time', () => {
  const admin = peer()
  for (const [slot, field] of [
    ['lastHbbsSeen', 'last_hbbs_seen'],
    ['lastOnlineTime', 'last_online_time'],
    ['lastSysinfoAt', 'last_sysinfo_at'],
  ]) {
    assert.match(slotText(admin, slot), new RegExp(`<server-date :value="row\\.${field}"`), slot)
  }
  for (const field of ['last_hbbs_seen', 'last_online_time', 'last_sysinfo_at']) {
    assert.match(admin, new RegExp(`<el-input :model-value="serverTimeFullValue\\(formData\\.${field}\\)" readonly/>`), field)
  }
  assert.doesNotMatch(admin, /hbbsSeenLabel|lastSeenAbsolute|inventoryLabel/)
})

test('import failures use the compact DataTable only when failures exist', () => {
  const admin = peer()
  const start = admin.indexOf('v-model="importResultVisible"')
  const dialog = admin.slice(start, admin.indexOf('</app-dialog>', start))
  assert.match(dialog, /<template v-if="importResult\.failures\.length">/)
  assert.match(dialog, /<data-table[\s\S]*density="compact"[\s\S]*:data="importResult\.failures"[\s\S]*:columns="importFailureColumns"/)
  assert.doesNotMatch(dialog, /<el-table/)
  const columnsStart = admin.indexOf('const importFailureColumns')
  const columns = admin.slice(columnsStart, admin.indexOf('watch(', columnsStart))
  for (const prop of ['index', 'id', 'result', 'reason']) {
    assert.match(columns, new RegExp(`prop: '${prop}'`), prop)
  }
  assert.match(columns, /\{ prop: 'index', label: T\('Index'\), width: 80, preserveWidth: true \}/)
  assert.match(columns, /\{ prop: 'result', label: T\('Result'\), width: 110, preserveWidth: true \}/)
})

test('HBBS status uses one accessible disclosure and the registration stack stays single-popper', () => {
  const admin = peer()
  const hbbs = slotText(admin, 'hbbsStatus')
  assert.match(hbbs, /<disclosure-tooltip[\s\S]*?:content="deviceStatusHint\(row\)"/)
  assert.match(hbbs, /<el-tag :type="peerHbbsStatusTagType\(peerHbbsStatus\(row\)\)"/)
  assert.doesNotMatch(hbbs, /el-tooltip/)
  assert.match(admin, /serverTime\.formatFull\(row\.hbbs_status_at\)/)
  assert.match(admin, /PeerStatusConfirmedUnavailable/)
  assert.match(admin, /PeerStatusUnknownHint/)

  const registration = slotText(admin, 'registration')
  assert.match(registration, /class="data-table__cell-stack"/)
  assert.match(registration, /class="data-table__cell-meta"[\s\S]*?<cell-text :text="row\.quarantine_reason"/)
  assert.doesNotMatch(registration, /el-tooltip|disclosure-tooltip/)
})

test('owner and group tags use CellText, explicit state text and em dash empties', () => {
  const admin = peer()
  const owner = slotText(admin, 'ownerGroup')
  assert.match(owner, /class="data-table__cell-stack"/)
  assert.match(owner, /class="data-table__cell-inline"/)
  assert.match(owner, /<el-tag v-if="row\.user_id" :type="peerAssignmentStateTagType\(row\.assignment_state\)">\s*<cell-text :text="peerOwnerLabel\(row\.user_id, allUsers\) \|\| '—'"/)
  assert.match(owner, /row\.user_id \|\| row\.assignment_state/)
  assert.match(owner, /class="data-table__cell-meta peer-assignment-state"/)
  assert.match(owner, /T\(peerAssignmentStateKey\(row\.assignment_state\)\)/)
  assert.match(owner, /<span v-else class="data-table__cell-meta">—<\/span>/)
  assert.doesNotMatch(owner, /assignment_state !== 2/)
  assert.doesNotMatch(owner, />\s*-\s*</)

  const group = slotText(admin, 'group')
  assert.match(group, /class="data-table__cell-inline"/)
  assert.match(group, /<el-tag v-if="row\.group_id">\s*<cell-text :text="peerGroupLabel\(row\.group_id, groupListRes\.list\) \|\| '—'"/)
  assert.match(group, /<span v-else class="data-table__cell-meta">—<\/span>/)
  assert.doesNotMatch(group, />\s*-\s*</)
})

test('peer CSV rows are copied, keep columns and format dates in server time', () => {
  const original = {
    id: '123', user_id: 5, user: { username: 'alice' }, alias: 'desk',
    last_online_time: 1768035600,
    last_hbbs_seen: 0,
    created_at: '2026-01-10 09:00:00',
    created_at_unix: 1768035600,
    updated_at: '2026-01-10 09:00:00',
  }
  const snapshot = structuredClone(original)
  const rows = peerCsvRows([original], {
    zone: 'Europe/Moscow',
    ready: true,
    unavailableLabel: 'Server time is unavailable',
    unknownLabel: 'timezone unknown',
  })
  assert.deepEqual(original, snapshot)
  assert.equal(rows.length, 1)
  assert.deepEqual(Object.keys(rows[0]), ['id', 'alias', 'last_online_time', 'last_hbbs_seen', 'created_at', 'updated_at'])
  assert.equal(rows[0].user_id, undefined)
  assert.equal(rows[0].user, undefined)
  assert.equal(rows[0].id, '123')
  assert.equal(rows[0].alias, 'desk')
  assert.equal(rows[0].last_online_time, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].updated_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(rows[0].last_hbbs_seen, '—')
  assert.equal('created_at_unix' in rows[0], false)
})

test('peer CSV rows format unix-only timestamps and strip additive helper fields', () => {
  const original = {
    id: '124',
    created_at_unix: 1768035600,
    updated_at_unix: 1768035601,
    created_at_legacy: false,
  }
  const snapshot = structuredClone(original)
  const rows = peerCsvRows([original], {
    zone: 'Europe/Moscow',
    ready: true,
    unavailableLabel: 'Server time is unavailable',
    unknownLabel: 'timezone unknown',
  })
  assert.deepEqual(original, snapshot)
  assert.deepEqual(Object.keys(rows[0]), ['id', 'created_at', 'updated_at'])
  assert.equal(rows[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')
  assert.equal('created_at_unix' in rows[0], false)
  assert.equal('updated_at_unix' in rows[0], false)
  assert.equal('created_at_legacy' in rows[0], false)
})

test('peer CSV dates never invent a zone when server time is not ready', () => {
  const rows = peerCsvRows([{
    last_online_time: 1768035600,
    created_at: '2026-01-10T09:00:00Z',
    updated_at: '',
  }], {
    zone: null,
    ready: false,
    unavailableLabel: 'Server time is unavailable',
    unknownLabel: 'timezone unknown',
  })
  assert.equal(rows[0].last_online_time, '1768035600 (Server time is unavailable)')
  assert.equal(rows[0].created_at, '2026-01-10T09:00:00Z (Server time is unavailable)')
  assert.equal(rows[0].updated_at, '—')
  assert.doesNotMatch(JSON.stringify(rows), /UTC/)
})

test('server time state keys and peer labels stay localized without UTC claims', () => {
  assert.equal(serverTimeStateKey('loading'), 'ServerTimeLoading')
  assert.equal(serverTimeStateKey('unset'), 'ServerTimeZoneUnset')
  assert.equal(serverTimeStateKey('invalid'), 'ServerTimeZoneInvalid')
  assert.equal(serverTimeStateKey('unsupported'), 'ServerTimeZoneUnsupported')
  assert.equal(serverTimeStateKey('error'), 'ServerTimeLoadError')
  assert.equal(serverTimeStateKey('unavailable'), 'ServerTimeUnavailable')
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
    assert.match(catalog.DeviceSnapshotAt.One, /\{time\}/, lang)
    assert.doesNotMatch(catalog.DeviceSnapshotAt.One, /UTC/i, lang)
    assert.match(catalog.PeerStatusConfirmedUnavailable.One, /\{reason\}/, lang)
    assert.ok(catalog.PeerAssignmentVerified.One.trim(), lang)
    for (const key of [
      'ServerTimeLoading', 'ServerTimeUnavailable', 'ServerTimeZoneUnset',
      'ServerTimeZoneInvalid', 'ServerTimeZoneUnsupported', 'ServerTimeLoadError',
    ]) {
      assert.ok(catalog[key]?.One?.trim(), `${lang} ${key}`)
    }
  }
})
