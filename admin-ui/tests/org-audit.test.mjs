import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { formatAuditConnRow } from '../src/views/audit/auditTime.ts'
import { normalizeFileAuditRow } from '../src/views/audit/fileAuditInfo.ts'
import { formatDateTime } from '../src/utils/displayTime.ts'
import {
  DEFAULT_ORG_AUDIT_TAB,
  ORG_AUDIT_CONN_SORT_FIELDS,
  ORG_AUDIT_FILE_SORT_FIELDS,
  ORG_AUDIT_LOGIN_SORT_FIELDS,
  ORG_AUDIT_PAGE_SIZES,
  ORG_AUDIT_TAB_IDS,
  OrgAuditFilterValidationError,
  orgAuditBaseQuery,
  orgAuditConnQuery,
  orgAuditFileQuery,
  orgAuditLoginPeerLabel,
  orgAuditTabLocation,
  orgAuditUserFilterErrorKey,
  orgAuditUserLabel,
  orgAuditUserOptions,
  orgLoginLogQuery,
  orgServerAuditQuery,
  parseOrgAuditTab,
  parseOrgAuditUserIdFallback,
  resolveOrgAuditUserFilter,
} from '../src/views/org/orgAudit.ts'
import {
  ORG_SERVER_AUDIT_ACTIONS,
  ORG_SERVER_AUDIT_ACTION_LABEL_KEYS,
  ORG_SERVER_AUDIT_RESULTS,
  ORG_SERVER_AUDIT_RESULT_LABEL_KEYS,
  serverAuditActionKey,
  serverAuditActionLabel,
  serverAuditActionOptions,
  serverAuditOperatorLabel,
  serverAuditResultKey,
  serverAuditResultLabel,
  serverAuditResultOptions,
  serverAuditResultTagType,
} from '../src/views/org/orgAuditActions.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const root = path => readFileSync(new URL('../../' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(src(`utils/i18n/${lang}.json`)),
]))
const keyTr = key => key
const catalogTr = (lang, key) => catalogs[lang]?.[key]?.One ?? key

test('audit tab parser accepts only known ids and keeps org context on query sync', () => {
  assert.deepEqual([...ORG_AUDIT_TAB_IDS], ['login', 'connections', 'files', 'server'])
  assert.equal(DEFAULT_ORG_AUDIT_TAB, 'login')
  for (const tab of ORG_AUDIT_TAB_IDS) assert.equal(parseOrgAuditTab(tab), tab)
  for (const invalid of [undefined, null, '', 'reveal', 'LOGIN', ' login ', ['files'], { tab: 'files' }, 4]) {
    assert.equal(parseOrgAuditTab(invalid), 'login', String(invalid))
  }

  assert.deepEqual(orgAuditTabLocation('files', true, 2), {
    name: 'OrgAudit',
    query: { tab: 'files', org_id: 2 },
  })
  assert.deepEqual(orgAuditTabLocation('server', true, null), {
    name: 'OrgAudit',
    query: { tab: 'server' },
  })
  const orgAdmin = orgAuditTabLocation('connections', false, 2)
  assert.deepEqual(orgAdmin, { name: 'OrgAudit', query: { tab: 'connections' } })
  assert.equal('org_id' in orgAdmin.query, false)
  assert.deepEqual(orgAuditTabLocation('invalid', false, 2), {
    name: 'OrgAudit',
    query: { tab: 'login' },
  })
})

