import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { orgLocation } from '../src/utils/orgContext.ts'
import { orgRoleDisplayLabel, orgRoleHelpKey, orgRoleLabelKey } from '../src/utils/orgRoles.ts'
import { loadDirectoryRows } from '../src/utils/directoryRows.ts'
import { loadOrgUserDirectoryRows } from '../src/utils/orgDirectory.ts'
import { ORG_ERROR_FALLBACK, orgErrorKey } from '../src/views/org/orgErrors.ts'
import {
  DEFAULT_ORG_USER_DELETE_MODE,
  ORG_USER_PAGE_SIZES,
  ORG_USER_SORT_FIELDS,
  buildOrgUserCreatePayload,
  buildOrgUserDeletePayload,
  buildOrgUserUpdatePayload,
  canManageOrgUser,
  createDefaultOrgUserForm,
  isOrgUserNotFoundError,
  isOrgUserSelf,
  orgUserFormSnapshot,
  orgUserGroupErrorKey,
  orgUserGroupLabel,
  orgUserListRouteQuery,
  orgUserRoleFromDetail,
  orgUserStatusLabelKey,
  orgUserStatusTagType,
  parseOrgGroupFallbackId,
  parseOrgUserId,
  readOrgUserListContext,
  resolveOrgUserGroupSelection,
} from '../src/views/org/orgUsers.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(src(`utils/i18n/${lang}.json`)),
]))

test('org user list context round trips query fields and preserves org_id for global admin only', () => {
  assert.deepEqual([...ORG_USER_SORT_FIELDS], ['username', 'nickname', 'created_at'])
  assert.deepEqual([...ORG_USER_PAGE_SIZES], [10, 20, 50, 100])
  const query = {
    page: 3, page_size: 50, username: 'alice', email: 'alice@example.test',
    sort_by: 'nickname', sort_order: 'desc', password: 'secret', redirect: '/other', org_id: '9',
  }
  const route = orgUserListRouteQuery(query)
  assert.deepEqual(route, {
    page: '3', page_size: '50', username: 'alice', email: 'alice@example.test',
    sort_by: 'nickname', sort_order: 'desc',
  })
  assert.equal('password' in route, false)
  assert.equal('org_id' in route, false)
  assert.deepEqual(readOrgUserListContext(route), {
    page: 3, page_size: 50, username: 'alice', email: 'alice@example.test',
    sort_by: 'nickname', sort_order: 'desc',
  })
  assert.deepEqual(readOrgUserListContext({
    page: '-2', page_size: '100000', sort_by: 'email', sort_order: 'x', username: ['a', 'b'], email: 4,
  }), { page: 1, page_size: 10, username: '', email: '', sort_by: 'username', sort_order: 'asc' })

  assert.deepEqual(orgLocation('OrgUsers', true, 2, route), {
    name: 'OrgUsers',
    query: { ...route, org_id: 2 },
  })
  assert.deepEqual(orgLocation('OrgUserEdit', true, 2, route), {
    name: 'OrgUserEdit',
    query: { ...route, org_id: 2 },
  })
  const orgAdminLocation = orgLocation('OrgUserAdd', false, 2, { ...route, org_id: '9' })
  assert.equal('org_id' in orgAdminLocation.query, false)
  assert.deepEqual(orgAdminLocation.query, route)
})

