import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import assert from 'node:assert/strict'
import vm from 'node:vm'
import { createPinia, defineStore } from 'pinia'

// Instantiate the actual store definitions with the installed Pinia version.
// Stub browser globals only; state creation and store IDs use real Pinia.
test('all admin stores initialize with the installed Pinia API', () => {
  const pinia = createPinia()
  const ctx = vm.createContext({
    defineStore,
    logo: '', zhCn: {}, en: {}, ruBase: { el: { dialog: { close: '' } } },
    localStorage: { getItem: () => null },
    window: { matchMedia: () => ({ matches: false }) },
  })
  for (const [file, name, id, key] of [
    ['app', 'useAppStore', 'App', 'setting'],
    ['router', 'useRouteStore', 'router', 'routes'],
    ['tags', 'useTagsStore', 'tags', 'tags'],
    ['user', 'useUserStore', 'user', 'route_names'],
  ]) {
    const source = readFileSync(new URL('../src/store/' + file + '.js', import.meta.url), 'utf8')
      .replace(/^import .*$/gm, '')
      .replace(/export const /g, 'const ')
      .split('if (import.meta.hot)')[0]
    const useStore = vm.runInContext(source + '\n' + name, ctx)
    const store = useStore(pinia)
    assert.equal(store.$id, id)
    assert.ok(Object.hasOwn(store.$state, key))
  }
})
