import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const locales = Object.fromEntries(['en', 'ru', 'zh_CN'].map(name => [
  name,
  JSON.parse(src('utils/i18n/' + name + '.json')),
]))
const sourceFiles = readdirSync(new URL('../src', import.meta.url), { recursive: true })
  .map(name => String(name))
  .filter(name => /\.(vue|js|mjs|ts)$/.test(name) && name !== 'utils/i18n.ts')

test('every route title and route name exists in all locales', () => {
  const router = src('router/index.ts')
  const keys = new Set([
    ...[...router.matchAll(/meta:\s*\{[^}]*\btitle:\s*['"]([^'"]+)['"]/g)].map(match => match[1]),
    ...[...router.matchAll(/\bname:\s*['"]([^'"]+)['"]/g)].map(match => match[1]),
  ])
  assert.ok(keys.size > 30)
  for (const [lang, catalog] of Object.entries(locales)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing route i18n key ${key}`)
    }
  }
})

test('every literal T key in admin-ui source exists in all locales', () => {
  const keys = new Set()
  for (const file of sourceFiles) {
    for (const match of src(file).matchAll(/\bT\(\s*(['"])([^'"]+)\1/g)) keys.add(match[2])
  }
  assert.ok(keys.size > 500)
  for (const [lang, catalog] of Object.entries(locales)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing i18n key ${key}`)
    }
  }
})

test('en, ru and zh_CN catalogs have identical keys and non-empty One entries', () => {
  const enKeys = Object.keys(locales.en).sort()
  assert.deepEqual(Object.keys(locales.ru).sort(), enKeys)
  assert.deepEqual(Object.keys(locales.zh_CN).sort(), enKeys)
  for (const [lang, catalog] of Object.entries(locales)) {
    for (const key of enKeys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} empty One for ${key}`)
    }
  }
})

test('organization MFA and registration policy keys exist in all locales', () => {
  const keys = [
    'MFAEnrollmentRequired', 'MFAOrgAdminRequired', 'MFAOrgAdminEnrollmentUnavailable',
    'MFAOrgAdminPolicyOff', 'ProductOrgAdminMFA', 'ProductOrgAdminMFAHelp', 'ProductRegistrationOrgClosed',
  ]
  for (const [lang, catalog] of Object.entries(locales)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing policy key ${key}`)
    }
  }
})

test('dynamic column settings label keys exist in all locales', () => {
  const keys = new Set(
    [...src('views/peer/columnSettings.ts').matchAll(/\blabel:\s*(['"])([^'"]+)\1/g)].map(match => match[2])
  )
  assert.ok(keys.size >= 14)
  for (const [lang, catalog] of Object.entries(locales)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing column label ${key}`)
    }
  }
})

test('table column and filter labels do not drift to literal ID, CPU, IP or uuid text', () => {
  for (const file of sourceFiles.filter(file => file.endsWith('.vue'))) {
    assert.doesNotMatch(src(file), /\blabel:\s*['"](?:ID|CPU|IP|uuid)['"]/, file)
  }
})

test('filter field labels and placeholders use translation keys', () => {
  const files = sourceFiles.filter(file => file.endsWith('.vue') && src(file).includes('const filterFields'))
  assert.ok(files.length >= 12)
  for (const file of files) {
    const text = src(file)
    assert.match(text, /const filterFields\s*=\s*computed\(\(\)\s*=>\s*\[/, `${file} filterFields must be reactive`)
    const start = text.indexOf('const filterFields')
    const open = text.indexOf('[', start)
    let depth = 0, end = -1, quote = ''
    for (let i = open; i < text.length; i++) {
      const ch = text[i]
      if (quote) {
        if (ch === '\\') i++
        else if (ch === quote) quote = ''
      } else if (ch === "'" || ch === '"' || ch === '`') quote = ch
      else if (ch === '[') depth++
      else if (ch === ']' && --depth === 0) { end = i; break }
    }
    assert.ok(end > open, file)
    const block = text.slice(open, end + 1)
    for (const match of block.matchAll(/\b(?:label|placeholder):\s*(['"])([^'"]+)\1\s*(?:,|\})/g)) {
      assert.fail(`${file} hardcodes filter text ${match[0]}`)
    }
  }
})

test('timezone preference labels are localized in every catalog', () => {
  for (const [lang, catalog] of Object.entries(locales)) {
    for (const key of ['Timezone', 'TimezoneHelp', 'TimezoneBrowserLocal', 'TimezoneEffective', 'TimezoneFilterNote', 'TimezoneNoMatch', 'TimezoneTriggerLabel']) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing timezone key ${key}`)
    }
    assert.match(catalog.HistoryCreatedRange.One, lang === 'zh_CN' ? /浏览器本地时间/ : lang === 'ru' ? /браузера/ : /browser local/i)
  }
})

test('theme switch uses localized labels and the English device group menu label is compact', () => {
  const themeSwitch = src('components/ui/ThemeSwitch.vue')
  for (const key of ['ThemeAuto', 'Light', 'Dark']) {
    assert.match(themeSwitch, new RegExp(`T\\(['"]${key}['"]\\)`))
  }
  assert.doesNotMatch(themeSwitch, />\s*(?:Auto|Light|Dark)\s*</)
  const label = locales.en.DeviceGroupManage.One
  assert.notEqual(label, locales.en.DeviceGroups.One)
  assert.ok(label.length <= 18, `English sidebar label too long: ${label}`)
})
