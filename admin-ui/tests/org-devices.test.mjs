import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { loadOrgUserDirectoryRows } from '../src/utils/orgDirectory.ts'
import { ORG_ERROR_FALLBACK, orgErrorKey } from '../src/views/org/orgErrors.ts'
import {
  ORG_DEVICE_GROUP_NAME_MAX,
  ORG_DEVICE_PAGE_SIZES,
  ORG_DEVICE_SORT_FIELDS,
  buildOrgDeviceGroupCreatePayload,
  buildOrgDeviceGroupDeletePayload,
  buildOrgDeviceGroupUpdatePayload,
  buildOrgPeerDeletePayload,
  buildOrgPeerStatusPayload,
  isOrgDeviceGroupNotFoundError,
  isOrgDeviceNotFoundError,
  nonNegativeOrgDeviceId,
  normalizeOrgDeviceGroupName,
  orgDeviceActionState,
  orgDeviceGroupOptions,
  orgDeviceListQuery,
  orgDeviceMatchStateKey,
  orgDeviceMatchStateTagType,
  orgDeviceOwnerOptions,
  orgDeviceStatusHint,
  orgPeerAssignErrorKey,
  parseOrgDeviceGroupId,
  parseOrgDeviceIdFallback,
  parseOrgDeviceRowId,
  resolveOrgPeerAssignSelection,
  validateOrgDeviceGroupName,
} from '../src/views/org/orgDevices.ts'
import {
  PEER_STATUS_DISABLED,
  PEER_STATUS_ENABLED,
  deleteOutcomeMessageKey,
  peerAssignPayload,
} from '../src/views/peer/peerManagement.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(src(`utils/i18n/${lang}.json`)),
]))

test('device list query parser normalizes every AdminPeerQuery filter without leaking invalid values', () => {
  assert.deepEqual([...ORG_DEVICE_SORT_FIELDS], ['id', 'hostname', 'last_online_time', 'created_at'])
  assert.deepEqual([...ORG_DEVICE_PAGE_SIZES], [10, 20, 50, 100])
  assert.deepEqual(orgDeviceListQuery({
    page: '3', page_size: '50', id: ' 123 ', hostname: ' host ', alias: ' Al ', username: ' alice ',
    ip: ' 10.0.0.1 ', presence: 'online', match_state: '1', assignment_state: '2', group_id: '0',
    time_ago: '-3600', uuids: ' uuid ', sort_by: 'hostname', sort_order: 'desc', secret: 'x',
  }), {
    page: 3, page_size: 50, id: '123', hostname: 'host', alias: 'Al', username: 'alice',
    ip: '10.0.0.1', presence: 'online', match_state: 1, assignment_state: 2, group_id: 0,
    time_ago: -3600, uuids: 'uuid', sort_by: 'hostname', sort_order: 'desc',
  })
  assert.deepEqual(orgDeviceListQuery({
    page: '-2', page_size: '-1', presence: 'bad', match_state: '9', assignment_state: '3',
    group_id: '-1', time_ago: 'x', sort_by: 'uuid', sort_order: 'desc', id: ['a'], hostname: 4,
  }), { page: 1, page_size: 10 })
  assert.deepEqual(orgDeviceListQuery({ sort_by: 'created_at', sort_order: 'asc' }), {
    page: 1, page_size: 10, sort_by: 'created_at', sort_order: 'asc',
  })
  assert.equal(parseOrgDeviceRowId(' 12 '), 12)
  assert.equal(parseOrgDeviceGroupId(' 4 '), 4)
  assert.equal(parseOrgDeviceIdFallback(' 9 '), 9)
  assert.equal(nonNegativeOrgDeviceId(0), 0)
  assert.equal(nonNegativeOrgDeviceId('0'), 0)
  for (const invalid of [0, -1, 'x', 1.5, null, undefined]) {
    assert.equal(parseOrgDeviceRowId(invalid), null, String(invalid))
    assert.equal(parseOrgDeviceGroupId(invalid), null, String(invalid))
    assert.equal(parseOrgDeviceIdFallback(invalid), null, String(invalid))
  }
})