test('org role labels fail closed, status tags are semantic and self rows are protected', () => {
  assert.equal(orgRoleLabelKey('org_admin'), 'OrgRoleAdmin')
  assert.equal(orgRoleLabelKey('org_operator'), 'OrgRoleOperator')
  assert.equal(orgRoleLabelKey('org_auditor'), 'OrgRoleAuditor')
  assert.equal(orgRoleLabelKey('org_member'), 'OrgRoleMember')
  for (const unknown of [undefined, null, '', 'admin', 'owner', 'constructor']) {
    assert.equal(orgRoleLabelKey(unknown), null, String(unknown))
    assert.equal(orgRoleHelpKey(unknown), null, String(unknown))
  }
  const keyTr = key => key
  for (const unknown of [undefined, null, '']) {
    assert.equal(orgRoleDisplayLabel(unknown, keyTr), 'OrgRoleUnknown', String(unknown))
  }
  assert.equal(orgRoleDisplayLabel('owner', keyTr), 'owner')
  assert.equal(orgRoleDisplayLabel('constructor', keyTr), 'constructor')
  assert.equal(orgRoleDisplayLabel('org_auditor', keyTr), 'OrgRoleAuditor')
  assert.equal(orgRoleHelpKey('org_admin'), 'OrgRoleAdminHelp')
  assert.equal(orgUserStatusLabelKey(1), 'AccountActive')
  assert.equal(orgUserStatusLabelKey(2), 'AccountBlocked')
  assert.equal(orgUserStatusLabelKey(undefined), 'AccountBlocked')
  assert.equal(orgUserStatusTagType(1), 'success')
  assert.equal(orgUserStatusTagType(2), 'info')
  assert.equal(orgUserStatusTagType('unknown'), 'info')

  assert.equal(isOrgUserSelf({ id: 5 }, 5), true)
  assert.equal(isOrgUserSelf({ id: 5 }, 6), false)
  assert.equal(isOrgUserSelf({ id: 5 }, 0), false)
  assert.equal(isOrgUserSelf({}, 5), false)
  assert.equal(isOrgUserSelf(null, 5), false)
  assert.equal(canManageOrgUser({ id: 5 }, 6), true)
  assert.equal(canManageOrgUser({ id: 5 }, 5), false)
  assert.equal(canManageOrgUser({ id: 5 }, 0), false)
  assert.equal(canManageOrgUser({ username: 'alice' }, 6), false)
})

test('group labels use the directory name, #id fallback and default-group wording', () => {
  const groups = [{ id: 2, name: 'Office' }, { id: 3, name: '  ' }]
  assert.equal(orgUserGroupLabel(2, groups, 'Default group'), 'Office')
  assert.equal(orgUserGroupLabel(3, groups, 'Default group'), '#3')
  assert.equal(orgUserGroupLabel(9, groups, 'Default group'), '#9')
  assert.equal(orgUserGroupLabel(0, groups, 'Default group'), 'Default group')
  assert.equal(orgUserGroupLabel(undefined, groups, 'Default group'), 'Default group')
  assert.equal(parseOrgGroupFallbackId(' 7 '), 7)
  for (const invalid of ['', '0', '-1', 'x', '1.5', null, undefined]) {
    assert.equal(parseOrgGroupFallbackId(invalid), null, String(invalid))
  }
})

test('create payload builder sends accepted fields and omits password when passwordless', () => {
  const form = createDefaultOrgUserForm()
  Object.assign(form, {
    username: 'alice',
    email: 'alice@example.test',
    nickname: 'Alice',
    remark: 'note',
    org_role: 'org_admin',
    group_id: 0,
    password: 'pass1',
    confirmPassword: 'pass1',
    withoutLocalPassword: false,
    role: 'admin',
    id: 77,
  })
  const payload = buildOrgUserCreatePayload(form)
  assert.deepEqual(payload, {
    username: 'alice',
    email: 'alice@example.test',
    nickname: 'Alice',
    remark: 'note',
    group_id: 0,
    org_role: 'org_admin',
    status: 1,
    password: 'pass1',
  })
  for (const omitted of ['role', 'id', 'confirmPassword', 'withoutLocalPassword', 'organization_id']) {
    assert.equal(Object.prototype.hasOwnProperty.call(payload, omitted), false, omitted)
  }
  assert.equal(buildOrgUserCreatePayload({ ...form, confirmPassword: 'different' }), null)
  assert.equal(buildOrgUserCreatePayload({ ...form, password: '', confirmPassword: '' }), null)
  const passwordless = buildOrgUserCreatePayload({ ...form, withoutLocalPassword: true })
  assert.equal(Object.prototype.hasOwnProperty.call(passwordless, 'password'), false)
  assert.equal(passwordless.group_id, 0)
  assert.equal(buildOrgUserCreatePayload({ ...form, group_id: null }, null), null)
  assert.equal(buildOrgUserCreatePayload({ ...form }, 9).group_id, 9)
  assert.equal(buildOrgUserCreatePayload({ ...form, org_role: 'org_operator' }).org_role, 'org_operator')
  assert.equal(buildOrgUserCreatePayload({ ...form, org_role: 'org_auditor' }).org_role, 'org_auditor')
  assert.equal(buildOrgUserCreatePayload({ ...form, org_role: 'owner' }), null)
  const withoutRole = buildOrgUserCreatePayload(form, undefined, { includeRole: false })
  assert.equal(Object.prototype.hasOwnProperty.call(withoutRole, 'org_role'), false)
  assert.equal(withoutRole.username, 'alice')
  assert.equal(withoutRole.status, 1)
  assert.equal(buildOrgUserCreatePayload(form, undefined, { includeRole: true }).org_role, 'org_admin')
})

