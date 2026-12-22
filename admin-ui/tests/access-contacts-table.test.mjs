import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dateCellProps, getColumnProps } from '../src/components/ui/dataTableColumns.mjs'
import { formatServerFull, formatServerShort } from '../src/utils/serverTime.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}
const block = (text, startMarker, endMarker) => {
  const start = text.indexOf(startMarker)
  assert.ok(start >= 0, startMarker)
  const end = text.indexOf(endMarker, start + startMarker.length)
  assert.ok(end > start, endMarker)
  return text.slice(start, end)
}
const matches = (text, patterns, label) => {
  for (const pattern of patterns) assert.match(text, pattern, label)
}
const p2Views = [
  'views/access/index.vue',
  'views/custom-client/index.vue',
  'views/oauth/index.vue',
  'views/address_book/index.vue',
  'views/my/address_book/index.vue',
]

test('access tables use compact tags, CellText names and wrapped consequence columns', () => {
  const view = src('views/access/index.vue')
  matches(view, [
    /import DataTable from '@\/components\/ui\/DataTable\.vue'\nimport CellText from '@\/components\/ui\/CellText\.vue'/,
    /prop: 'created_at', label: T\('CreatedAt'\), type: 'date', width: 190/,
    /label: T\('AccessUnverifiedBefore'\), slot: 'before', wrap: true, minWidth: 220/,
    /label: T\('AccessUnverifiedAfter'\), slot: 'after', wrap: true, minWidth: 260/,
    /\.consequence\s*\{[^}]*max-width:\s*100%/,
  ])
  assert.equal((view.match(/prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/g) || []).length, 2)
  assert.match(view, /<span v-if="row\.before" class="consequence consequence--before">/)
  assert.match(view, /<span v-else class="data-table__cell-meta">—<\/span>/)
  assert.match(view, /<span v-if="row\.after" class="consequence consequence--after">/)
  assert.doesNotMatch(view, /\stitle=/)
  assert.doesNotMatch(view, /toLocaleString|formatTime\b|new Date\(/)

  const granteeType = slotText(view, 'granteeType')
  matches(granteeType, [
    /<el-tag effect="plain">/,
    /<cell-text :text="T\(granteeLabelKey\(row\.grantee_type\)\)" \/>/,
  ])
  for (const slot of ['from', 'to', 'deviceGroup', 'grantee', 'guid']) {
    assert.match(slotText(view, slot), /<cell-text :text="/, slot)
  }

  const before = getColumnProps({ label: 'Before', slot: 'before', wrap: true, minWidth: 220 })
  const after = getColumnProps({ label: 'After', slot: 'after', wrap: true, minWidth: 260 })
  for (const props of [before, after]) {
    assert.ok(String(props.className).split(' ').includes('data-table__cell--wrap'))
    assert.equal('showOverflowTooltip' in props, false)
  }
  assert.match(view, /row-actions :actions="\[\s*\{ id: 'delete'[\s\S]*?deleteRule\(row\)/)
  assert.match(view, /row-actions :actions="\[\s*\{ id: 'delete'[\s\S]*?deleteGrant\(row\)/)
  assert.match(view, /:empty-title="T\('AccessNoUnverified'\)"/)
})

test('OAuth tags and pkce method use CellText and dates stay on the shared date layer', () => {
  const view = src('views/oauth/index.vue')
  matches(view, [
    /import DataTable from '@\/components\/ui\/DataTable\.vue'\n\s*import CellText from '@\/components\/ui\/CellText\.vue'/,
    /\{ prop: 'pkce_method', label: T\('PkceMethod'\), type: 'text', slot: 'pkceMethod' \}/,
    /prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/,
    /prop: 'updated_at', label: T\('UpdatedAt'\), type: 'date'/,
    /<row-actions :actions="\[\s*\{ id: 'toEdit', label: T\('Edit'\), run: \(\) => toEdit\(row\) \}/,
    /<el-form class="dialog-form" ref="form" :model="formData" :rules="rules"/,
  ])
  assert.doesNotMatch(view, /\stitle=|toLocaleString|formatTime\b|new Date\(/)
  assert.doesNotMatch(view, /prop: '(?:created_at|updated_at)'[^\n]*slot:/)

  const registration = slotText(view, 'registration')
  matches(registration, [
    /<el-tag :type="row\.auto_register \? 'success' : 'info'">/,
    /<cell-text :text="T\(row\.auto_register \? 'Available' : 'NotAvailable'\)" \/>/,
  ])
  const pkce = slotText(view, 'pkce')
  matches(pkce, [
    /<el-tag :type="row\.pkce_enable \? 'success' : 'info'">/,
    /<cell-text :text="row\.pkce_enable \? \(row\.pkce_method \|\| '—'\) : T\('NotAvailable'\)" \/>/,
  ])
  assert.match(slotText(view, 'pkceMethod'), /<cell-text :text="row\.pkce_method \|\| '—'" \/>/)
})

test('custom-client keeps the click build-log popover and uses shared tags/dates/CellText', () => {
  const view = src('views/custom-client/index.vue')
  matches(view, [
    /import CellText from '@\/components\/ui\/CellText\.vue'/,
    /components: \{[^}]*\bCellText\b/,
    /prop: 'created_at', type: 'date', sortable: 'custom'/,
    /<cell-text :text="row\.preset_name \|\| '—'" \/>/,
    /<span class="builder-action-bar__preset">\s*<cell-text :text="selectedPreset\?\.name \|\| T\('BuilderNoPreset'\)" \/>/,
  ])
  assert.doesNotMatch(view, /\bbuild-status-tag\b|\.build-status-tag\b/)
  assert.doesNotMatch(view, /toLocaleString|formatTime\b|new Date\(/)
  assert.doesNotMatch(view, /<span[^>]*\btitle=|<button[^>]*\btitle=/)

  const status = block(view, '<template #status=', '</data-table>')
  matches(status, [
    /<el-popover v-if="row\.build_log" placement="top" trigger="click" :width="480" popper-class="build-log-popover">/,
    /<pre style="[^"]*white-space:pre-wrap[^"]*">\{\{ row\.build_log \}\}<\/pre>/,
    /class="build-status-trigger"/,
    /aria-haspopup="dialog"/,
    /:aria-label="`\$\{T\('ViewBuildLog'\)\}: #\$\{row\.id\} — \$\{row\.app_name \|\| ''\} — \$\{T\(statusLabel\(row\.status\)\)\}`"/,
    /<el-tag :type="statusType\(row\.status\)">\{\{ T\(statusLabel\(row\.status\)\) \}\}<\/el-tag>/,
  ])
  assert.doesNotMatch(status, /size="small"|disclosure-tooltip|el-tooltip|\stitle=/)
  assert.match(status, /<\/el-popover>\s*<el-tag v-else :type="statusType\(row\.status\)">/)
})

test('address book views use shared inline/CopyableText/CellText slots and keep tags/filters intact', () => {
  for (const path of ['views/address_book/index.vue', 'views/my/address_book/index.vue']) {
    const view = src(path)
    matches(view, [
      /import CopyableText from '@\/components\/ui\/CopyableText\.vue'\n\s*import CellText from '@\/components\/ui\/CellText\.vue'/,
      /\{ prop: 'tags', label: T\('Tags'\), type: 'tag' \}/,
      /<filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">/,
      /<el-pagination/,
    ], path)
    assert.doesNotMatch(view, /device-id-cell|\.colors\b|toLocaleString|formatTime\b|new Date\(/, path)
    assert.doesNotMatch(view, /\stitle=|#tags=/, path)
    const id = slotText(view, 'id')
    matches(id, [
      /class="data-table__cell-inline"/,
      /<copyable-text :text="row\.id" \/>/,
    ], path)
    assert.match(slotText(view, 'collection'), /<cell-text :text="[^"]*MyAddressBook[^"]*'—'/, path)
  }

  const admin = src('views/address_book/index.vue')
  const owner = slotText(admin, 'owner')
  matches(owner, [
    /class="data-table__cell-inline"/,
    /<el-tag v-if="row\.user_id">/,
    /<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '—'" \/>/,
    /<span v-else class="data-table__cell-meta">—<\/span>/,
  ])
  assert.match(admin, /<row-actions :actions="\[[\s\S]*?connectByClient[\s\S]*?toEdit/)
  assert.match(src('views/my/address_book/index.vue'), /<row-actions :actions="\[[\s\S]*?toShowShare[\s\S]*?toEdit/)
})

test('P2 rows keep unix seconds priority and format with the server zone', () => {
  const created = Date.parse('2026-01-10T09:00:00Z')
  const rows = [
    { created_at: '2026-01-10 09:00:00', created_at_unix: created / 1000, updated_at: 'legacy', updated_at_unix: created / 1000 + 60 },
    { created_at: '2026-01-10T09:00:00Z', updated_at: '2026-01-10T09:01:00Z' },
  ]
  for (const row of rows) {
    for (const prop of ['created_at', 'updated_at']) {
      const props = dateCellProps(row, { prop, type: 'date' })
      assert.equal(formatServerShort(props.value, 'Europe/Moscow', { unit: props.unit }),
        prop === 'created_at' ? '2026-01-10 12:00' : '2026-01-10 12:01')
      assert.equal(formatServerFull(props.value, 'Europe/Moscow', { unit: props.unit }),
        prop === 'created_at'
          ? '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)'
          : '2026-01-10 12:01:00 (Europe/Moscow, UTC+03:00)')
    }
  }
  assert.deepEqual(dateCellProps({ created_at: '2026-01-10 09:00:00', created_at_unix: 0 }, { prop: 'created_at' }),
    { value: null, unit: 'seconds', legacy: false })
  const legacy = dateCellProps({ created_at: '2026-01-10 09:00:00' }, { prop: 'created_at' })
  assert.equal(legacy.legacy, true)
  assert.equal(formatServerShort(legacy.value, 'Europe/Moscow'), null)
})

test('P2 views avoid native titles/local date formatting and keep localized keys in parity', () => {
  const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
    lang, JSON.parse(src(`utils/i18n/${lang}.json`)),
  ]))
  for (const path of p2Views) {
    const view = src(path)
    assert.doesNotMatch(view, /toLocaleString|formatTime\b|new Date\(/, path)
    assert.doesNotMatch(view, /<span[^>]*\btitle=|<button[^>]*\btitle=/, path)
    const keys = new Set([...view.matchAll(/\bT\(['"]([^'"]+)['"]/g)].map(match => match[1]))
    assert.ok(keys.size > 0, path)
    for (const [lang, catalog] of Object.entries(catalogs)) {
      for (const key of keys) {
        assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key} (${path})`)
      }
    }
  }
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = catalogs[lang]
    for (const key of [
      'AuditUnknownTimezone', 'ServerTimeLoading', 'ServerTimeUnavailable',
      'ServerTimeZoneUnset', 'ServerTimeZoneInvalid', 'ServerTimeZoneUnsupported', 'ServerTimeLoadError',
    ]) {
      assert.ok(catalog[key]?.One?.trim(), `${lang} ${key}`)
    }
    assert.doesNotMatch(catalog.AuditUnknownTimezone.One, /UTC/i, lang)
  }
})
