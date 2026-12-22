import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const block = (text, marker) => {
  const start = text.indexOf(marker)
  assert.ok(start >= 0, marker)
  const open = text.indexOf('{', start)
  let depth = 0
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth++
    else if (text[i] === '}' && --depth === 0) return text.slice(open + 1, i)
  }
  assert.fail(`unclosed CSS block ${marker}`)
}

test('sidebar menu is accordion and collapsed icons center on the 64px axis', () => {
  const menu = src('layout/components/menu/index.vue')
  assert.match(menu, /<el-menu[\s\S]*?\bunique-opened\b[\s\S]*?>/)
  const collapsed = block(menu, '&.el-menu--collapse')
  assert.match(collapsed, /width:\s*64px/)
  assert.match(collapsed, /padding:\s*0\s*!important/)
  assert.match(collapsed, /margin-left:\s*0/)
  assert.match(collapsed, /margin-right:\s*0/)
  assert.match(collapsed, /justify-content:\s*center/)
  assert.match(collapsed, /\.el-icon[\s\S]*?margin:\s*0\s*!important/)
  assert.match(collapsed, /\.el-menu-item\s*>\s*span/)
  assert.match(collapsed, /\.el-sub-menu__title\s*>\s*span/)
  assert.match(collapsed, /\.el-sub-menu__icon-arrow/)
  assert.match(collapsed, /display:\s*none/)
})

test('menu labels expose localized title attributes for expanded and collapsed tooltips', () => {
  const item = src('layout/components/menu/item.vue')
  const titles = item.match(/:title="[^"]+"/g) || []
  assert.equal(titles.length, 4)
  assert.match(item, /<el-sub-menu[\s\S]*?:title="T\(route\.meta\?\.title\) \|\| T\(route\.name\)"/)
  assert.match(item, /<span :title="T\(route\.meta\?\.title\) \|\| T\(route\.name\)">/)
  assert.match(item, /<el-menu-item[\s\S]*?:title="T\(parseRoute\(route\)\.meta\?\.title\) \|\| T\(parseRoute\(route\)\.name\)"/)
  assert.match(item, /<span :title="T\(parseRoute\(route\)\.meta\?\.title\) \|\| T\(parseRoute\(route\)\.name\)">/)
})

test('layout transitions sidebar width quickly, isolates sidebar paint and reacts to locale width', () => {
  const layout = src('layout/index.vue')
  assert.match(layout, /:style="\{'--sideBarWidth': sideBarWidth\}"/)
  assert.match(layout, /computed\(\(\) => appStore\.setting\.locale\.sideBarWidth\)/)
  const left = block(layout, '.app-left')
  const duration = Number(left.match(/transition:\s*width\s+([\d.]+)s/)?.at(1))
  assert.ok(duration >= 0.2 && duration <= 0.25, `transition ${duration}`)
  assert.match(left, /transition:\s*width\s+[\d.]+s\s+ease/)
  assert.match(left, /will-change:\s*width/)
  assert.match(left, /contain:\s*layout\s+style/)
  assert.match(block(layout, '.app-container'), /min-width:\s*0/)
  const main = block(layout, '.app-main')
  assert.match(main, /min-width:\s*0/)
  // Main hosts non-appended dialogs: containment here would make it the
  // containing block of their position: fixed overlay.
  assert.doesNotMatch(main, /contain:/)
})

test('sidebar widths are locale-specific and Russian accommodates compact labels', () => {
  const app = src('store/app.ts')
  assert.match(app, /const SIDEBAR_WIDTH = '240px'/)
  assert.match(app, /const RU_SIDEBAR_WIDTH = '264px'/)
  assert.match(app, /'zh-CN':\s*\{[^}]*sideBarWidth:\s*SIDEBAR_WIDTH/)
  assert.match(app, /'en':\s*\{[^}]*sideBarWidth:\s*SIDEBAR_WIDTH/)
  assert.match(app, /'ru':\s*\{[^}]*sideBarWidth:\s*RU_SIDEBAR_WIDTH/)
  const ru = JSON.parse(src('utils/i18n/ru.json'))
  assert.equal(ru.FileTransferHistory.One, 'Передача файлов')
  const menu = src('layout/components/menu/index.vue')
  assert.match(menu, /--el-menu-base-level-padding:\s*14px/)
  assert.match(menu, /--el-menu-level-padding:\s*10px/)
})