test('audit query builders omit undefined filters and forward allowed parameters', () => {
  assert.deepEqual([...ORG_AUDIT_PAGE_SIZES], [10, 20, 50, 100])
  assert.deepEqual([...ORG_AUDIT_LOGIN_SORT_FIELDS], ['created_at'])
  assert.deepEqual([...ORG_AUDIT_CONN_SORT_FIELDS], ['created_at', 'close_time'])
  assert.deepEqual([...ORG_AUDIT_FILE_SORT_FIELDS], ['created_at'])

  assert.deepEqual(orgAuditBaseQuery({ page: '2', page_size: '20' }), { page: 2, page_size: 20 })
  assert.deepEqual(orgAuditBaseQuery({ page: '-2', page_size: '999', createdRange: null }), {
    page: 1, page_size: 10,
  })
  const from = new Date('2026-10-25T01:00:00+02:00')
  const to = new Date('2026-10-25T03:00:00+01:00')
  const range = {
    created_from: '2026-10-24T23:00:00.000Z',
    created_to: '2026-10-25T02:00:00.000Z',
  }
  assert.deepEqual(orgAuditBaseQuery({ page: 1, page_size: 50, createdRange: [from, to] }), {
    page: 1, page_size: 50, ...range,
  })
  assert.throws(() => orgAuditBaseQuery({ createdRange: ['bad', 'bad'] }), /Invalid history range/)

  assert.deepEqual(orgLoginLogQuery({
    page: '2', page_size: '20', user_id: 7, sort_by: 'created_at', sort_order: 'desc',
    secret: 'ignored', user_id_fallback: '',
  }), {
    page: 2, page_size: 20, user_id: 7, sort_by: 'created_at', sort_order: 'desc',
  })
  assert.deepEqual(orgLoginLogQuery({
    page: 1, page_size: 10, user_id: 7, user_id_fallback: ' 8 ',
    sort_by: 'created_at', sort_order: 'asc',
  }), {
    page: 1, page_size: 10, user_id: 8, sort_by: 'created_at', sort_order: 'asc',
  })
  assert.throws(() => orgLoginLogQuery({
    page: 1, page_size: 10, user_id: 7, user_id_fallback: 'bad',
    sort_by: 'created_at', sort_order: 'desc',
  }), OrgAuditFilterValidationError)
  assert.deepEqual(orgLoginLogQuery({
    page: 1, page_size: 10, user_id_fallback: 0, sort_by: 'email', sort_order: 'desc',
  }), { page: 1, page_size: 10 })

  assert.deepEqual(orgAuditConnQuery({
    page: '3', page_size: '50', peer_id: ' 123 ', from_peer: ' 456 ', guid: ' abc ',
    source: ' client ', createdRange: [from, to], sort_by: 'close_time', sort_order: 'desc',
    ignored: 'x',
  }), {
    page: 3, page_size: 50, ...range, peer_id: '123', from_peer: '456', guid: 'abc',
    source: 'client', sort_by: 'close_time', sort_order: 'desc',
  })
  assert.deepEqual(orgAuditConnQuery({
    page: 1, page_size: 10, peer_id: '', from_peer: null, guid: undefined,
    sort_by: 'peer_id', sort_order: 'desc',
  }), { page: 1, page_size: 10 })
  assert.deepEqual(orgAuditConnQuery({
    page: 1, page_size: 10, sort_by: 'created_at', sort_order: 'asc',
  }), { page: 1, page_size: 10, sort_by: 'created_at', sort_order: 'asc' })

  assert.deepEqual(orgAuditFileQuery({
    page: '4', page_size: '100', peer_id: ' 123 ', from_peer: ' 456 ', createdRange: [from, to],
    sort_by: 'created_at', sort_order: 'desc',
  }), {
    page: 4, page_size: 100, ...range, peer_id: '123', from_peer: '456',
    sort_by: 'created_at', sort_order: 'desc',
  })
  assert.deepEqual(orgAuditFileQuery({
    page: 1, page_size: 10, peer_id: null, from_peer: '  ',
    sort_by: 'close_time', sort_order: 'desc',
  }), { page: 1, page_size: 10 })

  assert.deepEqual(orgServerAuditQuery({ page: '2', page_size: '20' }), {
    page: 2, page_size: 20, sort_order: 'desc',
  })
  assert.deepEqual(orgServerAuditQuery({
    page: 2, page_size: 20, action: ' peer_delete ', result: ' success ',
    object_id: ' 42 ', object_guid: ' ABC ', operator_user_id: '0',
    createdRange: [from, to], sort_by: 'ignored', sort_order: 'asc',
  }), {
    page: 2, page_size: 20, ...range, action: 'peer_delete', result: 'success',
    object_id: '42', object_guid: 'ABC', operator_user_id: 0, sort_order: 'asc',
  })
  assert.deepEqual(orgServerAuditQuery({
    page: 1, page_size: 10, action: '', result: null, object_id: '  ',
    operator_user_id: -1, sort_order: 'sideways',
  }), { page: 1, page_size: 10, sort_order: 'desc' })
})

