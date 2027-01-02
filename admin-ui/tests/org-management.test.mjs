import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  ORGANIZATION_ACTION_LABEL_KEYS,
  ORGANIZATION_MANAGEMENT_FALLBACK,
  buildOrganizationCreatePayload,
  buildOrganizationUpdatePayload,
  createDefaultOrganizationForm,
  isOrganizationNotFoundError,
  normalizeOrganizationName,
  normalizeOrganizationRows,
  organizationDeleteNameMatches,
  organizationListRouteQuery,
  organizationManagementErrorKey,
  organizationNameErrorKey,
  organizationResponseMatches,
  organizationRowActionIds,
  organizationRowId,
  organizationRowIdLabel,
  organizationSeatLimitErrorKey,
  organizationSeatLimitText,
  organizationStatusLabelKey,
  organizationStatusTagType,
  parseOrganizationSeatLimit,
  readOrganizationListContext,
} from '../src/views/organizations/organizationAdmin.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(src(`utils/i18n/${lang}.json`)),
]))
const keyTr = key => key

test('organization list query reading supports pagination deep links without org_id', () => {
  assert.deepEqual(readOrganizationListContext({ page: '3', page_size: '50', org_id: '2' }), {
    page: 3,
    page_size: 50,
  })
  assert.deepEqual(readOrganizationListContext({ page: '0', page_size: '500', org_id: '2' }), {
    page: 1,
    page_size: 10,
  })
  assert.deepEqual(readOrganizationListContext({}), { page: 1, page_size: 10 })
  assert.deepEqual(organizationListRouteQuery({ page: '2', page_size: '100', org_id: '9', name: 'x' }), {
    page: '2',
    page_size: '100',
  })
})

test('organization name and seat limit validation mirror backend constraints', () => {
  for (const value of ['', '   ', null, undefined]) {
    assert.equal(organizationNameErrorKey(value), 'OrganizationsNameRequired', String(value))
  }
  assert.equal(organizationNameErrorKey('Org'), '')
  assert.equal(organizationNameErrorKey(` ${'a'.repeat(128)} `), '')
  assert.equal(organizationNameErrorKey('a'.repeat(129)), 'OrganizationsNameTooLong')
  assert.equal(organizationNameErrorKey('😀'.repeat(128)), '')
  assert.equal(organizationNameErrorKey('😀'.repeat(129)), 'OrganizationsNameTooLong')
  assert.equal(organizationNameErrorKey(' a '), '')

  assert.equal(parseOrganizationSeatLimit('0'), 0)
  assert.equal(parseOrganizationSeatLimit(' 12 '), 12)
  assert.equal(parseOrganizationSeatLimit(0), 0)
  assert.equal(parseOrganizationSeatLimit('05'), 5)
  for (const value of ['', ' ', '-1', '1.5', 'abc', '1e3', null, undefined, -1, 1.5, NaN, Infinity]) {
    assert.equal(parseOrganizationSeatLimit(value), null, String(value))
  }
  assert.equal(parseOrganizationSeatLimit('999999999999999999999'), null)
  assert.equal(organizationSeatLimitErrorKey('0'), '')
  assert.equal(organizationSeatLimitErrorKey('12'), '')
  for (const value of ['', '-1', '1.5', 'abc', undefined]) {
    assert.equal(organizationSeatLimitErrorKey(value), 'OrganizationsSeatLimitInvalid', String(value))
  }

  const defaults = createDefaultOrganizationForm()
  assert.deepEqual(defaults, { name: '', seat_limit: '0' })
  assert.equal(normalizeOrganizationName('  Alpha  '), 'Alpha')
})

