import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import assert from 'node:assert/strict'
import vm from 'node:vm'
import { createPinia, defineStore } from 'pinia'

// Instantiate the actual store definitions with the installed Pinia version.
// Stub browser globals only; state creation and store IDs use real Pinia.
test('all admin stores initialize with the installed Pinia API and localize the Russian table sort label', () => {
  const pinia = createPinia()
  const ruBase = { el: { dialog: { close: '' }, table: { sortLabel: 'Sort by {column}', emptyText: 'No data' } } }
  const ctx = vm.createContext({
    defineStore,
    logo: '', zhCn: {}, en: {}, ruBase,
    localStorage: { getItem: () => null },
    window: { matchMedia: () => ({ matches: false }) },
    readDisplayTimezone: () => 'browser',
    writeDisplayTimezone: value => value,
  })
  const transpiler = new Bun.Transpiler({ loader: 'ts' })
  for (const [file, name, id, key] of [
    ['app.ts', 'useAppStore', 'App', 'setting'],
    ['router.ts', 'useRouteStore', 'router', 'routes'],
    ['tags.ts', 'useTagsStore', 'tags', 'tags'],
    ['org.ts', 'useOrgStore', 'org', 'selectedOrgId'],
    ['user.ts', 'useUserStore', 'user', 'route_names'],
  ]) {
    const source = transpiler.transformSync(
      readFileSync(new URL('../src/store/' + file, import.meta.url), 'utf8')
        .replace(/^import .*$/gm, '')
        .split('if (import.meta.hot)')[0],
    ).replace(/export const /g, 'const ')
    const useStore = vm.runInContext(source + '\n' + name, ctx)
    const store = useStore(pinia)
    assert.equal(store.$id, id)
    assert.ok(Object.hasOwn(store.$state, key))
    if (file === 'app.ts') {
      const ru = store.setting.langs.ru.value
      assert.deepEqual([ru.el.table.sortLabel, ru.el.table.emptyText, ruBase.el.table.sortLabel],
        ['Сортировать по {column}', 'No data', 'Sort by {column}'])
    }
  }
})

test('app store normalizes and persists the display timezone preference', () => {
  const pinia = createPinia()
  const writes = []
  const ctx = vm.createContext({
    defineStore,
    logo: '', zhCn: {}, en: {}, ruBase: { el: { dialog: { close: '' } } },
    localStorage: { getItem: key => key === 'display-timezone' ? 'Europe/Berlin' : null },
    window: { matchMedia: () => ({ matches: false }) },
    readDisplayTimezone: () => 'Europe/Berlin',
    writeDisplayTimezone: value => {
      const normalized = ['browser', 'Europe/Berlin', 'UTC'].includes(value) ? value : 'browser'
      writes.push(['display-timezone', normalized])
      return normalized
    },
  })
  const transpiler = new Bun.Transpiler({ loader: 'ts' })
  const source = transpiler.transformSync(
    readFileSync(new URL('../src/store/app.ts', import.meta.url), 'utf8')
      .replace(/^import .*$/gm, '')
      .split('if (import.meta.hot)')[0],
  ).replace(/export const /g, 'const ')
  const useAppStore = vm.runInContext(source + '\nuseAppStore', ctx)
  const store = useAppStore(pinia)
  assert.equal(store.setting.displayTimezone, 'Europe/Berlin')
  store.setDisplayTimezone('UTC')
  assert.equal(store.setting.displayTimezone, 'UTC')
  store.setDisplayTimezone('Not/AZone')
  assert.equal(store.setting.displayTimezone, 'browser')
  assert.deepEqual(writes, [['display-timezone', 'UTC'], ['display-timezone', 'browser']])
})