test('login user fallback parses positive ids and labels unknown users as #id', () => {
  for (const [value, expected] of [[' 12 ', 12], ['7', 7], [3, 3]]) {
    assert.equal(parseOrgAuditUserIdFallback(value), expected, String(value))
  }
  for (const invalid of ['', '0', '-1', '1.5', 'x', 0, -1, 1.5, null, undefined]) {
    assert.equal(parseOrgAuditUserIdFallback(invalid), null, String(invalid))
  }
  assert.deepEqual(resolveOrgAuditUserFilter(7, ' 8 '), { userId: 8, fallbackError: false })
  assert.deepEqual(resolveOrgAuditUserFilter(7, 'x'), { userId: null, fallbackError: true })
  assert.deepEqual(resolveOrgAuditUserFilter(7, ''), { userId: 7, fallbackError: false })
  assert.deepEqual(resolveOrgAuditUserFilter('0', '   '), { userId: null, fallbackError: false })
  assert.equal(orgAuditUserFilterErrorKey(7, 'bad'), 'OrgAuditUserIdInvalid')
  assert.equal(orgAuditUserFilterErrorKey(7, ' 8 '), '')
  assert.equal(orgAuditUserFilterErrorKey(7, ''), '')

  const users = [
    { id: 2, username: 'alice' },
    { id: 3, username: '  ' },
    { id: 2, username: 'duplicate' },
    { id: 0, username: 'invalid' },
  ]
  assert.deepEqual(orgAuditUserOptions(users, 9), [
    { value: 2, label: 'alice' },
    { value: 3, label: '#3' },
    { value: 9, label: '#9' },
  ])
  assert.deepEqual(orgAuditUserOptions(users, 2), [
    { value: 2, label: 'alice' },
    { value: 3, label: '#3' },
  ])
  assert.deepEqual(orgAuditUserOptions(null, 5), [{ value: 5, label: '#5' }])
  assert.equal(orgAuditUserLabel(2, users), 'alice')
  assert.equal(orgAuditUserLabel(3, users), '#3')
  assert.equal(orgAuditUserLabel(9, users), '#9')
  assert.equal(orgAuditUserLabel(2, []), '#2')
  assert.equal(orgAuditUserLabel(0, users), '—')
  assert.equal(orgAuditUserLabel(undefined, users), '—')
  assert.equal(orgAuditLoginPeerLabel({ device_id: 'dev-1', uuid: 'uuid-1' }), 'dev-1')
  assert.equal(orgAuditLoginPeerLabel({ device_id: '', uuid: 'uuid-1' }), 'uuid-1')
  assert.equal(orgAuditLoginPeerLabel({ device_id: '  ', uuid: '  ' }), '—')
  assert.equal(orgAuditLoginPeerLabel(null), '—')
})

test('server audit action and result labels localize known values and keep raw fallback', () => {
  assert.equal(serverAuditActionLabel('peer_delete', keyTr), 'OrgAuditActionPeerDelete')
  assert.equal(serverAuditActionLabel('unknown_action', keyTr), 'unknown_action')
  assert.equal(serverAuditActionLabel('constructor', keyTr), 'constructor')
  assert.equal(serverAuditActionLabel('', keyTr), '—')
  assert.equal(serverAuditActionLabel(null, keyTr), '—')
  assert.equal(serverAuditActionKey('constructor'), null)
  assert.equal(serverAuditActionKey('peer_delete'), 'OrgAuditActionPeerDelete')
  assert.equal(serverAuditResultLabel('success', keyTr), 'OrgAuditResultSuccess')
  assert.equal(serverAuditResultLabel('partial', keyTr), 'OrgAuditResultPartial')
  assert.equal(serverAuditResultLabel('weird', keyTr), 'weird')
  assert.equal(serverAuditResultLabel('', keyTr), '—')
  assert.equal(serverAuditResultKey('toString'), null)
  assert.equal(serverAuditResultKey('failure'), 'OrgAuditResultFailure')
  assert.equal(serverAuditResultTagType('success'), 'success')
  assert.equal(serverAuditResultTagType('failure'), 'danger')
  assert.equal(serverAuditResultTagType('partial'), 'warning')
  assert.equal(serverAuditResultTagType('unknown'), 'info')
  assert.equal(serverAuditResultTagType('weird'), 'info')

  const actionOptions = serverAuditActionOptions(keyTr)
  assert.equal(actionOptions.length, ORG_SERVER_AUDIT_ACTIONS.length)
  for (const [index, action] of ORG_SERVER_AUDIT_ACTIONS.entries()) {
    assert.deepEqual(actionOptions[index], {
      value: action,
      label: ORG_SERVER_AUDIT_ACTION_LABEL_KEYS[action],
    })
    assert.match(actionOptions[index].label, /^OrgAuditAction/)
  }
  assert.deepEqual(serverAuditActionOptions(keyTr, 'future_action').at(-1), {
    value: 'future_action', label: 'future_action',
  })
  assert.equal(serverAuditActionOptions(keyTr, 'peer_delete').length, ORG_SERVER_AUDIT_ACTIONS.length)

  const resultOptions = serverAuditResultOptions(keyTr)
  assert.deepEqual(resultOptions.map(option => option.value), [...ORG_SERVER_AUDIT_RESULTS])
  assert.deepEqual(resultOptions.map(option => option.label), [
    'OrgAuditResultSuccess', 'OrgAuditResultFailure', 'OrgAuditResultUnknown', 'OrgAuditResultPartial',
  ])
  assert.deepEqual(serverAuditResultOptions(keyTr, 'future_result').at(-1), {
    value: 'future_result', label: 'future_result',
  })

  assert.equal(serverAuditOperatorLabel({ operator_user_id: 0, operator_name: 'ignored' }, 'System'), 'System')
  assert.equal(serverAuditOperatorLabel({ operator_user_id: 5, operator_name: 'alice' }, 'System'), 'alice')
  assert.equal(serverAuditOperatorLabel({ operator_user_id: 5, operator_name: '  ' }, 'System'), '#5')
  assert.equal(serverAuditOperatorLabel({ operator_user_id: '7', operator_name: '' }, 'System'), '#7')
  assert.equal(serverAuditOperatorLabel({ operator_user_id: null, operator_name: 'snap' }, 'System'), 'snap')
  assert.equal(serverAuditOperatorLabel({ operator_user_id: null, operator_name: '' }, 'System'), '—')
})