test('update payload builder sends only changed pointers and never global role, status or password', () => {
  const baseline = {
    username: 'alice', email: 'alice@example.test', nickname: 'Alice',
    remark: '', group_id: 5, org_role: 'org_member',
  }
  const draft = {
    ...baseline, nickname: 'Alicia', group_id: 7, org_role: 'org_admin',
    role: 'admin', status: 2, password: 'secret', confirmPassword: 'secret',
    withoutLocalPassword: true, organization_id: 99,
  }
  const payload = buildOrgUserUpdatePayload(5, baseline, draft)
  assert.deepEqual(payload, { id: 5, nickname: 'Alicia', group_id: 7, org_role: 'org_admin' })
  for (const omitted of ['username', 'email', 'remark', 'role', 'status', 'password', 'confirmPassword', 'withoutLocalPassword', 'organization_id']) {
    assert.equal(Object.prototype.hasOwnProperty.call(payload, omitted), false, omitted)
  }
  assert.equal(buildOrgUserUpdatePayload(5, baseline, { ...baseline, group_id: 5 }), null)
  assert.deepEqual(
    buildOrgUserUpdatePayload(5, baseline, { ...baseline, email: '', group_id: null }),
    { id: 5, email: '' },
  )
  assert.deepEqual(
    buildOrgUserUpdatePayload(5, baseline, { ...baseline, remark: 'updated' }),
    { id: 5, remark: 'updated' },
  )
  assert.equal(buildOrgUserUpdatePayload(5, baseline, { ...baseline, group_id: 0 }), null)
  assert.equal(buildOrgUserUpdatePayload(0, baseline, { ...baseline, nickname: 'x' }), null)
  assert.deepEqual(
    buildOrgUserUpdatePayload(5, baseline, { ...baseline, nickname: 'Alicia', org_role: 'org_operator' }),
    { id: 5, nickname: 'Alicia', org_role: 'org_operator' },
  )
  assert.deepEqual(
    buildOrgUserUpdatePayload(5, baseline, { ...baseline, org_role: 'org_auditor' }),
    { id: 5, org_role: 'org_auditor' },
  )
  assert.equal(buildOrgUserUpdatePayload(5, baseline, { ...baseline, org_role: 'owner' }), null)
  const withoutRole = buildOrgUserUpdatePayload(
    5, baseline, { ...baseline, nickname: 'Alicia', org_role: 'org_admin' }, { includeRole: false },
  )
  assert.deepEqual(withoutRole, { id: 5, nickname: 'Alicia' })
  assert.equal(Object.prototype.hasOwnProperty.call(withoutRole, 'org_role'), false)
  assert.equal(
    buildOrgUserUpdatePayload(5, baseline, { ...baseline, org_role: 'org_admin' }, { includeRole: false }),
    null,
  )
  const unknownBaseline = { ...baseline, org_role: 'legacy_owner' }
  assert.deepEqual(
    buildOrgUserUpdatePayload(5, unknownBaseline, { ...unknownBaseline, nickname: 'Alicia' }),
    { id: 5, nickname: 'Alicia' },
  )
  assert.equal(orgUserRoleFromDetail('legacy_owner'), 'legacy_owner')
  assert.equal(orgUserRoleFromDetail(undefined), '')
  assert.equal(orgUserRoleFromDetail(7), '')
})