test('device action state keeps status mutations to matched rows and confirmed states', () => {
  assert.deepEqual(orgDeviceActionState({ match_state: 0 }), {
    matched: false, enableDisabled: true, disableDisabled: true,
  })
  assert.deepEqual(orgDeviceActionState({ match_state: 1, hbbs_status: 0, hbbs_status_at: 10 }), {
    matched: true, enableDisabled: true, disableDisabled: false,
  })
  assert.deepEqual(orgDeviceActionState({ match_state: 1, hbbs_status: 1, hbbs_status_at: 10 }), {
    matched: true, enableDisabled: false, disableDisabled: true,
  })
  assert.deepEqual(orgDeviceActionState({ match_state: 1, hbbs_status: null, hbbs_status_at: 0 }), {
    matched: true, enableDisabled: false, disableDisabled: false,
  })
  assert.equal(orgDeviceMatchStateKey(1), 'PeerMatchStateMatched')
  assert.equal(orgDeviceMatchStateKey(undefined), 'DashboardUnknown')
  assert.equal(orgDeviceMatchStateTagType(1), 'success')
  assert.equal(orgDeviceMatchStateTagType(2), 'danger')
  assert.equal(orgDeviceMatchStateTagType(3), 'warning')
  assert.equal(orgDeviceMatchStateTagType(0), 'info')
  assert.equal(orgDeviceStatusHint({ hbbs_status: null, hbbs_status_at: 0 }, null, key => key),
    'PeerStatusUnknownHint')
  assert.equal(orgDeviceStatusHint({ hbbs_status: 0, hbbs_status_at: 10 }, '2026-01-01',
    (key, params) => `${key}:${params?.time}`), 'PeerStatusConfirmedAt:2026-01-01')
  assert.equal(orgDeviceStatusHint({ hbbs_status: 0, hbbs_status_at: 10 }, null,
    (key, params) => params ? `${key}:${params.reason}` : key), 'PeerStatusConfirmedUnavailable:DashboardUnknown')
})

test('status and delete payload builders validate row ids and status values', () => {
  assert.deepEqual(buildOrgPeerStatusPayload(9, 0), { row_id: 9, status: 0 })
  assert.deepEqual(buildOrgPeerStatusPayload('9', 1), { row_id: 9, status: 1 })
  for (const [rowId, status] of [[0, 0], [9, 2], [9, '1'], [-1, 1], [9, null]]) {
    assert.equal(buildOrgPeerStatusPayload(rowId, status), null, `${rowId}/${status}`)
  }
  assert.deepEqual(buildOrgPeerDeletePayload(9), { row_id: 9 })
  assert.equal(buildOrgPeerDeletePayload(0), null)
  assert.equal(PEER_STATUS_ENABLED, 0)
  assert.equal(PEER_STATUS_DISABLED, 1)
  assert.equal(deleteOutcomeMessageKey({ result: 'deleted' }), 'PeerDeleteDone')
  assert.equal(deleteOutcomeMessageKey({ result: 'unknown' }), 'PeerDeleteUnknown')
  assert.equal(isOrgDeviceNotFoundError({ code: 101, message: 'Item not found.' }), true)
  assert.equal(isOrgDeviceNotFoundError({ response: { status: 404, data: {} } }), true)
  assert.equal(isOrgDeviceNotFoundError({ code: 403, message: 'NoAccess' }), false)
  assert.equal(isOrgDeviceGroupNotFoundError({ code: 101, message: 'Item not found.' }), true)
  assert.equal(isOrgDeviceGroupNotFoundError({ code: 500, message: 'failed' }), false)
})

test('organization validation and entitlement errors map to localized keys for devices', () => {
  const cases = [
    [{ code: 101, message: 'Item not found.' }, 'OrgErrorItemNotFound'],
    [{ code: 101, message: 'Данные не найдены.' }, 'OrgErrorItemNotFound'],
    [{ code: 101, message: '数据不存在。' }, 'OrgErrorItemNotFound'],
    [{ code: 101, message: 'Params validation failed.' }, 'OrgErrorParamsInvalid'],
    [{ code: 101, message: 'Params validation failed.json: bade' }, 'OrgErrorParamsInvalid'],
    [{ code: 101, message: 'the operation failed.peer lifecycle outcome unconfirmed' }, 'OrgErrorOperationFailed'],
    [{ code: 101, message: 'unknown validation failure' }, ORG_ERROR_FALLBACK],
    [{ code: 402, message: 'license expired' }, 'OrgErrorLicenseExpired'],
    [{ code: 402, message: 'feature not included in the current license' }, 'OrgErrorFeatureNotIncluded'],
    [{ code: 409, message: 'quota exceeded: managed_devices (3/2)' }, 'OrgErrorQuotaExceeded'],
    [{ code: 403, message: 'NoAccess' }, 'OrgErrorPermissionDenied'],
    [{ code: 403, message: 'target privilege denied' }, 'OrgErrorPermissionDenied'],
  ]
  for (const [error, expected] of cases) {
    assert.equal(orgErrorKey(error), expected, JSON.stringify(error))
  }
  assert.equal(
    orgErrorKey({ response: { status: 101, data: { message: 'Params validation failed.' } } }),
    'OrgErrorParamsInvalid',
  )
})