test('all backend server-audit actions and results have labels in every locale', () => {
  const backend = root('api/model/server_audit.go')
  const backendActions = [...backend.matchAll(/ServerAuditAction\w+\s*=\s*"([^"]+)"/g)]
    .map(match => match[1])
  const backendResults = [...backend.matchAll(/ServerAuditResult\w+\s*=\s*"([^"]+)"/g)]
    .map(match => match[1])
  assert.deepEqual(
    [...ORG_SERVER_AUDIT_ACTIONS].sort(),
    [...new Set(backendActions)].sort(),
    'server audit actions must match api/model/server_audit.go',
  )
  assert.deepEqual(
    [...ORG_SERVER_AUDIT_RESULTS].sort(),
    [...new Set(backendResults)].sort(),
    'server audit results must match api/model/server_audit.go',
  )

  const keys = new Set([
    ...ORG_SERVER_AUDIT_ACTIONS.map(action => ORG_SERVER_AUDIT_ACTION_LABEL_KEYS[action]),
    ...ORG_SERVER_AUDIT_RESULTS.map(result => ORG_SERVER_AUDIT_RESULT_LABEL_KEYS[result]),
    'OrgAudit', 'OrgAuditHelp', 'OrgAuditTabsLabel', 'OrgAuditReadOnlyNotice',
    'OrgAuditTabLogin', 'OrgAuditTabConnections', 'OrgAuditTabFiles', 'OrgAuditTabServer',
    'OrgAuditLoading', 'OrgAuditLoadFailed', 'OrgAuditEmptyTitle', 'OrgAuditEmptyHelp',
    'OrgAuditUserDirectoryUnavailable', 'OrgAuditUserDirectoryFallback',
    'OrgAuditUserIdFallback', 'OrgAuditUserIdFallbackPlaceholder', 'OrgAuditUserIdInvalid',
    'OrgAuditColumnTime', 'OrgAuditColumnAction', 'OrgAuditColumnOperator',
    'OrgAuditColumnObject', 'OrgAuditColumnResult', 'OrgAuditColumnContext',
    'OrgAuditFilterObjectId', 'OrgAuditFilterObjectGuid', 'OrgAuditOperatorSystem',
    'OrgErrorFeatureNotIncluded', 'OrgErrorLicenseExpired',
  ])
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
    for (const action of ORG_SERVER_AUDIT_ACTIONS) {
      const label = serverAuditActionLabel(action, key => catalogTr(lang, key))
      assert.ok(label && label !== action && label !== ORG_SERVER_AUDIT_ACTION_LABEL_KEYS[action], `${lang} action ${action}`)
    }
    for (const result of ORG_SERVER_AUDIT_RESULTS) {
      const label = serverAuditResultLabel(result, key => catalogTr(lang, key))
      assert.ok(label && label !== result && label !== ORG_SERVER_AUDIT_RESULT_LABEL_KEYS[result], `${lang} result ${result}`)
    }
    assert.equal(serverAuditActionLabel('future_action', key => catalogTr(lang, key)), 'future_action')
    assert.equal(serverAuditResultLabel('future_result', key => catalogTr(lang, key)), 'future_result')
  }
  for (const mapKey of Object.values(ORG_SERVER_AUDIT_ACTION_LABEL_KEYS)) {
    assert.match(mapKey, /^OrgAuditAction/)
  }
  for (const mapKey of Object.values(ORG_SERVER_AUDIT_RESULT_LABEL_KEYS)) {
    assert.match(mapKey, /^OrgAuditResult/)
  }
  assert.deepEqual(Object.keys(catalogs.ru).sort(), Object.keys(catalogs.en).sort())
  assert.deepEqual(Object.keys(catalogs.zh_CN).sort(), Object.keys(catalogs.en).sort())
})