test('group directory fallback allows create default and unchanged edit while blocking unlisted changes', () => {
  const createBase = {
    isEditing: false, selectedGroupId: 0, originalGroupId: null,
    directoryFailed: true, fallbackGroupId: '',
  }
  assert.deepEqual(resolveOrgUserGroupSelection(createBase), { ok: true, groupId: 0, explicit: false })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...createBase, selectedGroupId: 7 }), {
    ok: false, reason: 'changed_without_directory',
  })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...createBase, fallbackGroupId: ' 9 ' }), {
    ok: true, groupId: 9, explicit: true,
  })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...createBase, fallbackGroupId: 'x' }), {
    ok: false, reason: 'invalid_fallback',
  })

  const editBase = {
    isEditing: true, selectedGroupId: 5, originalGroupId: 5,
    directoryFailed: true, fallbackGroupId: '',
  }
  assert.deepEqual(resolveOrgUserGroupSelection(editBase), { ok: true, groupId: null, explicit: false })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...editBase, selectedGroupId: 8 }), {
    ok: false, reason: 'changed_without_directory',
  })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...editBase, fallbackGroupId: '8' }), {
    ok: true, groupId: 8, explicit: true,
  })

  assert.deepEqual(resolveOrgUserGroupSelection({ ...createBase, directoryFailed: false }), {
    ok: true, groupId: 0, explicit: false,
  })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...editBase, directoryFailed: false }), {
    ok: true, groupId: null, explicit: false,
  })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...editBase, directoryFailed: false, selectedGroupId: 7 }), {
    ok: true, groupId: 7, explicit: true,
  })
  assert.deepEqual(resolveOrgUserGroupSelection({ ...editBase, directoryFailed: false, selectedGroupId: 0 }), {
    ok: false, reason: 'invalid_group',
  })
  assert.deepEqual(resolveOrgUserGroupSelection({
    ...editBase, directoryFailed: false, selectedGroupId: 0, originalGroupId: 0,
  }), { ok: true, groupId: null, explicit: false })
  assert.equal(orgUserGroupErrorKey('invalid_fallback'), 'OrgUserGroupIdInvalid')
  assert.equal(orgUserGroupErrorKey('changed_without_directory'), 'OrgUsersGroupDirectoryUnavailable')
  assert.equal(orgUserGroupErrorKey('invalid_group'), 'OrgUserGroupInvalid')
})

test('delete mode helpers default to disable and encode permanent only for delete mode', () => {
  assert.equal(DEFAULT_ORG_USER_DELETE_MODE, 'disable')
  assert.deepEqual(buildOrgUserDeletePayload(5, DEFAULT_ORG_USER_DELETE_MODE), { id: 5, permanent: false })
  assert.deepEqual(buildOrgUserDeletePayload(5, 'delete'), { id: 5, permanent: true })
  assert.equal(buildOrgUserDeletePayload(0, 'delete'), null)
  assert.equal(parseOrgUserId('12'), 12)
  assert.equal(parseOrgUserId('0'), null)
  assert.equal(parseOrgUserId('abc'), null)
})

test('form snapshot tracks editable fields only and not-found errors cover 404 and 101', () => {
  const form = createDefaultOrgUserForm()
  const baseline = orgUserFormSnapshot(form)
  assert.equal(orgUserFormSnapshot({ ...form, id: 9, status: 2, created_at: 'now' }), baseline)
  for (const [key, value] of [
    ['username', 'alice'], ['email', 'a@b.test'], ['nickname', 'Al'], ['remark', 'note'],
    ['org_role', 'org_admin'], ['group_id', 5], ['fallbackGroupId', '7'],
    ['password', 'pass1'], ['confirmPassword', 'pass1'], ['withoutLocalPassword', true],
  ]) {
    assert.notEqual(orgUserFormSnapshot({ ...form, [key]: value }), baseline, key)
  }
  assert.equal(isOrgUserNotFoundError({ code: 101, message: 'ItemNotFound' }), true)
  assert.equal(isOrgUserNotFoundError({ response: { status: 404, data: {} } }), true)
  assert.equal(isOrgUserNotFoundError({ code: 403, message: 'NoAccess' }), false)
})

