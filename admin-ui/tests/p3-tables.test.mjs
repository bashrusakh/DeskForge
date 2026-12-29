import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { getColumnProps, resolveColumnType } from '../src/components/ui/dataTableColumns.ts'
import { usageColumns } from '../src/views/rustdesk/usage.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang, JSON.parse(src(`utils/i18n/${lang}.json`)),
]))
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}
const matches = (text, patterns, label) => {
  for (const pattern of patterns) assert.match(text, pattern, label)
}
const dateViews = [
  'views/tag/index.vue',
  'views/my/tag/index.vue',
  'views/group/index.vue',
  'views/group/deviceGroupList.vue',
  'views/address_book/rule.vue',
  'views/address_book/collection.vue',
  'views/my/address_book/collection.vue',
]
const p3Views = [
  ...dateViews,
  'views/my/info.vue',
  'views/rustdesk/usage.vue',
  'views/rustdesk/control.vue',
]

test('P3 views use shared table primitives without DataTable size, native titles or local overrides', () => {
  for (const path of p3Views) {
    const view = src(path)
    assert.match(view, /<data-table\b/, path)
    assert.doesNotMatch(view, /<data-table\b[^>]*\bsize\s*=/, path)
    assert.doesNotMatch(view, /size="small"/, path)
    assert.doesNotMatch(view, /\stitle=/, path)
    assert.doesNotMatch(view, /\b(?:toLocaleString|toISOString|formatTime)\b|new Date\(|\bUTC\b/, path)
    assert.doesNotMatch(view, /from '@\/utils\/time'/, path)
    assert.doesNotMatch(view, /\.data-table\s*\{/, path)
  }
  for (const path of p3Views.filter(path => path !== 'views/rustdesk/usage.vue')) {
    assert.match(src(path), /<row-actions\b/, path)
  }
})

test('P3 date columns use shared date geometry and displayTime without overrides', () => {
  for (const path of dateViews) {
    const view = src(path)
    assert.match(view, /prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/, path)
    assert.doesNotMatch(view, /prop: '(?:created_at|updated_at)'[^\n]*slot:/, path)
  }
  for (const path of [
    'views/tag/index.vue',
    'views/my/tag/index.vue',
    'views/group/index.vue',
    'views/group/deviceGroupList.vue',
  ]) {
    assert.match(src(path), /prop: 'updated_at', label: T\('UpdatedAt'\), type: 'date'/, path)
  }
  const props = getColumnProps({ prop: 'created_at', type: 'date' })
  assert.equal(props.width, 156)
  assert.equal(resolveColumnType({ prop: 'created_at' }), 'date')
  assert.equal('showOverflowTooltip' in props, false)
})

test('tag and collection tables use CellText cells with em dash fallbacks and keep swatches/sorting/actions', () => {
  for (const path of ['views/tag/index.vue', 'views/my/tag/index.vue']) {
    const view = src(path)
    matches(view, [
      /import CellText from '@\/components\/ui\/CellText\.vue'/,
      /\{ prop: 'name', label: T\('Name'\), type: 'text' \}/,
      /\{ label: T\('Color'\), type: 'text', slot: 'color' \}/,
      /\{ prop: 'id', label: T\('Id'\), type: 'text' \}/,
      /<row-actions :actions="\[\s*\{ id: 'toEdit', label: T\('Edit'\), run: \(\) => toEdit\(row\) \}/,
      /<el-color-picker[^>]*v-model="formData\.color"/,
      /<span class="visually-hidden">\{\{ T\('Color'\) \+ ': ' \+ \(currentColor \|\| '—'\) \}\}<\/span>/,
    ], path)
    assert.match(slotText(view, 'collection'),
      /<cell-text :text="row\.collection_id === 0 \? T\('MyAddressBook'\) : \([^\n]*\|\| '—'\)" \/>/, path)
    const color = slotText(view, 'color')
    assert.match(color, /class="colors"[\s\S]*?class="colorbox"/, path)
    assert.match(color,
      /<span class="visually-hidden">\{\{ T\('Color'\) \+ ': ' \+ \(row\.color \|\| '—'\) \}\}<\/span>/, path)
    assert.match(color, /<div :style="\{backgroundColor: row\.color\}" class="dot" aria-hidden="true"><\/div>/, path)
    assert.equal((view.match(/class="dot" aria-hidden="true"/g) || []).length, 2, path)
    assert.match(view, /\.colorbox\s*\{[\s\S]*?width:\s*50px;[\s\S]*?height:\s*30px;[\s\S]*?\.dot\s*\{[\s\S]*?width:\s*10px;[\s\S]*?height:\s*10px;/, path)
  }
  const adminTag = src('views/tag/index.vue')
  matches(slotText(adminTag, 'owner'), [
    /class="data-table__cell-inline"/,
    /<el-tag v-if="row\.user_id">/,
    /<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '—'" \/>/,
    /<span v-else class="data-table__cell-meta">—<\/span>/,
  ])
  assert.doesNotMatch(slotText(adminTag, 'owner'), /\stitle=|:title=|size="small"/)

  const adminCollection = src('views/address_book/collection.vue')
  const myCollection = src('views/my/address_book/collection.vue')
  for (const [path, view] of [['admin', adminCollection], ['my', myCollection]]) {
    assert.match(view, /\{ prop: 'created_at', label: T\('CreatedAt'\), type: 'date' \}/, path)
    assert.match(view, /<row-actions :actions="\[[\s\S]*?id: 'toEdit'[\s\S]*?id: 'showRules'/, path)
    assert.match(view, /<el-pagination/, path)
    assert.doesNotMatch(view, /\.device-id-cell\b|\.colors\b|<style\b/, path)
  }
  matches(adminCollection, [
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /const sortFields = \["name","owner","created_at"\]/,
  ])
  matches(slotText(adminCollection, 'owner'), [
    /class="data-table__cell-inline"/,
    /<el-tag v-if="row\.user_id">/,
    /<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '—'" \/>/,
    /<span v-else class="data-table__cell-meta">—<\/span>/,
  ])
  matches(myCollection, [
    /const sortFields = \["name","created_at"\]/,
    /id: 0, name: T\('MyAddressBook'\)/,
  ])
})

test('profile sign-in table uses compact CellText status and RowActions with provider guards intact', () => {
  const view = src('views/my/info.vue')
  matches(view, [
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /import RowActions from '@\/components\/ui\/RowActions\.vue'/,
    /\{ prop: 'op', label: T\('IdP'\), type: 'text' \}/,
    /\{ label: T\('Status'\), type: 'status', slot: 'status' \}/,
    /\{ label: T\('Actions'\), type: 'actions', slot: 'actions' \}/,
    /const providerActionsBlocked = \(\) => oidcLoading\.value \|\| oidcError\.value \|\| busyProvider\.value !== null/,
    /ElMessageBox\.confirm\(T\('ProfileDisconnectConfirm', \{ provider: row\.op \}\)/,
    /<mfa-settings\s*\/>/,
  ])
  const status = slotText(view, 'status')
  matches(status, [
    /<el-tag :type="row\.status === 1 \? 'success' : 'info'">/,
    /<cell-text :text="T\(row\.status === 1 \? 'ProfileProviderConnected' : 'ProfileProviderDisconnected'\)" \/>/,
  ])
  assert.doesNotMatch(status, /\stitle=|:title=|size="small"/)
  const actions = slotText(view, 'actions')
  matches(actions, [
    /<row-actions :actions="\[/,
    /id: 'connect'[\s\S]*?label: T\('ProfileConnectProvider'\)[\s\S]*?run: \(\) => toBind\(row\)[\s\S]*?visible: row\.status !== 1[\s\S]*?disabled: busyProvider !== null[\s\S]*?loading: busyProvider === row\.op/,
    /id: 'disconnect'[\s\S]*?label: T\('ProfileDisconnectProvider'\)[\s\S]*?run: \(\) => toUnBind\(row\)[\s\S]*?visible: row\.status === 1[\s\S]*?danger: true[\s\S]*?disabled: busyProvider !== null[\s\S]*?loading: busyProvider === row\.op/,
  ])
  assert.doesNotMatch(actions, /<el-button/)
})

test('usage duration stays text and server control keeps RowActions plus compact capability tags', () => {
  const usage = src('views/rustdesk/usage.vue')
  matches(usage, [
    /<data-table[\s\S]*?:columns="tableColumns"/,
    /const columns = computed\(\(\) => usageColumns\(T\)\.map/,
    /const tableMinWidth = computed\(\(\) => columns\.value\.reduce/,
    /:empty-title="T\('TableNoRecords'\)"/,
    /const narrow = ref/,
    /class="usage-records"/,
  ])
  assert.doesNotMatch(usage, /size="small"|\stitle=/)

  const columns = usageColumns(key => key)
  assert.deepEqual(columns[1], { prop: '1', slot: 'usageTime', label: 'CommandUsageTime', type: 'text' })
  assert.equal(resolveColumnType(columns[1]), 'text')
  const props = getColumnProps(columns[1])
  assert.equal(props.align, 'left')
  assert.equal(props.headerAlign, 'left')
  assert.equal(props.minWidth, 150)
  assert.equal(props.width, undefined)
  assert.equal('type' in props, false)

  const control = src('views/rustdesk/control.vue')
  matches(control, [
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /import RowActions from '@\/components\/ui\/RowActions\.vue'/,
    /class="server-control-page__capabilities mb-15" role="status" :aria-busy="checkingCapabilities"/,
    /<cell-text :text="targetLabel\(row\.target\)" \/>/,
    /\.server-control-page__capabilities :deep\(\.el-tag\)\s*\{[\s\S]*?height:\s*var\(--table-tag-height[\s\S]*?padding:\s*0 var\(--table-tag-padding-x/,
    /const refreshCapabilities = async/,
    /const submitCmd = async/,
    /@confirm="submit"/,
  ])
  assert.doesNotMatch(control, /\.data-table\s*\{/)
  assert.doesNotMatch(control, /size="small"/)
  const actionsStart = control.indexOf('<template #actions="{ row }">')
  assert.ok(actionsStart >= 0)
  const actions = control.slice(actionsStart, control.indexOf('</template>', actionsStart))
  matches(actions, [
    /id: 'send'[\s\S]*?disabled: !canSendCmd\(row\.target\)/,
    /id: 'edit'[\s\S]*?visible: !!row\.id/,
    /id: 'delete'[\s\S]*?visible: !!row\.id[\s\S]*?danger: true/,
  ])
})

test('group and share-rule slots use CellText/tags and keep dialogs and row actions intact', () => {
  const group = src('views/group/index.vue')
  matches(group, [
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /\{ prop: 'created_at', label: T\('CreatedAt'\), type: 'date' \}/,
    /\{ prop: 'updated_at', label: T\('UpdatedAt'\), type: 'date' \}/,
    /<cell-text :text="row\.type === 1 \? T\('CommonGroup'\) : T\('SharedGroup'\)" \/>/,
    /<row-actions :actions="\[\s*\{ id: 'toEdit', label: T\('Edit'\), run: \(\) => toEdit\(row\) \}/,
    /<app-dialog[\s\S]*?@confirm="submit"/,
  ])
  const deviceGroups = src('views/group/deviceGroupList.vue')
  matches(deviceGroups, [
    /\{ prop: 'name', label: T\('Name'\), type: 'text' \}/,
    /\{ prop: 'created_at', label: T\('CreatedAt'\), type: 'date' \}/,
    /\{ prop: 'updated_at', label: T\('UpdatedAt'\), type: 'date' \}/,
    /<row-actions :actions="\[\s*\{ id: 'toEdit', label: T\('Edit'\), run: \(\) => toEdit\(row\) \}/,
  ])
  const rule = src('views/address_book/rule.vue')
  matches(rule, [
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /\{ prop: 'created_at', label: T\('CreatedAt'\), type: 'date' \}/,
    /<row-actions :actions="\[\s*\{ id: 'toEdit', label: T\('Edit'\), run: \(\) => toEdit\(row\) \}/,
    /@confirm="submit"/,
  ])
  assert.match(slotText(rule, 'rule'), /<cell-text :text="rules\.find\(r => r\.value === row\.rule\)\?\.label \|\| '—'" \/>/)
  assert.match(slotText(rule, 'type'),
    /<el-tag effect="plain">\s*<cell-text :text="types\.find\(t => t\.value === row\.type\)\?\.label \|\| '—'" \/>\s*<\/el-tag>/)
  matches(slotText(rule, 'shareTo'), [
    /<cell-text v-if="row\.type === TYPE_U" :text="users\.find\(u => u\.id === row\.to_id\)\?\.username \|\| '#' \+ row\.to_id" \/>/,
    /<cell-text v-else-if="row\.type === TYPE_G" :text="groups\.find\(g => g\.id === row\.to_id\)\?\.name \|\| '#' \+ row\.to_id" \/>/,
    /<span v-else class="data-table__cell-meta">—<\/span>/,
  ])
})

test('P3 views localize every used key with en/ru/zh_CN parity and no UTC claims', () => {
  const enKeys = Object.keys(catalogs.en).sort()
  assert.deepEqual(Object.keys(catalogs.ru).sort(), enKeys)
  assert.deepEqual(Object.keys(catalogs.zh_CN).sort(), enKeys)
  for (const path of p3Views) {
    const view = src(path)
    const keys = new Set([...view.matchAll(/\bT\(\s*(['"])([^'"]+)\1/g)].map(match => match[2]))
    for (const match of view.matchAll(/T\(\s*[^)\n]*\?\s*'([^']+)'\s*:\s*'([^']+)'/g)) {
      keys.add(match[1])
      keys.add(match[2])
    }
    assert.ok(keys.size > 0, path)
    for (const [lang, catalog] of Object.entries(catalogs)) {
      for (const key of keys) {
        assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key} (${path})`)
      }
    }
  }
  for (const key of [
    'MyAddressBook', 'ProfileProviderConnected', 'ProfileProviderDisconnected',
    'ProfileConnectProvider', 'ProfileDisconnectProvider', 'Actions',
    'CommonGroup', 'SharedGroup', 'Read', 'ReadWrite', 'FullControl', 'Group', 'User',
    'RuleRecipient', 'RuleRecipientType', 'RulePermission', 'CommandUsageTime',
  ]) {
    for (const [lang, catalog] of Object.entries(catalogs)) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key}`)
    }
  }
  for (const [lang, catalog] of Object.entries(catalogs)) {
    assert.doesNotMatch(catalog.AuditUnknownTimezone.One, /UTC/i, lang)
  }
})