test('create and update payload builders trim accepted fields and omit unchanged values', () => {
  assert.deepEqual(buildOrganizationCreatePayload({ name: ' Alpha ', seat_limit: '05' }), {
    name: 'Alpha',
    seat_limit: 5,
  })
  assert.equal(buildOrganizationCreatePayload({ name: '   ', seat_limit: '0' }), null)
  assert.equal(buildOrganizationCreatePayload({ name: 'Alpha', seat_limit: '-1' }), null)

  const baseline = { name: 'Alpha', seat_limit: 5 }
  assert.equal(buildOrganizationUpdatePayload(7, baseline, { name: 'Alpha', seat_limit: '5' }), null)
  assert.equal(buildOrganizationUpdatePayload(7, baseline, { name: ' Alpha ', seat_limit: '5' }), null)
  const renamed = buildOrganizationUpdatePayload(7, baseline, { name: 'Beta', seat_limit: '5' })
  assert.deepEqual(renamed, { id: 7, name: 'Beta' })
  assert.equal('seat_limit' in renamed, false)
  const reseated = buildOrganizationUpdatePayload(7, baseline, { name: 'Alpha', seat_limit: '10' })
  assert.deepEqual(reseated, { id: 7, seat_limit: 10 })
  assert.equal('name' in reseated, false)
  const both = buildOrganizationUpdatePayload(7, baseline, { name: ' Beta ', seat_limit: '0' })
  assert.deepEqual(both, { id: 7, name: 'Beta', seat_limit: 0 })
  assert.equal('status' in both, false)
  assert.equal(buildOrganizationUpdatePayload(0, baseline, { name: 'Beta', seat_limit: '5' }), null)
  assert.equal(buildOrganizationUpdatePayload(7, baseline, { name: '', seat_limit: '5' }), null)
  assert.equal(buildOrganizationUpdatePayload(7, baseline, { name: 'Beta', seat_limit: '-1' }), null)
})

test('organization list normalization preserves disabled rows and unlimited seat values', () => {
  const rows = normalizeOrganizationRows([
    { id: '4', name: 'Four', seat_limit: '0', status: 1, extra: 'kept' },
    { id: 5, name: 'Five', seat_limit: 25, status: 0 },
    null,
    'invalid',
    { id: 0, name: 'Bad id', seat_limit: -3, status: 9 },
  ])
  assert.equal(rows.length, 3)
  assert.equal(rows[0].id, 4)
  assert.equal(rows[0].seat_limit, 0)
  assert.equal(rows[0].status, 1)
  assert.equal(rows[0].extra, 'kept')
  assert.equal(rows[1].id, 5)
  assert.equal(rows[1].status, 0)
  assert.equal(rows[2].id, undefined)
  assert.equal(rows[2].seat_limit, undefined)
  assert.equal(rows[2].status, undefined)
  assert.deepEqual(normalizeOrganizationRows(null), [])
  assert.deepEqual(normalizeOrganizationRows('rows'), [])

  assert.equal(organizationSeatLimitText(0, keyTr), 'OrganizationsUnlimited')
  assert.equal(organizationSeatLimitText(5, keyTr), '5')
  for (const value of [undefined, null, '', -1, 1.5, 'x']) {
    assert.equal(organizationSeatLimitText(value, keyTr), '—', String(value))
  }
  assert.equal(organizationRowIdLabel(7), '#7')
  assert.equal(organizationRowIdLabel('7'), '#7')
  assert.equal(organizationRowIdLabel(0), '—')
  assert.equal(organizationRowIdLabel('x'), '—')
  assert.equal(organizationRowId({ id: '7' }), 7)
  assert.equal(organizationRowId(null), null)
  assert.equal(organizationStatusLabelKey(1), 'OrganizationsStatusEnabled')
  assert.equal(organizationStatusLabelKey(0), 'OrganizationsStatusDisabled')
  assert.equal(organizationStatusLabelKey(undefined), 'OrganizationsStatusDisabled')
  assert.equal(organizationStatusTagType(1), 'success')
  assert.equal(organizationStatusTagType(0), 'info')
  assert.equal(organizationResponseMatches({ id: 4 }, 4), true)
  assert.equal(organizationResponseMatches({ id: '4' }, '4'), true)
  assert.equal(organizationResponseMatches({ id: 4 }, 5), false)
  assert.equal(organizationResponseMatches(null, 4), false)
})

