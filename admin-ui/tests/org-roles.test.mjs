import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  DEFAULT_ORG_ROLE,
  ORG_ROLES,
  isOrgAdminRole,
  isValidOrgRole,
  normalizeOrgAssignableRoles,
  normalizeOrgRole,
  orgRoleDisplayLabel,
  orgRoleHelpKey,
  orgRoleLabelKey,
} from '../src/utils/orgRoles.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(src(`utils/i18n/${lang}.json`)),
]))

test('organization role catalog contains every approved role in canonical order', () => {
  assert.deepEqual([...ORG_ROLES], ['org_admin', 'org_operator', 'org_auditor', 'org_member'])
  assert.equal(DEFAULT_ORG_ROLE, 'org_member')
  for (const role of ORG_ROLES) {
    assert.equal(isValidOrgRole(role), true, role)
    assert.equal(normalizeOrgRole(role), role, role)
  }
  assert.equal(isOrgAdminRole('org_admin'), true)
  for (const role of ['org_operator', 'org_auditor', 'org_member', 'admin', 'owner', '', null, undefined]) {
    assert.equal(isOrgAdminRole(role), false, String(role))
  }
})

test('organization role labels and help keys cover new roles and keep unknown roles raw', () => {
  const expected = {
    org_admin: ['OrgRoleAdmin', 'OrgRoleAdminHelp'],
    org_operator: ['OrgRoleOperator', 'OrgRoleOperatorHelp'],
    org_auditor: ['OrgRoleAuditor', 'OrgRoleAuditorHelp'],
    org_member: ['OrgRoleMember', 'OrgRoleMemberHelp'],
  }
  for (const [role, [labelKey, helpKey]] of Object.entries(expected)) {
    assert.equal(orgRoleLabelKey(role), labelKey, role)
    assert.equal(orgRoleHelpKey(role), helpKey, role)
  }
  const keyTr = key => key
  assert.equal(orgRoleDisplayLabel('org_admin', keyTr), 'OrgRoleAdmin')
  assert.equal(orgRoleDisplayLabel('org_operator', keyTr), 'OrgRoleOperator')
  assert.equal(orgRoleDisplayLabel('org_auditor', keyTr), 'OrgRoleAuditor')
  assert.equal(orgRoleDisplayLabel('org_member', keyTr), 'OrgRoleMember')

  for (const unknown of [undefined, null, '', 'Admin', 'owner', 'constructor', '__proto__']) {
    assert.equal(isValidOrgRole(unknown), false, String(unknown))
    assert.equal(normalizeOrgRole(unknown), 'org_member', String(unknown))
    assert.equal(orgRoleLabelKey(unknown), null, String(unknown))
    assert.equal(orgRoleHelpKey(unknown), null, String(unknown))
  }
  assert.equal(orgRoleDisplayLabel('owner', keyTr), 'owner')
  assert.equal(orgRoleDisplayLabel('constructor', keyTr), 'constructor')
  for (const empty of [undefined, null, '']) {
    assert.equal(orgRoleDisplayLabel(empty, keyTr), 'OrgRoleUnknown', String(empty))
  }
})

test('assignable role options come only from the payload projection', () => {
  assert.deepEqual(
    normalizeOrgAssignableRoles(['org_admin', 'org_operator', 'org_auditor', 'org_member']),
    ['org_admin', 'org_operator', 'org_auditor', 'org_member'],
  )
  assert.deepEqual(
    normalizeOrgAssignableRoles(['org_admin', '', null, 4, 'org_admin', 'legacy_role']),
    ['org_admin', 'legacy_role'],
  )
  assert.deepEqual(normalizeOrgAssignableRoles(undefined), [])
  assert.deepEqual(normalizeOrgAssignableRoles('org_admin'), [])
  assert.deepEqual(normalizeOrgAssignableRoles({ 0: 'org_admin' }), [])
})

test('organization role and permission error keys exist in every locale', () => {
  const roleKeys = new Set()
  for (const role of ORG_ROLES) {
    roleKeys.add(orgRoleLabelKey(role))
    roleKeys.add(orgRoleHelpKey(role))
  }
  const keys = new Set([
    ...roleKeys,
    'OrgRoleUnknown',
    'OrgUsersReadOnlyNotice',
    'OrgErrorPermissionDenied',
    'OrgErrorRoleAssignForbidden',
    'OrgErrorTargetForbidden',
    'OrgErrorInvalidRole',
  ])
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
  assert.deepEqual(Object.keys(catalogs.ru).sort(), Object.keys(catalogs.en).sort())
  assert.deepEqual(Object.keys(catalogs.zh_CN).sort(), Object.keys(catalogs.en).sort())
})