test('audit row display formatting reuses audit helpers and safe file normalization', () => {
  const created = Date.parse('2026-01-10T09:00:00Z') / 1000
  const conn = formatAuditConnRow(
    { id: 1, created_at: '2026-01-10 09:00:00', created_at_unix: created, close_time: created + 1800 },
    'timezone unknown',
    { locale: 'en', timeZone: 'UTC' },
  )
  assert.equal(conn.created_at, '01/10/2026, 09:00:00 (UTC)')
  assert.equal(conn.close_time, '01/10/2026, 09:30:00 (UTC)')
  assert.equal('created_at_unix' in conn, false)
  const legacy = formatAuditConnRow(
    { created_at: '2026-01-10 09:00:00', close_time: 0 },
    'timezone unknown',
    { locale: 'en', timeZone: 'Asia/Tokyo' },
  )
  assert.equal(legacy.created_at, '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(legacy.close_time, '-')

  const fileRows = [
    { id: 1, info: JSON.stringify({ files: [['a.txt', 12], ['b.txt', '34']] }), is_file: false, created_at: '2026-01-10T09:00:00Z' },
    { id: 2, info: '{broken', created_at: '2026-01-10T09:00:00Z' },
    { id: 3, info: null, created_at: '2026-01-10T09:00:00Z' },
    { id: 4, info: JSON.stringify({ files: [['a.txt', 12], ['b.txt', 34]] }), is_file: true, created_at: '2026-01-10T09:00:00Z' },
    { id: 5, info: JSON.stringify({ files: [['a.txt', -1]] }), is_file: false, created_at: '2026-01-10T09:00:00Z' },
  ]
  const normalized = fileRows.map(row => normalizeFileAuditRow(row))
  assert.deepEqual(normalized[0].fileInfo, {
    files: [['a.txt', 12], ['b.txt', 34]], invalid: false, missing: false,
  })
  assert.deepEqual(normalized[1].fileInfo, { files: [], invalid: true, missing: false })
  assert.deepEqual(normalized[2].fileInfo, { files: [], invalid: false, missing: true })
  assert.deepEqual(normalized[3].fileInfo, { files: [], invalid: true, missing: false })
  assert.deepEqual(normalized[4].fileInfo, { files: [], invalid: true, missing: false })
  assert.equal(formatDateTime(normalized[0].created_at, {
    locale: 'en', timeZone: 'UTC', withTimeZone: true, fallback: '-',
  }), '01/10/2026, 09:00:00 (UTC)')
})

test('org audit view uses only read-only org endpoints and shared accessible primitives', () => {
  const audit = src('views/org/audit.vue')
  const directory = src('views/org/composables/useOrgAuditUserDirectory.ts')
  const clientSource = src('api/client.ts')
  const pureHelper = src('views/org/orgAudit.ts')
  const actionsHelper = src('views/org/orgAuditActions.ts')
  const clientImports = text => [...text.matchAll(/import\s*\{([^}]*)\}\s*from\s*'@\/api\/client'/g)]
    .flatMap(match => match[1].split(',').map(name => name.trim().split(/\s+as\s+/)[0]))
    .filter(Boolean)
  assert.deepEqual(clientImports(audit).sort(), [
    'orgAuditConnList', 'orgAuditFileList', 'orgLoginLogList', 'orgServerAuditList',
  ].sort())
  assert.deepEqual(clientImports(directory), ['orgUsers'])

  for (const [label, text] of [
    ['audit', audit], ['directory', directory], ['orgAudit', pureHelper], ['orgAuditActions', actionsHelper],
  ]) {
    for (const forbidden of [
      'loginLogList', 'auditConnList', 'auditFileList', 'serverAuditList',
      'peerList', 'userList', 'loadAllUsers', 'loadDirectoryRows',
      'actions-toolbar', 'ActionsToolbar', 'DeleteSelected', 'selectable', 'type="selection"',
      'batchDelete', 'loginLogRemove', 'loginLogBatchDelete', 'auditConnRemove', 'auditConnBatchDelete',
      'auditFileRemove', 'auditFileBatchDelete', 'serverAuditDelete', 'serverAuditBatchDelete',
      'exportCsv', 'downloadCsv', 'toExport', 'v-html', 'innerHTML',
      '/admin/login_log', '/admin/audit_conn', '/admin/audit_file', '/admin/server_audit',
      '/admin/peer', '/admin/user', '/admin/group',
    ]) {
      assert.equal(text.includes(forbidden), false, `${label} must not use ${forbidden}`)
    }
  }
  assert.equal(audit.includes('Delete'), false)
  assert.equal(audit.includes('Export'), false)
  assert.doesNotMatch(audit, /<el-checkbox|<el-radio|<el-upload/)

  for (const token of [
    "T('OrgAudit')", "T('OrgAuditHelp')", "T('OrgAuditReadOnlyNotice')", "T('OrgAuditTabsLabel')",
    '<page-header', '<page-section', '<filter-bar', '<data-table', '<el-pagination',
    '<app-tabs', 'historyRangeField(T)', 'createLatestListLoader',
    'orgErrorKey(error, orgStore.license)', 'directory-feedback', 'userDirectory.error',
    "T('OrgAuditUserDirectoryFallback')", "T('OrgAuditUserIdFallback')",
    'orgAuditUserFilterErrorKey(', 'loginFallbackErrorText', 'loginFallbackErrorKey',
    '#field-user_id_fallback', 'org-audit-user-id-fallback-error', 'org-audit__field-error',
    "aria-invalid", "aria-describedby", 'orgAuditUserOptions(', 'orgAuditUserLabel(', 'orgAuditLoginPeerLabel(',
    'formatAuditConnRow', "T('AuditUnknownTimezone')", 'normalizeFileAuditRow',
    'CellText', '<cell-text', 'DisclosureTooltip', '<disclosure-tooltip',
    'serverAuditActionOptions(T, serverQuery.action)',
    'serverAuditResultOptions(T, serverQuery.result)',
    'serverAuditActionLabel(', 'serverAuditResultLabel(', 'serverAuditOperatorLabel(',
    "T('OrgAuditOperatorSystem')", 'role="status"', 'role="alert"',
  ]) {
    assert.ok(audit.includes(token), `audit.vue missing ${token}`)
  }
  assert.equal((audit.match(/historyRangeField\(T\)/g) || []).length, 4)
  assert.equal((audit.match(/createLatestListLoader</g) || []).length, 4)
  assert.equal((audit.match(/<el-tab-pane\b/g) || []).length, 4)
  for (const name of ['login', 'connections', 'files', 'server']) {
    assert.ok(audit.includes(`name="${name}"`), name)
  }
  for (const id of ['org.audit.login', 'org.audit.connections', 'org.audit.files', 'org.audit.server']) {
    const pattern = new RegExp(`table-id="${id.replaceAll('.', '\\.')}"`, 'g')
    assert.equal((audit.match(pattern) || []).length, 1, id)
  }
  assert.match(audit, /<app-tabs[\s\S]*?:label="T\('OrgAuditTabsLabel'\)"/)

  for (const token of [
    'orgUsers as fetchOrgUsers', 'loadOrgUserDirectoryRows',
    'skipErrorMessage: true', 'skipAuthRedirect: true',
  ]) {
    assert.ok(directory.includes(token), `directory composable missing ${token}`)
  }
  assert.match(directory, /orgUsers as fetchOrgUsers/)

  const style = audit.slice(audit.indexOf('<style'))
  assert.doesNotMatch(style, /max-width/)

  const u5Client = clientSource.slice(clientSource.indexOf('U5 read-only audit'))
  assert.ok(u5Client.includes("'/admin/org/login_log/list'"))
  assert.ok(u5Client.includes("'/admin/org/audit_conn/list'"))
  assert.ok(u5Client.includes("'/admin/org/audit_file/list'"))
  assert.ok(u5Client.includes("'/admin/org/server_audit/list'"))
  assert.equal(u5Client.includes('adminApi.POST'), false)
  assert.equal(u5Client.includes('delete'), false)
  assert.equal(u5Client.includes('batchDelete'), false)
})
