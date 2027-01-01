import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { settingGroups, settingTabs, settingFields, sourceLabels, draftValue, requestValue, isDirty, validDraft, visibleField, registrationHelpKey, fieldHelpKey, attentionCount, attentionLabel } from '../src/views/server/productSettings.ts'

test('fixed product vocabulary covers supported settings and is localized', () => {
  const names = settingFields.map(field => field.name)
  assert.equal(new Set(names).size, names.length)
  for (const name of ['app.show-swagger', 'app.register', 'app.require-admin-mfa', 'app.require-org-admin-mfa']) {
    assert.ok(names.includes(name), name)
  }
  assert.ok(!names.includes('rustdesk.relay-server'), 'native relay list has one editor')
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(readFileSync(new URL('../src/utils/i18n/' + lang + '.json', import.meta.url), 'utf8'))
    for (const key of [
      ...settingGroups.flatMap(group => [group.title, group.help]),
      ...settingFields.flatMap(field => [field.label, field.help]),
      ...Object.values(sourceLabels),
      'ProductRegistrationOrgClosed', 'ProductRegistrationHelp',
    ]) {
      assert.ok(catalog[key]?.One, lang + ': ' + key)
    }
  }
})

test('organization administrator MFA field lives in security and is gated by catalog rows', () => {
  const security = settingGroups.find(group => group.title === 'ProductSecurity')
  const orgMfa = security.fields.find(field => field.name === 'app.require-org-admin-mfa')
  assert.ok(orgMfa)
  assert.equal(orgMfa.type, 'switch')
  assert.equal(orgMfa.label, 'ProductOrgAdminMFA')
  assert.equal(orgMfa.help, 'ProductOrgAdminMFAHelp')
  const adminMfa = security.fields.find(field => field.name === 'app.require-admin-mfa')
  assert.equal(adminMfa.type, 'switch')
  assert.equal(adminMfa.label, 'ProductAdminMFA')
  assert.equal(adminMfa.help, 'ProductAdminMFAHelp')
  assert.equal(visibleField(orgMfa, undefined, {}), false)
  assert.equal(visibleField(orgMfa, null, {}), false)
  assert.equal(visibleField(orgMfa, { desired: false }, {}), true)
  assert.equal(visibleField(orgMfa, { desired: false, pending: true }, {}), true)
  const editor = readFileSync(new URL('../src/views/server/ProductSettingsEditor.vue', import.meta.url), 'utf8')
  assert.match(editor, /section\.fields\.filter\(item => visibleField\(item, rows\[item\.name\], drafts\)\)/)
  assert.ok(editor.includes("'app.require-org-admin-mfa'"))
})

test('registration help explains the effective organization policy', () => {
  assert.equal(registrationHelpKey(true), 'ProductRegistrationOrgClosed')
  assert.equal(registrationHelpKey(false), 'ProductRegistrationHelp')
  assert.equal(registrationHelpKey(undefined), 'ProductRegistrationHelp')
  const register = settingFields.find(field => field.name === 'app.register')
  assert.equal(fieldHelpKey(register, true), 'ProductRegistrationOrgClosed')
  assert.equal(fieldHelpKey(register, false), 'ProductRegistrationHelp')
  const adminMfa = settingFields.find(field => field.name === 'app.require-admin-mfa')
  assert.equal(fieldHelpKey(adminMfa, true), 'ProductAdminMFAHelp')
  const editor = readFileSync(new URL('../src/views/server/ProductSettingsEditor.vue', import.meta.url), 'utf8')
  assert.ok(editor.includes('fieldHelpKey(field, userStore.organizations_enabled)'))
  assert.equal((editor.match(/T\(helpKey\(field\)\)/g) || []).length, 2)
})

test('draft handling preserves false, zero, pending and deployment locks', () => {
  const swagger = settingFields.find(field => field.name === 'app.show-swagger')
  assert.equal(swagger.type, 'flag')
  assert.equal(validDraft(swagger, 0), true)
  assert.equal(validDraft(swagger, 1), true)
  assert.equal(validDraft(swagger, 2), false)
  const field = settingFields.find(field => field.name === 'app.web-client')
  assert.equal(draftValue(field, { desired: 0 }), 0)
  assert.equal(validDraft(field, 0), true)
  assert.equal(isDirty(field, { desired: 1 }, { [field.name]: 0 }), true)
  assert.equal(isDirty(field, { desired: 1, locked: true }, { [field.name]: 0 }), false)
  const direct = settingFields.find(field => field.name === 'rustdesk.ws-host')
  assert.equal(visibleField(direct, { desired: '' }, { 'rustdesk.ws-host': '', 'rustdesk.ws-proxy': true }), false)
  assert.equal(visibleField(direct, { desired: '', pending: true }, { 'rustdesk.ws-host': '', 'rustdesk.ws-proxy': true }), true)
  assert.equal(draftValue(direct, { redacted: true }), null)
})

