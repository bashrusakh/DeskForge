import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const style = (text, selector) => {
  const match = text.match(new RegExp(selector.replaceAll('.', '\\.') + '\\s*\\{([^}]*)\\}'))
  assert.ok(match, selector)
  return match[1]
}
const viewFiles = () => readdirSync(new URL('../src/views', import.meta.url), { recursive: true })
  .map(name => String(name))
  .filter(name => name.endsWith('.vue'))

const filteredListPages = [
  'views/user/index.vue',
  'views/peer/index.vue',
  'views/group/index.vue',
  'views/group/deviceGroupList.vue',
  'views/address_book/collection.vue',
  'views/address_book/index.vue',
  'views/tag/index.vue',
  'views/login/log.vue',
  'views/audit/connList.vue',
  'views/audit/fileList.vue',
  'views/share_record/index.vue',
  'views/my/address_book/index.vue',
  'views/my/peer/index.vue',
  'views/my/tag/index.vue',
  'views/user/token.vue',
  'views/org/users.vue',
  'views/org/devices.vue',
  'views/org/deviceGroups.vue',
]
const unfilteredListPages = [
  'views/my/address_book/collection.vue',
  'views/my/login_log/index.vue',
  'views/my/share_record/index.vue',
  'views/oauth/index.vue',
  'views/organizations/index.vue',
]

test('FilterBar renders an embedded top-labelled responsive grid with advanced fields', () => {
  const text = src('components/ui/FilterBar.vue')
  assert.match(text, /label-position="top"/)
  assert.match(text, /grid-template-columns:\s*repeat\(auto-fit,\s*minmax\(180px,\s*1fr\)\)/)
  assert.match(text, /@submit\.prevent="\$emit\('filter'\)"/)
  assert.match(text, /field-\$\{field\.key\}/)
  assert.doesNotMatch(text, /labelWidth|label-width/)
  assert.match(text, /T\(showAdvanced \? 'FewerFilters' : 'MoreFilters'\)/)
  assert.match(text, /countActiveFilters|resetDeclaredFilters/)
  assert.match(text, /field\.span === 2/)
  assert.match(style(text, '.filter-bar__field--span-2'), /grid-column:\s*span 2/)
  assert.match(text, /@media \(max-width: 720px\)[\s\S]*?\.filter-bar__field--span-2\s*\{[^}]*grid-column:\s*span 1/)
  assert.doesNotMatch(text, /<page-section/)
  assert.doesNotMatch(text, /ShowFilters|HideFilters/)
})

test('FilterBar Reset invokes field change hooks before emitting filter', () => {
  const text = src('components/ui/FilterBar.vue')
  const script = text.slice(text.indexOf('const invokeResetHandler'), text.indexOf('</script>'))
  assert.match(script, /resetDeclaredFilters\(props\.filters, props\.fields\)/)
  assert.match(script, /field\.props\?\.onChange/)
  assert.match(script, /field\.onChange/)
  assert.match(script, /Promise\.resolve\(handler\(props\.filters\[field\.key\]\)\)\.catch\(\(\) => \{\}\)/)
  const reset = script.slice(script.indexOf('const resetFilters'))
  assert.ok(reset.indexOf('resetDeclaredFilters') < reset.indexOf('invokeResetHandler'))
  assert.ok(reset.indexOf('invokeResetHandler') < reset.indexOf("emit('filter')"))
  assert.match(reset, /for \(const field of props\.fields\) invokeResetHandler\(field\)/)
})

test('ActionsToolbar remains mounted and frameless regardless of selection', () => {
  const text = src('components/ui/ActionsToolbar.vue')
  assert.match(text, /<div class="actions-toolbar">/)
  assert.match(text, /:disabled="busy \|\| !selected\.length"/)
  assert.match(style(text, ".actions-toolbar__count strong"), /font-variant-numeric:\s*tabular-nums/)
  assert.doesNotMatch(text, /SelectRowsToAction/)
  const css = style(text, '.actions-toolbar')
  assert.match(css, /justify-content:\s*flex-start/)
  assert.match(css, /padding:\s*0/)
  assert.match(css, /margin-bottom:\s*12px/)
  assert.match(css, /border:\s*0/)
  assert.match(css, /background:\s*transparent/)
})

