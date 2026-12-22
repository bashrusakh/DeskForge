import test from 'node:test'
import assert from 'node:assert/strict'
import { ACCOUNT_ROLES, isAdminRole, roleHelpKey, roleLabelKey } from '../src/utils/roles.mjs'

test('canonical role list contains each API role exactly once', () => {
  assert.deepEqual([...ACCOUNT_ROLES], ['admin', 'operator', 'auditor', 'self-service'])
  assert.equal(new Set(ACCOUNT_ROLES).size, ACCOUNT_ROLES.length)
})

test('known roles map to their own label and help keys', () => {
  assert.deepEqual(ACCOUNT_ROLES.map(roleLabelKey), ['RoleAdmin', 'RoleOperator', 'RoleAuditor', 'RoleSelfService'])
  assert.deepEqual(ACCOUNT_ROLES.map(roleHelpKey), ['RoleAdminHelp', 'RoleOperatorHelp', 'RoleAuditorHelp', 'RoleSelfServiceHelp'])
})

test('unknown, empty and non-string roles fall back to self-service, never admin', () => {
  for (const role of [undefined, null, '', 'user', 'Admin', 'admin ', 'constructor', '__proto__']) {
    assert.equal(roleLabelKey(role), 'RoleSelfService')
    assert.equal(roleHelpKey(role), 'RoleSelfServiceHelp')
    assert.equal(isAdminRole(role), false)
  }
})

test('only the exact admin role is administrative', () => {
  assert.equal(isAdminRole('admin'), true)
  for (const role of ['operator', 'auditor', 'self-service']) assert.equal(isAdminRole(role), false)
})