test('duration is presented in minutes and saved as a Go duration', () => {
  const field = settingFields.find(field => field.type === 'duration')
  assert.equal(draftValue(field, { desired: '168h0m0s' }), 10080)
  assert.equal(draftValue(field, { desired: '1h30m0s' }), 90)
  assert.equal(requestValue(field, 90), '90m')
  assert.equal(validDraft(field, 0), false)
  assert.equal(validDraft(field, 90), true)
})

test('LDAP password is write-only and a blank draft never overwrites it', () => {
  const field = settingFields.find(field => field.type === 'secret')
  const row = { desired: true, secret: true, saved: true }
  assert.equal(draftValue(field, row), '')
  assert.equal(isDirty(field, row, { [field.name]: '' }), false)
  assert.equal(validDraft(field, ''), false)
  assert.equal(isDirty(field, row, { [field.name]: 'replacement' }), true)
})

test('settingTabs keep the six presentation tabs and nest LDAP mapping under LDAP', () => {
  assert.deepEqual(settingTabs.map(tab => tab.title), [
    'ProductGeneral', 'ProductConnection', 'ProductSecurity',
    'ProductIntegrations', 'ProductLDAP', 'ProductBuilder',
  ])
  assert.equal(settingTabs.some(tab => tab.title === 'ProductLDAPMapping'), false)
  for (const tab of settingTabs) {
    const expected = tab.title === 'ProductLDAP' ? ['ProductLDAP', 'ProductLDAPMapping'] : [tab.title]
    assert.deepEqual(tab.sections.map(section => section.title), expected, tab.title)
  }
  const ldap = settingTabs.find(tab => tab.title === 'ProductLDAP')
  assert.deepEqual(ldap.sections[1], settingGroups.find(group => group.title === 'ProductLDAPMapping'))

  const nestedFields = settingTabs.flatMap(tab => tab.sections.flatMap(section => section.fields))
  const nestedNames = nestedFields.map(field => field.name)
  assert.equal(new Set(nestedNames).size, nestedNames.length)
  assert.deepEqual(nestedNames, settingFields.map(field => field.name))
  assert.equal(nestedFields.every(field => settingFields.includes(field)), true)
})

test('attentionCount reports pending and dirty rows only, ignoring locked and unknown rows', () => {
  const fields = [
    { name: 'pending', type: 'text' },
    { name: 'clean', type: 'text' },
    { name: 'dirty', type: 'text' },
    { name: 'locked', type: 'text' },
    { name: 'lockedPending', type: 'text' },
    { name: 'missing', type: 'text' },
  ]
  const rows = {
    pending: { desired: 'a', locked: false, pending: true },
    clean: { desired: 'b', locked: false, pending: false },
    dirty: { desired: 'c', locked: false, pending: false },
    locked: { desired: 'd', locked: true, pending: false },
    lockedPending: { desired: 'e', locked: true, pending: true },
  }
  const drafts = { pending: 'a', clean: 'b', dirty: 'changed', locked: 'changed', lockedPending: 'e', missing: 'x' }
  assert.equal(attentionCount(fields, rows, drafts), 3)
  assert.equal(attentionCount(fields, rows, { ...drafts, dirty: 'c' }), 2)
  assert.equal(attentionCount(fields, rows, { ...drafts, pending: 'a', dirty: 'c', lockedPending: 'f', missing: 'x' }), 2)
  const noPendingRows = {
    clean: rows.clean,
    dirty: rows.dirty,
    locked: rows.locked,
  }
  assert.equal(attentionCount(fields, noPendingRows, drafts), 1)
  assert.equal(attentionCount(fields, noPendingRows, { ...drafts, dirty: 'c' }), 0)
  assert.equal(attentionCount([], rows, drafts), 0)
  assert.equal(attentionCount(fields, {}, {}), 0)
})

test('attentionLabel appends a count suffix only when attention is present', () => {
  const calls = []
  const translate = key => { calls.push(key); return `T:${key}` }
  assert.equal(attentionLabel(translate, 'ProductLDAPMapping', 0), 'T:ProductLDAPMapping')
  assert.equal(attentionLabel(translate, 'ProductLDAPMapping', undefined), 'T:ProductLDAPMapping')
  assert.equal(attentionLabel(translate, 'ProductLDAPMapping', 2), 'T:ProductLDAPMapping (2)')
  assert.equal(attentionLabel(translate, 'ProductGeneral', 1), 'T:ProductGeneral (1)')
  assert.deepEqual(calls, ['ProductLDAPMapping', 'ProductLDAPMapping', 'ProductLDAPMapping', 'ProductGeneral'])
})