test('organization validation and entitlement errors map to localized keys', () => {
  const cases = [
    [{ code: 403, message: 'NoAccess' }, 'OrgErrorPermissionDenied'],
    [{ code: 403, message: 'No access.' }, 'OrgErrorPermissionDenied'],
    [{ code: 403, message: 'role assignment forbidden' }, 'OrgErrorRoleAssignForbidden'],
    [{ code: 403, message: 'target privilege denied' }, 'OrgErrorTargetForbidden'],
    [{ code: 101, message: 'org_role is not valid' }, 'OrgErrorInvalidRole'],
    [{ code: 101, message: 'global roles cannot be assigned here' }, 'OrgErrorRoleAssignForbidden'],
    [{ code: 101, message: 'the last active organization administrator cannot be demoted, disabled or deleted' }, 'OrgErrorLastAdmin'],
    [{ code: 101, message: 'cannot change your own organization role' }, 'OrgErrorSelfRole'],
    [{ code: 101, message: 'cannot change your own status' }, 'OrgErrorSelfStatus'],
    [{ code: 101, message: 'cannot delete your own account' }, 'OrgErrorSelfDelete'],
    [{ code: 101, message: 'account still has verified device assignments' }, 'OrgErrorVerifiedAssignment'],
    [{ code: 101, message: 'group must belong to the organization' }, 'OrgErrorGroupInvalid'],
    [{ code: 101, message: 'username already exists' }, 'OrgErrorUsernameExists'],
    [{ code: 101, message: 'email already exists' }, 'OrgErrorEmailExists'],
    [{ code: 402, message: 'license expired' }, 'OrgErrorLicenseExpired'],
    [{ code: 402, message: 'feature not included in the current license' }, 'OrgErrorFeatureNotIncluded'],
    [{ code: 402, message: '' }, 'OrgErrorFeatureNotIncluded'],
    [{ code: 409, message: 'organization seat limit exceeded' }, 'OrgErrorSeatLimit'],
    [{ code: 409, message: 'user quota exceeded' }, 'OrgErrorUsersQuota'],
    [{ code: 409, message: 'quota exceeded: managed_devices (3/2)' }, 'OrgErrorQuotaExceeded'],
    [{ code: 101, message: 'unknown validation failure' }, ORG_ERROR_FALLBACK],
    [{ code: 500, message: 'database is down' }, ORG_ERROR_FALLBACK],
    [new Error('network'), ORG_ERROR_FALLBACK],
    [{ response: { status: 402, data: { message: '' } } }, 'OrgErrorFeatureNotIncluded'],
  ]
  for (const [error, expected] of cases) {
    assert.equal(orgErrorKey(error), expected, JSON.stringify(error?.message ?? error))
  }
  assert.equal(orgErrorKey({ code: 402, message: '' }, { enforced: true, state: 'expired' }), 'OrgErrorLicenseExpired')
  assert.equal(
    orgErrorKey({ response: { status: 101, data: { message: 'email already exists' } } }),
    'OrgErrorEmailExists',
  )
})

test('org user directory loader sorts by username and forwards skip-error policy across pages', async () => {
  const calls = []
  const rows = await loadOrgUserDirectoryRows(async (params, options) => {
    calls.push([params, options])
    return {
      code: 0,
      data: { total: 3, list: params.page === 1 ? [{ id: 2 }, { id: 5 }] : [{ id: 8 }] },
    }
  }, 2)
  assert.deepEqual(rows.map(row => row.id), [2, 5, 8])
  assert.deepEqual(calls.map(([params]) => params), [
    { page: 1, page_size: 2, sort_by: 'username', sort_order: 'asc' },
    { page: 2, page_size: 2, sort_by: 'username', sort_order: 'asc' },
  ])
  assert.deepEqual(calls[0][1], { skipErrorMessage: true, skipAuthRedirect: true })
  await assert.rejects(loadOrgUserDirectoryRows(async () => ({ code: 0, data: { total: 2, list: [{ id: 1 }] } }), 2))
  await assert.rejects(loadOrgUserDirectoryRows(() => { throw Error('must not fetch') }, 0), /page size/)
  const groupCalls = []
  await loadDirectoryRows(async params => {
    groupCalls.push(params)
    return { code: 0, data: { total: 0 } }
  })
  assert.equal(groupCalls[0].sort_by, 'name')
})