test('group-directory failure blocks only changed options and keeps unchanged group omitted', () => {
  const row = { row_id: 9, user_id: 5, group_id: 3, assignment_state: 2, match_state: 1 }
  const payloadFor = (input, verifyOwner = false) => {
    const result = resolveOrgPeerAssignSelection({ row, ...input })
    if (!result.ok) return result
    return peerAssignPayload(row, result.userId, result.groupId, verifyOwner)
  }
  assert.deepEqual(payloadFor({
    userId: 5, groupId: 3, groupDirectoryFailed: true, groupFallbackId: '',
  }), { row_id: 9 })
  assert.deepEqual(payloadFor({
    userId: 7, groupId: 3, groupDirectoryFailed: true, groupFallbackId: '',
  }), { row_id: 9, user_id: 7 })
  assert.deepEqual(payloadFor({
    userId: 0, groupId: 3, groupDirectoryFailed: true, groupFallbackId: '',
  }), { row_id: 9, user_id: 0 })
  assert.deepEqual(payloadFor({
    userId: 5, groupId: 0, groupDirectoryFailed: true, groupFallbackId: '',
  }), { row_id: 9, group_id: 0 })
  assert.deepEqual(payloadFor({
    userId: 5, groupId: 3, groupDirectoryFailed: true, groupFallbackId: ' 7 ',
  }), { row_id: 9, group_id: 7 })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 5, groupId: 7, groupDirectoryFailed: true, groupFallbackId: '',
  }), { ok: false, reason: 'group_changed_without_directory' })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 5, groupId: 3, groupDirectoryFailed: true, groupFallbackId: 'x',
  }), { ok: false, reason: 'invalid_group_fallback' })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 5, groupId: 3, groupDirectoryFailed: true, groupFallbackId: ' 7 ',
  }), { ok: true, userId: 5, groupId: 7 })
})

test('user-directory failure allows unchanged or cleared owner and group-only changes', () => {
  const row = { row_id: 9, user_id: 5, group_id: 3, assignment_state: 2, match_state: 1 }
  const payloadFor = (input, verifyOwner = false) => {
    const result = resolveOrgPeerAssignSelection({ row, ...input })
    if (!result.ok) return result
    return peerAssignPayload(row, result.userId, result.groupId, verifyOwner)
  }
  assert.deepEqual(payloadFor({
    userId: 5, groupId: 3, userDirectoryFailed: true, userFallbackId: '',
  }), { row_id: 9 })
  assert.deepEqual(payloadFor({
    userId: 5, groupId: 4, userDirectoryFailed: true, userFallbackId: '',
  }), { row_id: 9, group_id: 4 })
  assert.deepEqual(payloadFor({
    userId: 0, groupId: 3, userDirectoryFailed: true, userFallbackId: '',
  }), { row_id: 9, user_id: 0 })
  assert.deepEqual(payloadFor({
    userId: 5, groupId: 3, userDirectoryFailed: true, userFallbackId: ' 8 ',
  }), { row_id: 9, user_id: 8 })
  assert.deepEqual(payloadFor({
    userId: 0, groupId: 0, userDirectoryFailed: true, userFallbackId: '',
    groupDirectoryFailed: true, groupFallbackId: '',
  }), { row_id: 9, user_id: 0, group_id: 0 })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 7, groupId: 3, userDirectoryFailed: true, userFallbackId: '',
  }), { ok: false, reason: 'owner_changed_without_directory' })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 5, groupId: 3, userDirectoryFailed: true, userFallbackId: 'x',
  }), { ok: false, reason: 'invalid_owner_fallback' })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 'bad', groupId: 3,
  }), { ok: false, reason: 'invalid_owner' })
  assert.deepEqual(resolveOrgPeerAssignSelection({
    row, userId: 5, groupId: 'bad',
  }), { ok: false, reason: 'invalid_group' })
  assert.deepEqual(payloadFor({ userId: 5, groupId: 3 }, true), { row_id: 9, user_id: 5 })
  assert.deepEqual(orgPeerAssignErrorKey('invalid_owner_fallback'), 'OrgDeviceOwnerIdInvalid')
  assert.deepEqual(orgPeerAssignErrorKey('invalid_group_fallback'), 'OrgDeviceGroupIdInvalid')
  assert.equal(orgPeerAssignErrorKey('owner_changed_without_directory'), 'OrgDeviceOwnerChangedWithoutDirectory')
  assert.equal(orgPeerAssignErrorKey('group_changed_without_directory'), 'OrgDeviceGroupChangedWithoutDirectory')
  assert.equal(orgPeerAssignErrorKey('invalid_owner'), 'OrgDeviceOwnerInvalid')
  assert.equal(orgPeerAssignErrorKey('invalid_group'), 'OrgDeviceGroupInvalid')
})

