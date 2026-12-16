import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { settingGroups, settingFields, sourceLabels, draftValue, requestValue, isDirty, validDraft, visibleField } from '../src/views/server/productSettings.mjs'

test('fixed product vocabulary covers supported settings and is localized', () => {
  const names = settingFields.map(field => field.name)
  assert.equal(new Set(names).size, names.length)
  assert.equal(names.length, 34)
  assert.ok(names.includes('app.show-swagger'))
  assert.ok(!names.includes('rustdesk.relay-server'), 'native relay list has one editor')
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(readFileSync(new URL('../src/utils/i18n/' + lang + '.json', import.meta.url), 'utf8'))
    for (const key of [...settingGroups.flatMap(group => [group.title, group.help]), ...settingFields.flatMap(field => [field.label, field.help]), ...Object.values(sourceLabels)]) {
      assert.ok(catalog[key]?.One, lang + ': ' + key)
    }
  }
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
