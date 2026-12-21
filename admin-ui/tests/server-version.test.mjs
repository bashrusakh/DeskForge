import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { readServerIdentity, serverVersionText } from '../src/utils/serverIdentity.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const t = key => key

test('a reported version and commit are trimmed and the version carries the beta marker', () => {
  const identity = readServerIdentity({ version: ' v1.2.3 ', commit: ' 3a7566d ', beta: true })
  assert.deepEqual(identity, { version: 'v1.2.3', commit: '3a7566d', beta: true, state: 'ready' })
  assert.equal(serverVersionText(identity, t), 'v1.2.3')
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

test('commit follows the same trimming rules and is independent of the version', () => {
  assert.equal(readServerIdentity({}).commit, '')
  assert.equal(readServerIdentity({ commit: '' }).commit, '')
  assert.equal(readServerIdentity({ commit: '   ' }).commit, '')
  assert.equal(readServerIdentity({ commit: 3527 }).commit, '')
  const identity = readServerIdentity({ version: '', commit: ' 3527c77 ', beta: true })
  assert.deepEqual(identity, { version: '', commit: '3527c77', beta: false, state: 'ready' })
})

test('loading, unknown and unavailable states stay distinct', () => {
  assert.equal(serverVersionText({ version: '', commit: '', beta: false, state: 'loading' }, t), 'ServerVersionLoading')
  assert.equal(serverVersionText({ version: '', commit: '', beta: false, state: 'ready' }, t), 'ServerVersionUnknown')
  assert.equal(serverVersionText({ version: '', commit: '', beta: false, state: 'error' }, t), 'ServerVersionUnavailable')
  assert.equal(serverVersionText(undefined, t), 'ServerVersionLoading')
})

test('the store fills identity from the existing admin config request and keeps it on refresh failure', () => {
  const store = src('store/app.ts')
  assert.match(store, /serverIdentity: \{\s*version: '',\s*commit: '',\s*beta: false,\s*state: 'loading',?\s*\}/)
  assert.match(store, /const data = res\.data as AdminConfig/)
  assert.match(store, /this\.setting\.serverIdentity = readServerIdentity\(data\)/)
  assert.match(store, /if \(identity && identity\.state !== 'ready'\) identity\.state = 'error'/)
})

test('sidebar renders version, commit and beta marker as one localized group', () => {
  const aside = src('layout/components/aside.vue')
  assert.match(aside, /T\('ServerVersion'\)/)
  assert.match(aside, /T\('ServerVersionBeta'\)/)
  assert.match(aside, /v-if="serverIdentity\.beta"/)
  assert.match(aside, /v-if="serverIdentity\.commit"/)
  assert.match(aside, /:data-state="serverIdentity\.state"/)
  const group = aside.slice(
    aside.indexOf('class="server-version"'),
    aside.indexOf('</div>', aside.indexOf('class="server-version"')),
  )
  const value = group.indexOf('server-version__value')
  const commit = group.indexOf('server-version__commit')
  const beta = group.indexOf('server-version__beta')
  assert.ok(value >= 0)
  assert.ok(commit > value, 'commit follows the version')
  assert.ok(beta > commit, 'beta marker follows the commit')
  assert.match(aside, /\.server-version__commit\s*\{[^}]*color: var\(--color-muted\)/)
  assert.match(aside, /\.server-version__commit\s*\{[^}]*overflow-wrap: anywhere/)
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