test('new organization user keys exist in every locale with identical key sets', () => {
  const keys = [
    'OrgErrorLastAdmin', 'OrgErrorSelfRole', 'OrgErrorSelfStatus', 'OrgErrorSelfDelete',
    'OrgErrorVerifiedAssignment', 'OrgErrorGroupInvalid', 'OrgErrorUsernameExists', 'OrgErrorEmailExists',
    'OrgUsersAddMember', 'OrgUsersLoadFailed', 'OrgUsersGroupDirectoryUnavailable',
    'OrgUsersGroupDirectoryFallback', 'OrgUserRoleColumn', 'OrgUserGroupDefault', 'OrgUserGroupHelp',
    'OrgUserGroupIdFallback', 'OrgUserGroupIdFallbackHelp', 'OrgUserGroupIdInvalid', 'OrgUserGroupInvalid',
    'OrgUserSelfRoleHint', 'OrgUserStatusChangeInList', 'OrgUserListProtectionTitle',
    'OrgUserListProtectionHint', 'OrgUserNotFound', 'OrgUserLoading', 'OrgUserLoadFailed',
    'OrgUserNoChanges', 'OrgUserFormInvalid', 'BackToOrgUsers', 'OrgUserDisable', 'OrgUserEnable',
    'OrgUserDisableConfirm', 'OrgUserResetPasswordTarget', 'OrgUserResetPasswordRevoke',
    'OrgUserDeleteTitle', 'OrgUserDeleteMode', 'OrgUserDeleteTarget', 'OrgUserDeleteDisable',
    'OrgUserDeleteDisableHelp', 'OrgUserDeletePermanent', 'OrgUserDeletePermanentHelp',
  ]
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
  assert.deepEqual(Object.keys(catalogs.ru).sort(), Object.keys(catalogs.en).sort())
  assert.deepEqual(Object.keys(catalogs.zh_CN).sort(), Object.keys(catalogs.en).sort())
})