test('ActionsToolbar keeps a single accessible selection announcement', () => {
  const text = src('components/ui/ActionsToolbar.vue')
  const template = text.slice(0, text.indexOf('</template>'))
  const toolbar = template.indexOf('<div class="actions-toolbar">')
  assert.ok(toolbar >= 0, 'toolbar remains mounted')
  const toolbarEnd = template.indexOf('</div>', template.indexOf('class="actions-toolbar__count"'))
  const live = template.indexOf('<span class="actions-toolbar__live"')
  assert.ok(toolbarEnd >= 0, 'toolbar closes after the count')
  assert.ok(live > toolbarEnd, 'live region must be a sibling rendered after the toolbar')
  const liveTag = template.match(/<span class="actions-toolbar__live"[^>]*>/)?.[0] || ''
  assert.doesNotMatch(liveTag, /v-if|v-show/)
  assert.match(liveTag, /role="status"/)
  assert.match(liveTag, /aria-live="polite"/)
  assert.match(liveTag, /aria-atomic="true"/)
  assert.match(template, /\{\{ liveMessage \}\}/)
  const countTag = template.match(/<span class="actions-toolbar__count"[^>]*>/)?.[0] || ''
  assert.doesNotMatch(countTag, /aria-live/)
  assert.match(countTag, /aria-hidden="true"/)
  const css = style(text, '.actions-toolbar__live')
  for (const rule of [
    /position:\s*absolute/,
    /width:\s*1px/,
    /height:\s*1px/,
    /padding:\s*0/,
    /margin:\s*-1px/,
    /overflow:\s*hidden/,
    /clip:\s*rect\(0 0 0 0\)/,
    /white-space:\s*nowrap/,
    /border:\s*0/,
  ]) {
    assert.match(css, rule)
  }
  const script = text.match(/<script setup[^>]*>([\s\S]*?)<\/script>/)[1]
  assert.match(script, /const liveMessage = computed/)
  assert.match(script, /props\.selected\.length/)
  assert.match(script, /T\('Selected'\)/)
  assert.match(script, /T\('NoRowsSelected'\)/)
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src('utils/i18n/' + lang + '.json'))
    assert.ok(typeof catalog.NoRowsSelected?.One === 'string' && catalog.NoRowsSelected.One.trim(), `${lang} NoRowsSelected`)
  }
})

test('PageSection exposes a separated footer slot', () => {
  const text = src('components/ui/PageSection.vue')
  assert.match(text, /<div v-if="\$slots\.footer" class="page-section__footer">[\s\S]*?<slot name="footer"><\/slot>/)
  const css = style(text, '.page-section__footer')
  assert.match(css, /display:\s*flex/)
  assert.match(css, /justify-content:\s*flex-end/)
  assert.match(css, /border-top:\s*1px solid/)
  assert.match(css, /padding-top:/)
  assert.match(css, /margin-top:/)
})

test('header shows sidebar context instead of the route title', () => {
  const header = src('layout/components/header.vue')
  assert.doesNotMatch(header, /route\.meta\??\.title/)
  assert.match(header, /findSidebarContext/)
  assert.match(header, /T\(headerContext\)/)
  const titleBlock = header.match(/\.header-title\s*\{[\s\S]*?\.title\s*\{([^}]*)\}/)
  assert.ok(titleBlock)
  assert.match(titleBlock[1], /font-size:\s*var\(--font-size-secondary\)/)
  assert.match(titleBlock[1], /color:\s*var\(--color-muted\)/)
  assert.match(titleBlock[1], /font-weight:\s*600/)
})

test('migrated list pages use one card with embedded filter bar and footer pagination', () => {
  const pages = [
    ...filteredListPages.map(path => ({ path, filtered: true })),
    ...unfilteredListPages.map(path => ({ path, filtered: false })),
  ]
  for (const { path, filtered } of pages) {
    const text = src(path)
    assert.equal((text.match(/<page-section\b/g) || []).length, 1, path)
    const section = text.slice(text.indexOf('<page-section'), text.lastIndexOf('</page-section>'))
    if (filtered) {
      assert.match(section, /<filter-bar\b/, path)
    } else {
      assert.doesNotMatch(section, /<filter-bar\b/, path)
    }
    assert.match(section, /<template #footer>[\s\S]*?class="list-footer__count"[\s\S]*?<el-pagination/, path)
    assert.doesNotMatch(text, /class="[^"]*\blist-(?:page|query)\b/, path)
    const listMarkup = text.split('<app-dialog')[0]
    assert.doesNotMatch(listMarkup, /<page-section[^>]*\b:title=/, path)
    assert.doesNotMatch(listMarkup, /\blabel-width=/, path)
    assert.doesNotMatch(listMarkup, /<el-form\b/, path)
  }
})

