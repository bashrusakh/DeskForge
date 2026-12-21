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
  const transpiler = new Bun.Transpiler({ loader: 'ts' })
  for (const [file, name, id, key] of [
    ['app.ts', 'useAppStore', 'App', 'setting'],
    ['router.ts', 'useRouteStore', 'router', 'routes'],
    ['tags.ts', 'useTagsStore', 'tags', 'tags'],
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
  }
})
