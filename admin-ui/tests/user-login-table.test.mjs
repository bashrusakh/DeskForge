import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { formatServerCsvRows } from '../src/utils/serverTime.mjs'
import { dateCellProps } from '../src/components/ui/dataTableColumns.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}
const matches = (text, patterns, label) => {
  for (const pattern of patterns) assert.match(text, pattern, label)
}
const loadCsvHelpers = (path, startMarker, endMarker, exportNames) => {
  const source = src(path)
  const start = source.indexOf(startMarker)
  assert.ok(start >= 0, `${path} ${startMarker}`)
  const end = source.indexOf(endMarker, start + startMarker.length)
  assert.ok(end > start, `${path} ${endMarker}`)
  const block = source.slice(start, end).replace(/\bexport\s+/g, '')
  const context = vm.createContext({ formatServerCsvRows })
  vm.runInContext(`${block}\nthis.__helpers = { ${exportNames.join(', ')} }`, context)
  return context.__helpers
}

test('user view keeps compact tags, CellText and server date columns without native titles', () => {
  const view = src('views/user/index.vue')
  matches(view, [
    /import DataTable from '@\/components\/ui\/DataTable\.vue'\n\s*import CellText from '@\/components\/ui\/CellText\.vue'/,
    /prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/,
    /prop: 'updated_at', label: T\('UpdatedAt'\), type: 'date'/,
    /const sortFields = \["username","nickname","created_at"\]/,
    /key: 'username'[^\n]*\n[^\n]*key: 'email'/,
    /selectable[\s\S]*?row-key="id"[\s\S]*?@selection-change/,
    /<el-pagination/,
  ])
  assert.doesNotMatch(view, /prop: '(?:created_at|updated_at)'[^\n]*slot:/)
  assert.doesNotMatch(view, /\stitle=/, 'native title attribute')
  assert.doesNotMatch(view, /toLocaleString|toISOString|formatTime\b|new Date\(/)
  assert.doesNotMatch(view, /\bUTC\b/)

  const group = slotText(view, 'group')
  matches(group, [
    /class="data-table__cell-inline"/,
    /<el-tag v-if="row\.group_id">\s*<cell-text :text="listRes\.groups\.find\(g => g\.id === row\.group_id\)\?\.name \|\| '#' \+ row\.group_id" \/>\s*<\/el-tag>/,
    /<span v-else class="data-table__cell-meta">—<\/span>/,
  ])
  assert.doesNotMatch(group, /\btitle=|>\s*-\s*</)

  const role = slotText(view, 'role')
  assert.match(role, /<cell-text :text="row\.is_admin \? T\('AccountAdministrator'\) : T\('User'\)" \/>/)
  assert.doesNotMatch(role, /\btitle=/)

  const status = slotText(view, 'status')
  assert.match(status, /<el-tag :type="row\.status === ENABLE_STATUS \? 'success' : 'info'">/)
  assert.match(status, /<cell-text :text="T\(row\.status === ENABLE_STATUS \? 'AccountActive' : 'AccountBlocked'\)" \/>/)
  assert.doesNotMatch(status, /\btitle=/)
})

test('login history views use CellText owner/peer slots and em dash fallbacks', () => {
  for (const [path, admin] of [['views/login/log.vue', true], ['views/my/login_log/index.vue', false]]) {
    const view = src(path)
    matches(view, [
      /import CellText from '@\/components\/ui\/CellText\.vue'/,
      /import DataTable from '@\/components\/ui\/DataTable\.vue'/,
      /prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/,
      /const sortFields = \["created_at"\]/,
      /selectable[\s\S]*?@selection-change[\s\S]*?row-key="id"/,
      /<el-pagination/,
    ], path)
    assert.doesNotMatch(view, /prop: 'created_at'[^\n]*slot:/, path)
    assert.doesNotMatch(view, /\stitle=/, path)
    assert.doesNotMatch(view, /toLocaleString|toISOString|formatTime\b|new Date\(/, path)
    assert.doesNotMatch(view, /\bUTC\b/, path)

    const peer = slotText(view, 'peer')
    assert.match(peer, /<cell-text :text="row\.device_id \|\| row\.peer\?\.id \|\| '—'" \/>/, path)
    assert.doesNotMatch(peer, /\btitle=/, path)

    if (admin) {
      const owner = slotText(view, 'owner')
      matches(owner, [
        /class="data-table__cell-inline"/,
        /<el-tag v-if="row\.user_id">\s*<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '—'" \/>\s*<\/el-tag>/,
        /<span v-else class="data-table__cell-meta">—<\/span>/,
      ], path)
      assert.doesNotMatch(owner, /\btitle=/, path)
      assert.match(view, /historyRangeField\(T\)/, path)
      assert.match(view, /key: 'user_id'[\s\S]*?label: u\.username/, path)
    } else {
      assert.match(view, /useRepositories\('my'\)/, path)
      assert.doesNotMatch(view, /historyRangeField|toExport/, path)
    }
  }
})

test('user CSV rows are copied, format dates in server time and keep legacy and unavailable honest', () => {
  const { formatUserCsvRows } = loadCsvHelpers(
    'views/user/composables/index.js',
    'export const USER_CSV_DATE_FIELDS',
    'export function useRepositories',
    ['formatUserCsvRows'],
  )
  const options = {
    zone: 'Europe/Moscow',
    ready: true,
    unavailableLabel: 'Server time is unavailable',
    unknownLabel: 'timezone unknown',
  }
  const original = {
    id: 7,
    username: 'operator',
    group_id: 2,
    status: 1,
    created_at: '2026-01-10 09:00:00',
    created_at_unix: 1768035600,
    updated_at: '2026-01-10 09:00:01',
    updated_at_unix: 1768035601,
  }
  const snapshot = structuredClone(original)
  const rows = formatUserCsvRows([original], options)
  assert.deepEqual(original, snapshot)
  assert.equal(rows.length, 1)
  assert.equal(rows[0].id, 7)
  assert.equal(rows[0].username, 'operator')
  assert.equal(rows[0].group_id, 2)
  assert.equal(rows[0].status, 1)
  assert.equal(rows[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')
  assert.equal('created_at_unix' in rows[0], false)
  assert.equal('updated_at_unix' in rows[0], false)

  const edges = formatUserCsvRows([
    { id: 2, created_at: '2026-01-10 09:00:00', updated_at: '' },
    { id: 3, created_at: '0001-01-01 00:00:00' },
    { id: 4, created_at: '2026-01-10 09:00:00', created_at_unix: 0 },
    { id: 6, created_at_unix: 1768035600 },
  ], options)
  assert.equal(edges[0].created_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(edges[0].updated_at, '—')
  assert.equal(edges[1].created_at, '—')
  assert.equal(edges[1].updated_at, undefined)
  assert.equal(edges[2].created_at, '—')
  assert.deepEqual(Object.keys(edges[3]), ['id', 'created_at'])
  assert.equal(edges[3].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')

  const unavailable = formatUserCsvRows([
    {
      id: 5,
      created_at: '2026-01-10T09:00:00Z',
      created_at_unix: 1768035600,
      updated_at: '2026-01-10 09:00:00',
    },
  ], { zone: null, ready: false, unavailableLabel: 'Server time is unavailable', unknownLabel: 'timezone unknown' })
  assert.equal(unavailable[0].created_at, '1768035600 (Server time is unavailable)')
  assert.equal(unavailable[0].updated_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.doesNotMatch(JSON.stringify(unavailable), /UTC/)

  const serverRow = { created_at: '2026-01-10 09:00:00', created_at_unix: 1768035600 }
  assert.deepEqual(dateCellProps(serverRow, { prop: 'created_at', type: 'date' }), {
    value: 1768035600000, unit: 'milliseconds', legacy: false,
  })
  assert.deepEqual(dateCellProps({ created_at: '2026-01-10 09:00:00' }, { prop: 'created_at', type: 'date' }), {
    value: '2026-01-10 09:00:00', unit: 'seconds', legacy: true,
  })

  const repo = src('views/user/composables/index.js')
  matches(repo, [
    /import \{ useServerTime \} from '@\/composables\/useServerTime'/,
    /import \{ formatServerCsvRows, serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /const q = \{ \.\.\.listQuery \}[\s\S]*?q\.page_size = 1000000[\s\S]*?q\.page = 1/,
    /const rows = csvResponseRows\(res\)/,
    /formatUserCsvRows\(rows, \{[\s\S]*?zone: serverTime\.zone\.value,[\s\S]*?ready: serverTime\.ready\.value,[\s\S]*?unavailableLabel: T\(serverTimeStateKey\(serverTime\.state\.value\)\),[\s\S]*?unknownLabel: T\('AuditUnknownTimezone'\)/,
    /downloadCsvRows\(data, 'users\.csv', res\.data\.total\)/,
  ])
  assert.doesNotMatch(repo, /toLocaleString|toISOString|formatTime\b|new Date\(/)
  assert.doesNotMatch(repo, /\bUTC\b/)
  assert.doesNotMatch(repo, /LEGACY_WALL_TIME|legacyWallClock|csvContext|formatCsvDate|views\/peer\/peerManagement\.mjs/)
})

test('login log CSV rows are copied, format dates in server time and keep my/admin repository contracts', () => {
  const { formatLoginLogCsvRows } = loadCsvHelpers(
    'views/login/log.js',
    'export const LOGIN_LOG_CSV_DATE_FIELDS',
    'const apis =',
    ['formatLoginLogCsvRows'],
  )
  const options = {
    zone: 'Europe/Moscow',
    ready: true,
    unavailableLabel: 'Server time is unavailable',
    unknownLabel: 'timezone unknown',
  }
  const original = {
    id: 9,
    user_id: 7,
    client: 'webadmin',
    device_id: 'device-1',
    uuid: 'uuid-1',
    ip: '127.0.0.1',
    type: 'account',
    platform: 'linux',
    created_at: '2026-01-10 09:00:00',
    created_at_unix: 1768035600,
    updated_at: '2026-01-10 09:00:00',
  }
  const snapshot = structuredClone(original)
  const rows = formatLoginLogCsvRows([original], options)
  assert.deepEqual(original, snapshot)
  assert.equal(rows[0].id, 9)
  assert.equal(rows[0].user_id, 7)
  assert.equal(rows[0].client, 'webadmin')
  assert.equal(rows[0].created_at, '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)')
  assert.equal(rows[0].updated_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal('created_at_unix' in rows[0], false)
  assert.equal('updated_at_unix' in rows[0], false)

  const edges = formatLoginLogCsvRows([
    { id: 10, created_at: '' },
    { id: 11, created_at: '2026-01-10T09:00:00Z', created_at_unix: 1768035600 },
  ], { zone: null, ready: false, unavailableLabel: 'Server time is unavailable', unknownLabel: 'timezone unknown' })
  assert.equal(edges[0].created_at, '—')
  assert.equal(edges[0].updated_at, undefined)
  assert.equal(edges[1].created_at, '1768035600 (Server time is unavailable)')
  assert.doesNotMatch(JSON.stringify(edges), /UTC/)

  const unixOnly = formatLoginLogCsvRows([
    { id: 12, updated_at_unix: 1768035601 },
  ], options)
  assert.deepEqual(Object.keys(unixOnly[0]), ['id', 'updated_at'])
  assert.equal(unixOnly[0].updated_at, '2026-01-10 12:00:01 (Europe/Moscow, UTC+03:00)')

  const repo = src('views/login/log.js')
  matches(repo, [
    /import \{ useServerTime \} from '@\/composables\/useServerTime'/,
    /import \{ formatServerCsvRows, serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/,
    /uuids = \[\.\.\.new Set\(rows\.filter\(item => item\.uuid && item\.client === 'client' && !item\.device_id\)\.map\(item => item\.uuid\)\)\]/,
    /peerRows\.find\(peer => peer\.uuid === item\.uuid\)/,
    /if \(api_type !== 'admin'\) \{\s*return false/,
    /const q = \{ \.\.\.listQuery \}[\s\S]*?q\.page_size = 1000000[\s\S]*?q\.page = 1/,
    /const rows = csvResponseRows\(res\)/,
    /formatLoginLogCsvRows\(rows, \{[\s\S]*?zone: serverTime\.zone\.value,[\s\S]*?ready: serverTime\.ready\.value,[\s\S]*?unavailableLabel: T\(serverTimeStateKey\(serverTime\.state\.value\)\),[\s\S]*?unknownLabel: T\('AuditUnknownTimezone'\)/,
    /downloadCsvRows\(data, 'loginLog\.csv', res\.data\.total\)/,
  ])
  assert.doesNotMatch(repo, /toLocaleString|toISOString|formatTime\b|new Date\(/)
  assert.doesNotMatch(repo, /\bUTC\b/)
  assert.doesNotMatch(repo, /LEGACY_WALL_TIME|legacyWallClock|csvContext|formatCsvDate|views\/peer\/peerManagement\.mjs/)

  for (const file of ['views/user/index.vue', 'views/user/composables/index.js', 'views/login/log.vue', 'views/my/login_log/index.vue', 'views/login/log.js']) {
    const text = src(file)
    assert.doesNotMatch(text, /toLocaleString|toISOString|formatTime\b|new Date\(/, file)
    assert.doesNotMatch(text, /\bUTC\b/, file)
  }
})

test('user and login labels exist in every locale catalog without UTC claims', () => {
  const keys = [
    'Users', 'UsersHelp', 'UserAdd', 'Export', 'Username', 'Email', 'Nickname',
    'Group', 'AccountRole', 'Status', 'Remark', 'CreatedAt', 'UpdatedAt', 'Actions',
    'AccountAdministrator', 'User', 'AccountActive', 'AccountBlocked', 'DeleteSelected',
    'AccountSelfProtection', 'FailedToLoad', 'TableLoading', 'Refresh',
    'LoginHistory', 'LoginHistoryHelp', 'Owner', 'LoginClient', 'Peer', 'LoginMethod',
    'LoginPlatform', 'MyLoginHistory', 'MyLoginHistoryHelp', 'ServerTimeLoading',
    'ServerTimeUnavailable', 'ServerTimeZoneUnset', 'ServerTimeZoneInvalid',
    'ServerTimeZoneUnsupported', 'ServerTimeLoadError', 'AuditUnknownTimezone',
  ]
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
    assert.doesNotMatch(catalog.AuditUnknownTimezone.One, /UTC/i, lang)
  }
})