test('list footer counts retain accepted totals during same-query refresh', () => {
  for (const path of ['views/user/token.vue', 'views/oauth/index.vue', 'views/address_book/rule.vue']) {
    const countLine = src(path).split('\n').find(line => line.includes('list-footer__count')) || ''
    assert.match(countLine, /\(listRes\.loading && !listRes\.refreshing\) \|\| listRes\.error \? '—' : T\('RecordCount'/, path)
    assert.match(countLine, /count: listRes\.total/, path)
  }
})

test('share rules embedded list uses one titled card with footer pagination', () => {
  const text = src('views/address_book/rule.vue')
  assert.equal((text.match(/<page-section\b/g) || []).length, 1)
  assert.match(text, /<page-section\b[^>]*:title="T\('ShareRules'\)"[^>]*:subtitle="props\.collection\.name/)
  assert.match(text, /<template #actions>[\s\S]*?@click="getList"[\s\S]*?@click="toAdd"/)
  assert.match(text, /<template #footer>[\s\S]*?class="list-footer__count"[\s\S]*?<el-pagination/)
  const listMarkup = text.split('<app-dialog')[0]
  assert.doesNotMatch(listMarkup, /<filter-bar\b|<el-form\b|\blabel-width=/)
})

test('builder history pagination lives in the page-section footer', () => {
  const text = src('views/custom-client/index.vue')
  assert.equal((text.match(/<page-section\b/g) || []).length, 2)
  const history = text.slice(text.indexOf('<page-section class="build-history"'), text.indexOf('<el-dialog'))
  assert.match(history, /<template #footer>[\s\S]*?<el-pagination[\s\S]*?\/>\s*<\/template>/)
})

test('views remove legacy list cards and filter-form label widths', () => {
  for (const file of viewFiles()) {
    const text = readFileSync(new URL('../src/views/' + file, import.meta.url), 'utf8')
    assert.doesNotMatch(text, /\blist-(?:page|query)\b/, file)
    assert.doesNotMatch(text, /<el-form[^>]*\binline\b/, file)
  }
  assert.doesNotMatch(src('styles/style.scss'), /\.list-query\b/)
})

test('pages do not repeat a page-header or page-section heading', () => {
  for (const file of viewFiles()) {
    const text = readFileSync(new URL('../src/views/' + file, import.meta.url), 'utf8')
    const header = text.match(/<page-header\b[^>]*>/)
    const headerTitle = header?.[0].match(/:title="T\('([^']+)'\)"/)?.[1]
    const sectionTitles = [...text.matchAll(/<page-section\b[^>]*?:title="T\('([^']+)'\)"/g)].map(match => match[1])
    assert.equal(new Set(sectionTitles).size, sectionTitles.length, `${file}: duplicate section title`)
    if (headerTitle) assert.ok(!sectionTitles.includes(headerTitle), `${file}: duplicate page title ${headerTitle}`)
  }
})

test('more, fewer and endpoint headings exist in every locale', () => {
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src('utils/i18n/' + lang + '.json'))
    for (const key of ['MoreFilters', 'FewerFilters', 'ConfigEndpointsTitle']) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key}`)
    }
  }
})


test('bulk action consumers delegate selection count to the stable toolbar', () => {
  for (const file of viewFiles()) {
    const text = src('views/' + file)
    for (const [toolbar] of text.matchAll(/<actions-toolbar\b[\s\S]*?<\/actions-toolbar>/g)) {
      assert.doesNotMatch(toolbar, /\{\{\s*selected\.length/, file)
      assert.doesNotMatch(toolbar, /<actions-toolbar\b[^>]*\bv-if=/, file)
    }
  }
  assert.match(src('views/user/index.vue'), /<span class="account-action-hint">/)
})