test('owner and group options mark disabled users and keep unknown current values selectable', () => {
  const users = [
    { id: 1, username: 'alice', status: 1 },
    { id: 2, username: 'bob', status: 2 },
    { id: 3, username: '  ', status: 1 },
    { id: 1, username: 'duplicate', status: 1 },
    { id: 0, username: 'invalid', status: 1 },
  ]
  assert.deepEqual(orgDeviceOwnerOptions(users, 9), [
    { id: 1, label: 'alice', blocked: false, disabled: false, fallback: false },
    { id: 2, label: 'bob', blocked: true, disabled: true, fallback: false },
    { id: 3, label: '#3', blocked: false, disabled: false, fallback: false },
    { id: 9, label: '#9', blocked: false, disabled: false, fallback: true },
  ])
  assert.equal(orgDeviceOwnerOptions(users, 1).some(option => option.fallback), false)
  assert.equal(orgDeviceOwnerOptions([{ id: 4, username: 'unknown-status' }], 4)[0].blocked, true)
  assert.deepEqual(orgDeviceOwnerOptions(null, 6), [
    { id: 6, label: '#6', blocked: false, disabled: false, fallback: true },
  ])
  assert.deepEqual(orgDeviceGroupOptions([
    { id: 4, name: 'Office' },
    { id: 5, name: '  ' },
    { id: 4, name: 'Duplicate' },
  ], 9), [
    { id: 4, label: 'Office', fallback: false },
    { id: 5, label: '#5', fallback: false },
    { id: 9, label: '#9', fallback: true },
  ])
  assert.deepEqual(orgDeviceGroupOptions(null, 7), [{ id: 7, label: '#7', fallback: true }])
})

test('device group names validate and normalize client-side only', () => {
  assert.equal(ORG_DEVICE_GROUP_NAME_MAX, 128)
  const existing = [{ id: 4, name: 'Office' }, { id: 5, name: '  Lab  ' }]
  assert.equal(normalizeOrgDeviceGroupName('  Lab  '), 'Lab')
  assert.deepEqual(validateOrgDeviceGroupName('  New  ', existing), { ok: true, name: 'New' })
  assert.deepEqual(validateOrgDeviceGroupName('   ', existing), {
    ok: false, errorKey: 'OrgDeviceGroupNameRequired',
  })
  assert.deepEqual(validateOrgDeviceGroupName('a'.repeat(129), existing), {
    ok: false, errorKey: 'OrgDeviceGroupNameTooLong',
  })
  assert.deepEqual(validateOrgDeviceGroupName('office', existing), {
    ok: false, errorKey: 'OrgDeviceGroupNameDuplicate',
  })
  assert.deepEqual(validateOrgDeviceGroupName(' lab ', existing, 5), { ok: true, name: 'lab' })
  assert.deepEqual(validateOrgDeviceGroupName(' Lab ', existing, 4), {
    ok: false, errorKey: 'OrgDeviceGroupNameDuplicate',
  })
  assert.deepEqual(buildOrgDeviceGroupCreatePayload(' Office '), { name: 'Office' })
  assert.equal(buildOrgDeviceGroupCreatePayload('  '), null)
  assert.equal(buildOrgDeviceGroupCreatePayload('a'.repeat(129)), null)
  assert.deepEqual(buildOrgDeviceGroupUpdatePayload('4', ' Lab '), { id: 4, name: 'Lab' })
  assert.equal(buildOrgDeviceGroupUpdatePayload(0, 'Lab'), null)
  assert.deepEqual(buildOrgDeviceGroupDeletePayload('4', 'Office'), { id: 4, name: 'Office' })
  assert.equal(buildOrgDeviceGroupDeletePayload(0, 'Office'), null)
})