test('row action maps expose lifecycle actions only for the matching status', () => {
  assert.deepEqual(organizationRowActionIds({ status: 1 }), ['edit', 'disable'])
  assert.deepEqual(organizationRowActionIds({ status: 0 }), ['edit', 'enable', 'delete'])
  assert.deepEqual(organizationRowActionIds({}), ['edit'])
  assert.deepEqual(organizationRowActionIds(null), ['edit'])
  assert.deepEqual(Object.keys(ORGANIZATION_ACTION_LABEL_KEYS).sort(), ['delete', 'disable', 'edit', 'enable'])
  assert.equal(ORGANIZATION_ACTION_LABEL_KEYS.edit, 'Edit')
  assert.equal(ORGANIZATION_ACTION_LABEL_KEYS.delete, 'Delete')
  assert.equal(ORGANIZATION_ACTION_LABEL_KEYS.disable, 'OrganizationsDisableAction')
  assert.equal(ORGANIZATION_ACTION_LABEL_KEYS.enable, 'OrganizationsEnableAction')
})

test('delete confirmation matcher requires the trimmed organization name', () => {
  assert.equal(organizationDeleteNameMatches('Alpha', 'Alpha'), true)
  assert.equal(organizationDeleteNameMatches(' Alpha ', 'Alpha'), true)
  assert.equal(organizationDeleteNameMatches('Alpha', ' Alpha '), true)
  assert.equal(organizationDeleteNameMatches('Alpha', 'Alpha Team'), false)
  assert.equal(organizationDeleteNameMatches('Alpha', ''), false)
  assert.equal(organizationDeleteNameMatches('', ''), false)
  assert.equal(organizationDeleteNameMatches('', 'Alpha'), false)
  assert.equal(organizationDeleteNameMatches(undefined, 'Alpha'), false)
  assert.equal(organizationDeleteNameMatches('Alpha', undefined), false)
})

test('organization management error mapping localizes bounded validation and delete preconditions', () => {
  for (const [message, key] of [
    ['organization is not empty', 'OrgErrorOrganizationNotEmpty'],
    ['default organization cannot be deleted', 'OrgErrorOrganizationDefault'],
    ['organization must be disabled before deletion', 'OrgErrorOrganizationDisabledFirst'],
    ['organization id is required', 'OrganizationsNotFound'],
    ['organization name is required', 'OrganizationsNameRequired'],
    ['organization name must be at most 128 characters', 'OrganizationsNameTooLong'],
    ['seat_limit must not be negative', 'OrganizationsSeatLimitInvalid'],
    ['organization status must be 0 or 1', 'OrganizationsRequestFailed'],
    ['no organization fields to update', 'OrganizationsNoChanges'],
  ]) {
    assert.equal(organizationManagementErrorKey({ code: 101, message }), key, message)
    assert.equal(organizationManagementErrorKey({ code: 101, message: message.toUpperCase() }), key, `${message} case`)
  }
  for (const message of ['item not found', 'ItemNotFound', 'данные не найдены', '数据不存在']) {
    assert.equal(organizationManagementErrorKey({ code: 101, message }), 'OrganizationsNotFound', message)
  }
  assert.equal(organizationManagementErrorKey({ response: { status: 404, data: { message: '' } } }), 'OrganizationsNotFound')
  assert.equal(organizationManagementErrorKey({ code: 403, message: 'NoAccess' }), 'OrganizationsPermissionDenied')
  assert.equal(organizationManagementErrorKey({ response: { status: 403, data: { message: 'NoAccess' } } }), 'OrganizationsPermissionDenied')
  assert.equal(organizationManagementErrorKey({ code: 500, message: 'organization operation failed' }), ORGANIZATION_MANAGEMENT_FALLBACK)
  assert.equal(organizationManagementErrorKey({ code: 101, message: 'unknown validation failure' }), ORGANIZATION_MANAGEMENT_FALLBACK)
  assert.equal(organizationManagementErrorKey(new Error('network')), ORGANIZATION_MANAGEMENT_FALLBACK)
  assert.equal(ORGANIZATION_MANAGEMENT_FALLBACK, 'OrganizationsRequestFailed')
  assert.equal(isOrganizationNotFoundError({ code: 404 }), true)
  assert.equal(isOrganizationNotFoundError({ code: 101, message: 'item not found' }), true)
  assert.equal(isOrganizationNotFoundError({ code: 101, message: 'organization is not empty' }), false)
})

