import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { getColumnProps, resolveColumnType } from '../src/components/ui/dataTableColumns.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const peer = () => src('views/peer/index.vue')
const my = () => src('views/my/peer/index.vue')
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}

test('peer views use shared table density, displayTime dates and no local date/owner styles', () => {
  for (const [name, text] of [['All Devices', peer()], ['My Devices', my()]]) {
    assert.doesNotMatch(text, /size="small"/, name)
    assert.doesNotMatch(text, /class="last_oline_time"|\.last_oline_time\b/, name)
    assert.match(text, /<data-table\b/, name)
    assert.match(text, /<cell-text :text="lastSeenAbsolute\(row\) \|\| '—'" \/>/, name)
    assert.doesNotMatch(text, /new Date\([^\n]*toLocaleString/, name)
    assert.doesNotMatch(text, /ServerDate|ServerDateTimePicker|useServerTime|serverTime/, name)
  }
  const admin = peer()
  for (const local of ['device-owner-group', 'device-registration', 'device-quarantine']) {
    assert.doesNotMatch(admin, new RegExp(`class="[^"]*${local}|\\.${local}\\b`), local)
  }
  assert.match(admin, /import CellText from '@\/components\/ui\/CellText\.vue'/)
  assert.match(admin, /import DisclosureTooltip from '@\/components\/ui\/DisclosureTooltip\.vue'/)
  const myView = my()
  assert.match(myView, /import CellText from '@\/components\/ui\/CellText\.vue'/)
  for (const [name, text] of [['All Devices', admin], ['My Devices', myView]]) {
    assert.ok(text.includes("label: T('Id')") && text.includes("label: T('Cpu')"), name)
  }
})

test('All Devices date slots and snapshot use the shared display-time layer', () => {
  const admin = peer()
  for (const [slot, field] of [
    ['lastHbbsSeen', 'hbbsSeenLabel'], ['lastOnlineTime', 'lastSeenAbsolute'], ['lastSysinfoAt', 'inventoryLabel'],
  ]) {
    assert.match(slotText(admin, slot), new RegExp(`<cell-text :text="${field}\\(row\\) \\|\\| '—'"`), slot)
  }
  for (const field of ['last_hbbs_seen', 'last_online_time', 'last_sysinfo_at']) {
    assert.ok(admin.includes(field + ':'), field)
  }
  assert.doesNotMatch(admin, /serverTimeFullValue|ServerDate|useServerTime|serverTime/)
  assert.match(admin, /display\.formatDateTime\(snapshotAt\.value, \{ fallback: '—' \}\)/)
  assert.match(admin, /display\.formatDateTime\(snapshotAt\.value, \{ withTimeZone: true, fallback: '—' \}\)/)
  assert.match(admin, /T\('DeviceSnapshotAt', \{ time: snapshotFull \}\)/)
  const myView = my()
  assert.match(myView, /display\.formatDateTime\(snapshotAt\.value/)
  assert.match(myView, /T\('DeviceSnapshotAt', \{ time: snapshotFull \}\)/)
})

test('import failures use the compact DataTable only when failures exist', () => {
  const admin = peer()
  const start = admin.indexOf('v-model="importResultVisible"')
  const dialog = admin.slice(start, admin.indexOf('</app-dialog>', start))
  assert.match(dialog, /<template v-if="importResult\.failures\.length">/)
  assert.match(dialog, /<data-table[\s\S]*density="compact"[\s\S]*border[\s\S]*:data="importResult\.failures"[\s\S]*:columns="importFailureColumns"/)
  assert.doesNotMatch(dialog, /<el-table/)
  const columnsStart = admin.indexOf('const importFailureColumns')
  const columns = admin.slice(columnsStart, admin.indexOf('watch(', columnsStart))
  assert.match(columns, /type: 'index', index: \(index: number\) => importResult\.failures\[index\]\?\.index \?\? index, label: T\('Index'\)/)
  assert.doesNotMatch(columns, /prop: 'index'/)
  for (const prop of ['id', 'result', 'reason']) {
    assert.match(columns, new RegExp(`prop: '${prop}'`), prop)
  }
  assert.match(columns, /\{ prop: 'result', label: T\('Result'\), width: 110, preserveWidth: true \}/)
  const ordinal = getColumnProps({ type: 'index', index: index => index, label: 'Index', width: 80 })
  assert.equal(ordinal.type, 'index')
  assert.equal(ordinal.width, 80)
  assert.equal(ordinal.index(3), 3)
})

test('HBBS status uses one accessible disclosure and the registration stack stays single-popper', () => {
  const admin = peer()
  const hbbs = slotText(admin, 'hbbsStatus')
  assert.match(hbbs, /<disclosure-tooltip[\s\S]*?:content="deviceStatusHint\(row\)"/)
  assert.match(hbbs, /:label="T\(peerHbbsStatusKey\(peerHbbsStatus\(row\)\)\)"/)
  assert.match(hbbs, /<el-tag :type="peerHbbsStatusTagType\(peerHbbsStatus\(row\)\)"/)
  assert.doesNotMatch(hbbs, /<el-tooltip/)
  assert.match(admin, /peerInstant\(row\.hbbs_status_at, \{[\s\S]*?timeZone: display\.timeZone\.value/)
  assert.match(admin, /PeerStatusConfirmedUnavailable/)
  assert.match(admin, /PeerStatusUnknownHint/)

  const registration = slotText(admin, 'registration')
  assert.match(registration, /class="data-table__cell-stack"/)
  assert.match(registration, /class="data-table__cell-meta"[\s\S]*?<cell-text :text="row\.quarantine_reason"/)
  assert.doesNotMatch(registration, /el-tooltip|disclosure-tooltip/)
})

test('owner and group tags use one combined CellText slot, explicit state text and em dash empties', () => {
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
  assert.match(owner, /<el-tag v-if="row\.group_id">\s*<cell-text :text="peerGroupLabel\(row\.group_id, groupListRes\.list\) \|\| '—'"/)
  assert.equal(admin.includes('#group="{ row }"'), false)
  assert.doesNotMatch(admin, /group_id:\s*\{\s*prop:\s*'group_id'/)
})

test('peer CSV export and table columns keep displayTime formatting and compact geometry', () => {
  for (const path of ['views/peer/index.vue', 'views/my/peer/index.vue']) {
    const text = src(path)
    assert.match(text, /display\.formatDateTime\(item\.last_online_time, \{ withTimeZone: true, fallback: '-' \}\)/, path)
    assert.doesNotMatch(text, /peerCsvRows|formatServerCsvRows|created_at_unix/, path)
  }
  for (const column of [
    { prop: 'created_at', type: 'date' },
    { prop: 'last_online_time', type: 'date' },
  ]) {
    assert.equal(resolveColumnType(column), 'date')
    const props = getColumnProps(column)
    assert.equal(props.width, 156)
    assert.equal('showOverflowTooltip' in props, false)
  }
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
    for (const key of ['PeerStatusConfirmedUnavailable', 'DeviceSnapshotAt', 'PeerAssignmentVerified']) {
      assert.ok(catalog[key]?.One?.trim(), `${lang} ${key}`)
    }
    assert.doesNotMatch(catalog.DeviceSnapshotAt.One, /\bUTC\b|browser clock|часы браузера|浏览器时间/, lang)
  }
})
