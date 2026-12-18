import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { readServerIdentity, serverVersionText } from '../src/utils/serverIdentity.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const t = key => key

test('a reported version is shown verbatim and carries the beta marker', () => {
  const identity = readServerIdentity({ version: 'v1.0.0-49-g3a7566d', beta: true })
  assert.deepEqual(identity, { version: 'v1.0.0-49-g3a7566d', beta: true, state: 'ready' })
  assert.equal(serverVersionText(identity, t), 'v1.0.0-49-g3a7566d')
})

test('empty, missing or malformed versions are unknown and never beta', () => {
  for (const data of [
    { version: '', beta: true },
    { version: '   ', beta: true },
    { beta: true },
    { version: 42, beta: true },
  ]) {
    const identity = readServerIdentity(data)
    assert.equal(identity.version, '')
    assert.equal(identity.beta, false, JSON.stringify(data))
    assert.equal(serverVersionText(identity, t), 'ServerVersionUnknown')
  }
})

test('loading, unknown and unavailable states stay distinct', () => {
  assert.equal(serverVersionText({ version: '', beta: false, state: 'loading' }, t), 'ServerVersionLoading')
  assert.equal(serverVersionText({ version: '', beta: false, state: 'ready' }, t), 'ServerVersionUnknown')
  assert.equal(serverVersionText({ version: '', beta: false, state: 'error' }, t), 'ServerVersionUnavailable')
  assert.equal(serverVersionText(undefined, t), 'ServerVersionLoading')
})

test('the store fills identity from the existing admin config request and keeps it on refresh failure', () => {
  const store = src('store/app.js')
  assert.match(store, /serverIdentity: \{\s*version: '',\s*beta: false,\s*state: 'loading',?\s*\}/)
  assert.match(store, /this\.setting\.serverIdentity = readServerIdentity\(res\.data\)/)
  assert.match(store, /if \(identity && identity\.state !== 'ready'\) identity\.state = 'error'/)
})

test('sidebar renders the version and beta marker as one localized group', () => {
  const aside = src('layout/components/aside.vue')
  assert.match(aside, /T\('ServerVersion'\)/)
  assert.match(aside, /T\('ServerVersionBeta'\)/)
  assert.match(aside, /v-if="serverIdentity\.beta"/)
  assert.match(aside, /:data-state="serverIdentity\.state"/)
  const group = aside.slice(
    aside.indexOf('class="server-version"'),
    aside.indexOf('</div>', aside.indexOf('class="server-version"')),
  )
  assert.ok(group.indexOf('server-version__value') >= 0)
  assert.ok(group.indexOf('server-version__beta') > group.indexOf('server-version__value'))
  assert.match(aside, /var\(--color-primary-soft\)/)
  assert.match(aside, /var\(--color-border\)/)
  assert.doesNotMatch(aside, /\bv\d+\.\d+\.\d+/)
  assert.doesNotMatch(aside, /#[0-9a-fA-F]{3,8}\b/)
})

test('every version state string exists in all three locales', () => {
  const keys = new Set()
  const record = key => {
    keys.add(key)
    return key
  }
  serverVersionText({ state: 'loading' }, record)
  serverVersionText({ state: 'ready', version: '' }, record)
  serverVersionText({ state: 'error', version: '' }, record)
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src('utils/i18n/' + lang + '.json'))
    for (const key of [...keys, 'ServerVersion', 'ServerVersionBeta']) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
})