test('device owner directory keeps username order and U4 views wire only org endpoints', async () => {
  const calls = []
  const rows = await loadOrgUserDirectoryRows(async (params, options) => {
    calls.push([params, options])
    return { code: 0, data: { total: 1, list: [{ id: 2, username: 'alice', status: 1 }] } }
  }, 2)
  assert.deepEqual(rows.map(row => row.id), [2])
  assert.deepEqual(calls, [[
    { page: 1, page_size: 2, sort_by: 'username', sort_order: 'asc' },
    { skipErrorMessage: true, skipAuthRedirect: true },
  ]])
  assert.match(src('utils/orgDirectory.ts'), /sort_by:\s*'username'/)

  const devices = src('views/org/devices.vue')
  const groups = src('views/org/deviceGroups.vue')
  const drawer = src('views/org/components/OrgDeviceDetailDrawer.vue')
  const clientImports = text => [...text.matchAll(/import\s*\{([^}]*)\}\s*from\s*'@\/api\/client'/g)]
    .flatMap(match => match[1].split(',').map(name => name.trim().split(/\s+as\s+/)[0]))
    .filter(Boolean)
  assert.deepEqual(clientImports(devices).sort(), [
    'orgDeviceGroupList', 'orgPeerAssign', 'orgPeerDelete', 'orgPeerList', 'orgPeerStatus', 'orgUsers',
  ].sort())
  assert.deepEqual(clientImports(groups).sort(), [
    'orgDeviceGroupCreate', 'orgDeviceGroupDelete', 'orgDeviceGroupDetail',
    'orgDeviceGroupList', 'orgDeviceGroupUpdate',
  ].sort())
  assert.deepEqual(clientImports(drawer), ['orgPeerDetail'])

  for (const [label, text] of [['devices', devices], ['groups', groups], ['drawer', drawer]]) {
    for (const forbidden of [
      'userList', 'peerList', 'deviceGroupList', 'loadAllUsers', 'ColumnSetting',
      'userCreate', 'userUpdate', 'userRemove', 'userUpdateStatus',
      'orgUserList', 'actions-toolbar', 'ActionsToolbar', 'DeleteSelected',
      'selectable', 'type="selection"', 'useBulkRemove', '/admin/user', '/admin/peer',
      '/admin/group', '/admin/device_group', 'serverMetrics', 'dashboardStats',
    ]) {
      assert.equal(text.includes(forbidden), false, `${label} must not use ${forbidden}`)
    }
    const style = text.slice(text.indexOf('<style'))
    assert.doesNotMatch(style, /^\s*max-width:\s/m, `${label} has a per-view max-width cap`)
    assert.doesNotMatch(text, /<el-form[^>]*\binline\b/, label)
  }
  for (const forbidden of [
    'Import', 'Export', 'ColumnSetting', 'connectByClient', 'toEdit', 'toExport', 'toImport',
    'AddToAddressBook', 'RowWebClient', 'orgPeerUpdate', 'peerUpdate', 'peerImport', 'peerBatchDelete',
  ]) {
    assert.equal(devices.includes(forbidden), false, `devices must not expose ${forbidden}`)
  }
  assert.match(devices, /loadOrgUserDirectoryRows\(/)
  assert.match(devices, /orgUsers as fetchOrgUsers/)
  assert.match(devices, /loadDirectoryRows(?:<[^>]+>)?\(/)
  assert.match(devices, /orgDeviceGroupList\(/)
  assert.match(devices, /<page-header\s+:title="T\('OrgDevices'\)"\s+:subtitle="T\('OrgDevicesHelp'\)"/)
  assert.equal((devices.match(/<page-section\b/g) || []).length, 1)
  assert.match(devices, /<filter-bar\s+:fields="filterFields"\s+:filters="listQuery"\s+@filter="handlerQuery"/)
  assert.match(devices, /table-id="org\.devices"/)
  assert.match(devices, /class="list-footer__count"[\s\S]*?<el-pagination/)
  assert.match(devices, /<org-device-detail-drawer/)
  assert.match(devices, /<directory-feedback/)
  assert.match(devices, /<peer-presence/)
  assert.match(devices, /<disclosure-tooltip/)
  assert.match(devices, /<row-actions/)
  assert.equal((devices.match(/<app-dialog\b/g) || []).length, 2)
  assert.match(devices, /@submit\.prevent="submitAssign"/)
  assert.match(devices, /@confirm="submitAssign"/)
  assert.match(devices, /@confirm="submitDelete"/)
  assert.match(devices, /id: 'details'[\s\S]*id: 'enableDevice'[\s\S]*id: 'disableDevice'[\s\S]*id: 'assign'[\s\S]*id: 'delete'/)
  assert.match(devices, /orgStore\.invalidateMutationCaches\(\)/)
  assert.match(devices, /orgErrorKey\(error, orgStore\.license\)/)
  assert.match(devices, /resolveOrgPeerAssignSelection\(/)
  assert.match(devices, /peerAssignPayload\(/)
  assert.match(devices, /orgDeviceActionState\(/)
  assert.match(devices, /orgDeviceListQuery\(/)
  assert.match(devices, /orgDeviceOwnerOptions\(users\.value, assignDialog\.userId\)/)
  assert.match(devices, /orgDeviceGroupOptions\(deviceGroups\.value, assignDialog\.groupId\)/)
  assert.doesNotMatch(devices, /orgDeviceOwnerOptions\(users\.value, assignDialog\.row\?\.user_id\)/)
  assert.doesNotMatch(devices, /orgDeviceGroupOptions\(deviceGroups\.value, assignDialog\.row\?\.group_id\)/)
  assert.match(devices, /role="alert"/)
  assert.match(devices, /role="status"/)
  assert.match(devices, /orgStore\.can\(ORG_PERMISSION\.devicesUpdate\)/)
  assert.match(devices, /orgStore\.can\(ORG_PERMISSION\.devicesAssign\)/)
  assert.match(devices, /orgStore\.can\(ORG_PERMISSION\.devicesDelete\)/)
  assert.match(devices, /visible: state\.matched && canUpdateDevices\.value/)
  assert.match(devices, /visible: state\.matched && canAssignDevices\.value/)
  assert.match(devices, /visible: state\.matched && canDeleteDevices\.value/)
  assert.match(devices, /v-if="canAssignDevices"/)
  assert.match(devices, /v-if="canDeleteDevices"/)
  assert.match(devices, /if \(!canUpdateDevices\.value\) return/)
  assert.match(devices, /if \(!canAssignDevices\.value \|\|/)
  assert.match(devices, /if \(!canDeleteDevices\.value \|\|/)
  assert.doesNotMatch(devices, /org_admin|org_operator|org_auditor|org_member/)

  assert.match(drawer, /<app-drawer/)
  assert.match(drawer, /:show-confirm="false"/)
  assert.match(drawer, /orgPeerDetail\(/)
  assert.match(drawer, /isOrgDeviceNotFoundError\(/)
  assert.match(drawer, /presence_snapshot_at/)
  assert.match(drawer, /<peer-presence/)
  assert.match(drawer, /<copyable-text/)
  assert.match(drawer, /T\('Retry'\)/)
  assert.match(drawer, /role="status"/)
  assert.match(drawer, /role="alert"/)
  assert.doesNotMatch(drawer, /<el-input|<el-form|<el-select|<el-checkbox|<el-radio|@submit/)

  assert.match(groups, /<page-header\s+:title="T\('OrgDeviceGroups'\)"\s+:subtitle="T\('OrgDeviceGroupsHelp'\)"/)
  assert.equal((groups.match(/<page-section\b/g) || []).length, 1)
  assert.match(groups, /<filter-bar\s+:fields="filterFields"\s+:filters="listQuery"\s+@filter="handlerQuery"/)
  assert.match(groups, /table-id="org\.device-groups"/)
  assert.match(groups, /class="list-footer__count"[\s\S]*?<el-pagination/)
  assert.match(groups, /<empty-state/)
  assert.match(groups, /OrgDeviceGroupsEmptyTitle/)
  assert.match(groups, /@click="openCreate"/)
  assert.match(groups, /orgDeviceGroupDetail\(/)
  assert.match(groups, /isOrgDeviceGroupNotFoundError\(/)
  assert.match(groups, /validateOrgDeviceGroupName\(/)
  assert.match(groups, /buildOrgDeviceGroupCreatePayload\(/)
  assert.match(groups, /buildOrgDeviceGroupUpdatePayload\(/)
  assert.match(groups, /buildOrgDeviceGroupDeletePayload\(/)
  assert.equal((groups.match(/<app-dialog\b/g) || []).length, 2)
  assert.match(groups, /@submit\.prevent="submit"/)
  assert.match(groups, /OrgDeviceGroupDeleteConfirm/)
  assert.match(groups, /OrgDeviceGroupDeleteHelp/)
  assert.match(groups, /<loading-state/)
  assert.match(groups, /orgStore\.invalidateMutationCaches\(\)/)
  assert.match(groups, /orgErrorKey\(error, orgStore\.license\)/)
  assert.match(groups, /role="alert"/)
  assert.match(groups, /role="status"/)
  assert.match(groups, /orgStore\.can\(ORG_PERMISSION\.groupsManage\)/)
  assert.match(groups, /v-if="canManageGroups" type="primary" @click="openCreate"/)
  assert.match(groups, /if \(canManageGroups\.value\)[\s\S]*?list\.push\(\{ label: T\('Actions'\)/)
  assert.match(groups, /if \(!canManageGroups\.value\) return \[\]/)
  assert.match(groups, /if \(!canManageGroups\.value\) return/)
  assert.match(groups, /v-if="canManageGroups"[\s\S]*?:title="formDialogTitle"/)
  assert.doesNotMatch(groups, /org_admin|org_operator|org_auditor|org_member/)
})

test('new device and device-group locale keys exist in every catalog', () => {
  const keys = [
    'OrgErrorItemNotFound', 'OrgErrorParamsInvalid', 'OrgErrorOperationFailed',
    'OrgDevicesLoadFailed', 'OrgDevicesOwnerDirectoryUnavailable', 'OrgDevicesGroupDirectoryUnavailable',
    'OrgDevicesOwnerDirectoryFallback', 'OrgDevicesGroupDirectoryFallback',
    'OrgDeviceDetails', 'OrgDeviceDetailTitle', 'OrgDeviceLoading', 'OrgDeviceDetailLoadFailed',
    'OrgDeviceNotFound', 'OrgDeviceOwnerIdFallback', 'OrgDeviceOwnerIdFallbackHelp',
    'OrgDeviceGroupIdFallback', 'OrgDeviceGroupIdFallbackHelp', 'OrgDeviceOwnerIdInvalid',
    'OrgDeviceGroupIdInvalid', 'OrgDeviceOwnerInvalid', 'OrgDeviceGroupInvalid',
    'OrgDeviceOwnerChangedWithoutDirectory', 'OrgDeviceGroupChangedWithoutDirectory',
    'OrgDeviceOwnerBlockedOption', 'OrgDeviceDeleteTitle', 'OrgDeviceGroupsLoadFailed',
    'OrgDeviceGroupsEmptyTitle', 'OrgDeviceGroupsEmptyHelp', 'OrgDeviceGroupCreateTitle',
    'OrgDeviceGroupEditTitle', 'OrgDeviceGroupNameRequired', 'OrgDeviceGroupNameTooLong',
    'OrgDeviceGroupNameDuplicate', 'OrgDeviceGroupNotFound', 'OrgDeviceGroupLoading',
    'OrgDeviceGroupDetailLoadFailed', 'OrgDeviceGroupDeleteTitle', 'OrgDeviceGroupDeleteConfirm',
    'OrgDeviceGroupDeleteHelp',
  ]
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
    assert.match(catalog.OrgDeviceGroupDeleteConfirm.One, /\{name\}/, `${lang} delete name placeholder`)
    assert.match(catalog.OrgDeviceOwnerBlockedOption.One, /\{username\}/, `${lang} owner placeholder`)
  }
})