const managementKeys = [
  'AdminOrganizations', 'OrganizationList', 'OrganizationManagement', 'Organizations',
  'OrganizationsHelp', 'OrganizationsEmptyTitle', 'OrganizationsEmptyHelp', 'OrganizationsCreate',
  'OrganizationsCreateTitle', 'OrganizationsEditTitle', 'OrganizationsName', 'OrganizationsNameHelp',
  'OrganizationsNameRequired', 'OrganizationsNameTooLong', 'OrganizationsSeatLimit',
  'OrganizationsSeatLimitHelp', 'OrganizationsSeatLimitInvalid', 'OrganizationsUnlimited',
  'OrganizationsStatusEnabled', 'OrganizationsStatusDisabled', 'OrganizationsLoadFailed',
  'OrganizationsRefreshFailed', 'OrganizationsDetailLoadFailed', 'OrganizationsNotFound',
  'OrganizationsPermissionDenied', 'OrganizationsSaveSuccess', 'OrganizationsCreateSuccess', 'OrganizationsNoChanges',
  'OrganizationsDisableTitle', 'OrganizationsDisableConfirm', 'OrganizationsDisableAction',
  'OrganizationsDisableSuccess', 'OrganizationsEnableTitle', 'OrganizationsEnableConfirm',
  'OrganizationsEnableAction', 'OrganizationsEnableSuccess', 'OrganizationsDeleteTitle',
  'OrganizationsDeleteConfirm', 'OrganizationsDeleteTypeName', 'OrganizationsDeleteAction',
  'OrganizationsDeleteSuccess', 'OrganizationsSelectionCleared', 'OrganizationsRequestFailed',
  'OrganizationsDefaultOrgWarning', 'OrgErrorOrganizationNotEmpty', 'OrgErrorOrganizationDefault',
  'OrgErrorOrganizationDisabledFirst',
]
const dynamicKeys = [
  ...managementKeys,
  ...Object.values(ORGANIZATION_ACTION_LABEL_KEYS),
  'OrganizationsStatusEnabled', 'OrganizationsStatusDisabled', 'OrganizationsUnlimited',
]

test('organization management keys and dynamic maps exist in every locale with matching placeholders', () => {
  const placeholder = text => [...String(text).matchAll(/\{(\w+)\}/g)].map(match => match[1]).sort()
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of new Set(dynamicKeys)) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
  for (const key of ['OrganizationsDisableConfirm', 'OrganizationsEnableConfirm', 'OrganizationsDeleteConfirm', 'OrganizationsDeleteTypeName']) {
    const expected = placeholder(catalogs.en[key].One)
    for (const lang of ['ru', 'zh_CN']) {
      assert.deepEqual(placeholder(catalogs[lang][key].One), expected, `${lang} placeholders for ${key}`)
    }
  }
})