test('org user views use only org wrappers, shared primitives and accessible patterns', () => {
  const users = src('views/org/users.vue')
  const form = src('views/org/userEdit.vue')
  const clientImports = text => [...text.matchAll(/import\s*\{([^}]*)\}\s*from\s*'@\/api\/client'/g)]
    .flatMap(match => match[1].split(',').map(name => name.trim().split(/\s+as\s+/)[0]))
    .filter(Boolean)
  const usersImports = clientImports(users)
  const formImports = clientImports(form)
  assert.deepEqual(usersImports.sort(), [
    'orgGroupList', 'orgUserChangePwd', 'orgUserDelete', 'orgUserUpdateStatus', 'orgUsers',
  ].sort())
  assert.deepEqual(formImports.sort(), ['orgGroupList', 'orgUserCreate', 'orgUserDetail', 'orgUserUpdate'].sort())
  for (const [label, text] of [['users', users], ['form', form]]) {
    for (const forbidden of [
      'userList', 'userDetail', 'userCreate', 'userUpdate', 'userUpdateStatus', 'userRemove', 'userChangePwd',
      'groupList', 'groupCreate', 'groupUpdate', 'groupRemove', 'loadAllUsers',
      '/admin/user', '/admin/group', 'dashboardStats', 'serverMetrics',
      'actions-toolbar', 'DeleteSelected', 'UserTags', 'UserAddressBook',
    ]) {
      assert.equal(text.includes(forbidden), false, `${label} must not use ${forbidden}`)
    }
    const style = text.slice(text.indexOf('<style'))
    assert.doesNotMatch(style, /^\s*max-width:\s*\d+px/m, `${label} has a pixel max-width cap`)
  }
  assert.equal(users.includes('max-width'), false)
  assert.match(form, /\.org-user-form\s*\{[^}]*max-width:\s*var\(--measure-form\)/)
  assert.match(form, /max-width:\s*var\(--measure-form-control\)/)
  const credentialsStart = form.indexOf('<form-section v-if="!isEditing" :title="T(\'AccountCredentials\')">')
  assert.ok(credentialsStart > 0)
  const credentialsEnd = form.indexOf('</form-section>', credentialsStart)
  const credentials = form.slice(credentialsStart, credentialsEnd)
  assert.equal((credentials.match(/type="password"/g) || []).length, 2)
  const outsideCredentials = form.slice(0, credentialsStart) + form.slice(credentialsEnd)
  assert.equal((outsideCredentials.match(/type="password"/g) || []).length, 0)
  assert.doesNotMatch(form, /detail\.password|row\.password|user\.password/)
  assert.doesNotMatch(users, /row\.password|T\('Password'\)\s*\}\}\s*row/)

  assert.match(users, /<page-header\s+:title="T\('OrgUsers'\)"\s+:subtitle="T\('OrgUsersHelp'\)"/)
  assert.equal((users.match(/<page-section\b/g) || []).length, 1)
  assert.match(users, /<filter-bar\s+:fields="filterFields"\s+:filters="listQuery"\s+@filter="handlerQuery"/)
  assert.match(users, /table-id="org\.users"/)
  assert.match(users, /class="list-footer__count"[\s\S]*?<el-pagination/)
  assert.match(users, /T\('OrgUsersAddMember'\)/)
  assert.match(users, /orgLocation\('OrgUserAdd'/)
  assert.match(users, /orgLocation\('OrgUserEdit'/)
  assert.match(users, /listLocation\('OrgUsers'\)/)
  assert.match(users, /orgLocation\(name, orgStore\.isGlobalAdmin, orgStore\.selectedOrgId/)
  assert.match(users, /T\('OrgUserRoleColumn'\)/)
  assert.match(users, /orgRoleText\(row\.org_role\)/)
  assert.match(users, /orgRoleDisplayLabel\(role, T\)/)
  assert.match(users, /isValidOrgRole\(row\.org_role\)/)
  assert.match(users, /T\('OrgRoleUnknown'\)/)
  assert.match(users, /orgStore\.can\(ORG_PERMISSION\.usersCreate\)/)
  assert.match(users, /orgStore\.can\(ORG_PERMISSION\.usersUpdate\)/)
  assert.match(users, /orgStore\.can\(ORG_PERMISSION\.usersDelete\)/)
  assert.match(users, /orgStore\.can\(ORG_PERMISSION\.usersPasswordReset\)/)
  assert.match(users, /const canAddMember = computed\(\(\) =>[\s\S]*?canCreateUsers\.value && canAccessRoute\(userStore\.route_names, 'OrgUserAdd'\)/)
  assert.match(users, /const hasUserMutations = computed\(\(\) =>[\s\S]*?canCreateUsers\.value \|\| canUpdateUsers\.value \|\| canDeleteUsers\.value \|\| canResetPassword\.value/)
  assert.match(users, /v-if="canAddMember"/)
  assert.match(users, /v-if="!hasUserMutations"[\s\S]*?T\('OrgUsersReadOnlyNotice'\)/)
  assert.match(users, /if \(hasRowActions\.value\)[\s\S]*?list\.push\(\{ label: T\('Actions'\), type: 'actions', slot: 'rowActions' \}\)/)
  assert.match(users, /visible: canUpdateUsers\.value/)
  assert.match(users, /visible: canResetPassword\.value/)
  assert.match(users, /visible: manageable && canUpdateUsers\.value/)
  assert.match(users, /visible: manageable && canDeleteUsers\.value/)
  assert.match(users, /v-if="canResetPassword"/)
  assert.match(users, /v-if="canDeleteUsers"/)
  assert.match(users, /orgUserGroupLabel\(row\.group_id/)
  assert.match(users, /orgUserStatusTagType\(row\.status\)/)
  assert.match(users, /formatDateTime\(value, \{ fallback: '—' \}\)/)
  assert.match(users, /<cell-text/)
  assert.match(users, /<row-actions/)
  assert.match(users, /directory-feedback/)
  assert.match(users, /orgGroupList/)
  assert.match(users, /loadDirectoryRows/)
  assert.match(users, /groupDirectory\.error/)
  assert.doesNotMatch(users, /OrgHomeLicenseExpiredAlert|OrgHomeOpenLicense/)
  assert.doesNotMatch(users, /mutationBlockedByLicense/)
  assert.doesNotMatch(form, /OrgHomeLicenseExpiredAlert|OrgHomeOpenLicense/)
  assert.doesNotMatch(form, /mutationBlockedByLicense/)
  assert.match(users, /orgStore\.invalidateMutationCaches\(\)/)
  assert.match(users, /requestStatusChange\(/)
  assert.match(users, /visible:\s*manageable/)
  assert.match(users, /danger:\s*true/)
  assert.match(users, /buildOrgUserDeletePayload\(/)
  assert.match(users, /T\('OrgUserResetPasswordRevoke'\)/)
  assert.match(users, /<app-dialog/)
  assert.match(users, /isValidAccountPassword\(/)
  assert.match(users, /orgUserChangePwd\(/)
  assert.match(users, /value="disable"/)
  assert.match(users, /value="delete"/)
  assert.match(users, /T\('OrgUserDeleteDisable'\)/)
  assert.match(users, /T\('OrgUserDeletePermanent'\)/)
  assert.match(users, /T\('OrgUserListProtectionHint'\)/)
  assert.match(users, /<info-hint/)

  assert.match(form, /orgUserDetail\(id/)
  assert.match(form, /isOrgUserNotFoundError\(error\)/)
  assert.match(form, /T\('OrgUserNotFound'\)/)
  assert.match(form, /orgLocation\('OrgUsers'/)
  assert.match(form, /T\('OrgUserLoading'\)/)
  assert.match(form, /T\('OrgUserLoadFailed'\)/)
  assert.match(form, /@click="loadDetail"/)
  assert.match(form, /@submit\.prevent="submit"/)
  assert.match(form, /<page-header\s+:title="pageTitle"/)
  assert.match(form, /<form-section\b/)
  assert.match(form, /T\('OrgUserGroupHelp'\)/)
  assert.match(form, /T\('OrgUserSelfRoleHint'\)/)
  assert.match(form, /:disabled="isSelfEdit"/)
  assert.match(form, /orgStore\.can\(ORG_PERMISSION\.rolesAssign\)/)
  assert.match(form, /orgStore\.orgAssignableRoles/)
  assert.match(form, /const canAssignRole = computed\(\(\) =>\s*orgStore\.can\(ORG_PERMISSION\.rolesAssign\) && orgStore\.orgAssignableRoles\.length > 0\)/)
  assert.match(form, /const assignableRoleOptions = computed\(\(\) => orgStore\.orgAssignableRoles\)/)
  assert.match(form, /v-if="canAssignRole"/)
  assert.match(form, /v-else class="org-user-form__role-value">\{\{ orgRoleLabel\(form\.org_role\) \}\}/)
  assert.match(form, /orgUserRoleFromDetail\(user\.org_role\)/)
  assert.match(form, /includeRole: canAssignRole\.value/)
  assert.doesNotMatch(form, /ORG_ROLES/)
  assert.match(form, /T\('OrgUserStatusChangeInList'\)/)
  assert.match(form, /T\('OrgUsersGroupDirectoryFallback'\)/)
  assert.match(form, /T\('OrgUserGroupIdFallback'\)/)
  assert.match(form, /resolveOrgUserGroupSelection\(/)
  assert.match(form, /buildOrgUserCreatePayload\(form/)
  assert.match(form, /buildOrgUserUpdatePayload\(/)
  assert.match(form, /orgStore\.invalidateMutationCaches\(\)/)
  assert.match(form, /useUnsavedChanges\(/)
  assert.match(form, /onBeforeRouteLeave\(allowLeave\)/)
  assert.match(form, /if \(submitting\.value \|\| saved\.value/)
  assert.match(form, /form\.password = ''[\s\S]*?form\.confirmPassword = ''/)
  assert.match(form, /<form-section v-if="!isEditing" :title="T\('AccountCredentials'\)">/)
  assert.match(form, /isValidAccountPassword/)
  assert.match(form, /\.org-user-form__footer\s*\{[^}]*justify-content:\s*flex-start/)
  assert.ok(form.indexOf("T('Save')") > 0)
  assert.ok(form.slice(form.indexOf('<div class="org-user-form__footer">')).indexOf("T('Save')") <
    form.slice(form.indexOf('<div class="org-user-form__footer">')).indexOf("T('Cancel')"))
})
