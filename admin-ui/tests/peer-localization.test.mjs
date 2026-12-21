import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const read = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const locales = ['en', 'ru', 'zh_CN'].map(name => ({
  name,
  catalog: JSON.parse(read('utils/i18n/' + name + '.json')),
}))

// Literal labels plus the keys selected at runtime by the status and
// assignment classifiers.
const dynamicKeys = [
  'PeerStatusEnabled', 'PeerStatusDisabled', 'DashboardUnknown',
  'PeerAssignmentNone', 'PeerAssignmentUnverified', 'PeerAssignmentVerified',
  'PeerEnableConfirm', 'PeerDisableConfirm', 'PeerEnabled', 'PeerDisabled',
  'PeerDeleteDone', 'PeerDeleteAlreadyGone', 'PeerDeleteAlreadyAbsent',
  'PeerDeleteUnknown', 'PeerDeleteNotFound',
]

test('every label of the All Devices management UI exists in every locale', () => {
  const source = read('views/peer/index.vue')
  const keys = new Set([
    ...[...source.matchAll(/\bT\(['"]([^'"]+)['"]/g)].map(match => match[1]),
    ...dynamicKeys,
  ])
  assert.ok(keys.size > 0)
  for (const { name, catalog } of locales) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${name} missing ${key}`)
    }
  }
})

test('status and delete confirmations keep their placeholders', () => {
  for (const { name, catalog } of locales) {
    for (const key of ['PeerEnableConfirm', 'PeerDisableConfirm', 'PeerStatusConfirmedAt', 'PeerDeleteConfirm', 'PeerBatchDeleteConfirm']) {
      assert.match(catalog[key].One, /\{\w+\}/, `${name}: ${key}`)
    }
  }
})