test('disable, enable and delete confirmations state consequences and the default-organization warning', () => {
  const en = catalogs.en
  const disable = en.OrganizationsDisableConfirm.One
  assert.match(disable, /\{name\}/)
  assert.match(disable, /#\{id\}/)
  assert.match(disable, /signed out immediately/i)
  assert.match(disable, /Sessions/i)
  assert.match(disable, /MFA challenges/i)
  assert.match(disable, /active device API tokens are revoked/i)
  assert.match(disable, /unconsumed device deployments are deleted/i)
  assert.match(disable, /New sign-in and API access are rejected/i)
  assert.match(disable, /data is retained/i)
  assert.match(disable, /does not restore revoked sessions, tokens, or deployments/i)
  assert.match(disable, /Global staff accounts are not affected/i)

  const warning = en.OrganizationsDefaultOrgWarning.One
  assert.match(warning, /lowest-ID/i)
  assert.match(warning, /default/i)
  assert.match(warning, /OAuth\/LDAP/i)
  assert.match(warning, /public registration.*if enabled/i)
  assert.match(warning, /re-enabled/i)

  const enable = en.OrganizationsEnableConfirm.One
  assert.match(enable, /\{name\}/)
  assert.match(enable, /#\{id\}/)
  assert.match(enable, /sign in again/i)
  assert.match(enable, /stay revoked/i)

  const del = en.OrganizationsDeleteConfirm.One
  assert.match(del, /\{name\}/)
  assert.match(del, /#\{id\}/)
  assert.match(del, /disabled unused organizations/i)
  assert.match(del, /cannot be undone/i)
  assert.match(del, /backup/i)
})

test('organizations view uses shared primitives, keeps management APIs org-free and never removes optimistically', () => {
  const view = src('views/organizations/index.vue')
  for (const component of [
    "PageHeader from '@/components/ui/PageHeader.vue'",
    "PageSection from '@/components/ui/PageSection.vue'",
    "DataTable from '@/components/ui/DataTable.vue'",
    "CellText from '@/components/ui/CellText.vue'",
    "RowActions from '@/components/ui/RowActions.vue'",
    "EmptyState from '@/components/ui/EmptyState.vue'",
    "LoadingState from '@/components/ui/LoadingState.vue'",
    "AppDialog from '@/components/ui/AppDialog.vue'",
  ]) {
    assert.ok(view.includes(component), component)
  }
  for (const tag of ['<page-header', '<page-section', '<data-table', '<row-actions', '<empty-state', '<loading-state', '<app-dialog']) {
    assert.ok(view.includes(tag), tag)
  }
  assert.match(view, /<data-table[\s\S]*?table-id="admin\.organizations"/)
  assert.match(view, /row-key="id"/)
  assert.match(view, /:page-sizes="\[10, 20, 50, 100\]"/)
  assert.match(view, /T\('RecordCount', \{ count: listRes\.total \}\)/)
  assert.doesNotMatch(view, /<filter-bar|<el-table-column|sortable|sort-change/)
  assert.doesNotMatch(view, /<el-dialog/)
  assert.match(view, /<page-header :title="T\('OrganizationManagement'\)" :subtitle="T\('OrganizationsHelp'\)">/)

  const style = view.slice(view.indexOf('<style'))
  assert.doesNotMatch(style, /max-width/)
  assert.doesNotMatch(view, /label-width|labelWidth/)
  assert.doesNotMatch(view, /#[0-9a-fA-F]{3,8}\b/)

  const clientImports = [...view.matchAll(/import\s*\{([^}]*)\}\s*from\s*'@\/api\/client'/g)]
    .flatMap(match => match[1].split(',').map(name => name.trim()).filter(Boolean))
    .sort()
  assert.deepEqual(clientImports, [
    'organizationCreate', 'organizationDelete', 'organizationDetail',
    'organizationDisable', 'organizationList', 'organizationUpdate',
  ].sort())
  assert.equal((view.match(/org_id/g) || []).length, 1)
  assert.match(view, /hasOwnProperty\.call\(route\.query, 'org_id'\)/)
  assert.doesNotMatch(view, /org_id\s*:/)
  assert.doesNotMatch(view, /orgCurrent|orgDashboard|orgLicense|orgUsers|orgDevices|userList\(/)

  assert.match(view, /@submit\.prevent="submitForm"/)
  assert.match(view, /@submit\.prevent="submitDelete"/)
  assert.match(view, /if \(formDialog\.submitting \|\| !formReady\.value\) return/)
  assert.match(view, /if \(deleteDialog\.submitting \|\| !deleteConfirmMatch\.value\) return/)
  assert.match(view, /organizationDeleteNameMatches\(deleteDialog\.name, deleteDialog\.typedName\)/)
  assert.match(view, /:disabled="deleteDialog\.submitting \|\| !deleteConfirmMatch"/)
  assert.match(view, /organizationRowActions\(row\)/)
  assert.match(view, /organizationRowActionIds\(row\)/)
  assert.match(view, /T\(ORGANIZATION_ACTION_LABEL_KEYS\[action\]\)/)
  assert.match(view, /row\.status !== ORGANIZATION_STATUS_DISABLED/)
  assert.match(view, /if \(disableDialog\.submitting\) return/)
  assert.match(view, /if \(enableDialog\.submitting\) return/)
  assert.match(view, /:disabled="!formReady \|\| formDialog\.submitting"/)

  const deleteCall = view.indexOf('await organizationDelete(')
  const removeCall = view.indexOf('orgStore.removeOrganization(id)')
  const deleteSuccess = view.indexOf("ElMessage.success(T('OrganizationsDeleteSuccess'))")
  assert.ok(deleteCall >= 0 && removeCall > deleteCall && deleteSuccess > removeCall)
  assert.equal((view.match(/orgStore\.removeOrganization\(/g) || []).length, 1)
  assert.match(view, /ElMessage\.success\(T\('OrganizationsCreateSuccess'\)\)/)
  assert.match(view, /ElMessage\.success\(T\('OrganizationsSaveSuccess'\)\)/)
  assert.match(view, /ElMessage\.success\(T\('OrganizationsDisableSuccess'\)\)/)
  assert.match(view, /ElMessage\.success\(T\('OrganizationsEnableSuccess'\)\)/)
  assert.match(view, /if \(cleared\) ElMessage\.info\(T\('OrganizationsSelectionCleared'\)\)/)
  assert.match(view, /loadOrganizations\(true\)/)
  assert.match(view, /applyOrganizationSnapshot/)
  assert.match(view, /applyOrganizationResponse\(/)
  assert.ok(view.includes('organizationManagementErrorKey(error)'))
  assert.match(view, /T\('OrganizationsDefaultOrgWarning'\)/)
  assert.match(view, /T\('OrganizationsDeleteTypeName',/)
  assert.match(view, /role="alert"/)
  assert.match(view, /role="status"/)
  assert.match(view, /T\('Retry'\)/)
  assert.match(view, /T\('OrganizationsRefreshFailed'\)/)
  assert.match(view, /T\('OrganizationsLoadFailed'\)/)
  assert.match(view, /T\('OrganizationsEmptyTitle'\)/)
  assert.match(view, /organizationStatusLabelKey\(row\.status\)/)
})

test('organization management route is global-admin flag-gated and outside the org portal', () => {
  const router = src('router/index.ts')
  assert.match(router, /path: '\/admin\/organizations'/)
  assert.match(router, /name: 'AdminOrganizations'/)
  assert.match(router, /meta: \{ title: 'OrganizationManagement', icon: 'OfficeBuilding', organizationsAdmin: true \}/)
  assert.match(router, /name: 'OrganizationList'/)
  assert.match(router, /@\/views\/organizations\/index\.vue/)
  assert.equal((router.match(/organizationsAdmin: true/g) || []).length, 2)
  const routeBlock = router.slice(router.indexOf("path: '/admin/organizations'"), router.indexOf('// === Organization portal'))
  assert.doesNotMatch(routeBlock, /orgScoped/)
  const context = src('utils/orgContext.ts')
  assert.match(context, /isOrganizationsAdminRoute/)
  assert.match(context, /stripOrganizationsAdminRoutes/)
  assert.match(context, /organizationsEnabled\s*\?\s*routes\s*:\s*stripOrganizationsAdminRoutes\(stripOrgRoutes\(routes\)\)/)
})
