import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const read = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const locales = ['en', 'ru', 'zh_CN'].map(name => ({
  name,
  catalog: JSON.parse(read('utils/i18n/' + name + '.json')),
}))
const views = ['views/custom-client/index.vue', 'views/server/github-build.vue']

test('builder and GitHub settings literal translation keys exist in every supported locale', () => {
  for (const view of views) {
    const keys = new Set([...read(view).matchAll(/\bT\(['"]([^'"]+)['"]/g)].map(match => match[1]))
    assert.ok(keys.size > 0, view)
    for (const { name, catalog } of locales) {
      for (const key of keys) {
        assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${view}: ${name} missing ${key}`)
      }
    }
  }
})

test('localized GitHub run labels preserve the run identifier placeholder', () => {
  for (const { name, catalog } of locales) {
    assert.match(catalog.GithubRunId.One, /\{id\}/, name)
  }
})
