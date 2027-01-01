import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  COLUMN_WIDTHS_STORAGE_KEY,
  MAX_COLUMN_WIDTH,
  MIN_COLUMN_WIDTH,
  clampColumnWidth,
  isValidColumnWidthIdentity,
  readColumnWidths,
  resetColumnWidth,
  resolveColumnWidthIdentity,
  uniqueColumnWidthIdentities,
  writeColumnWidth,
} from '../src/components/ui/columnWidths.ts'
import { usageColumns } from '../src/views/rustdesk/usage.ts'

function memoryStorage (initial = null) {
  let value = initial
  return {
    read: () => value,
    write: next => { value = next },
    get value () { return value },
  }
}

const viewsRoot = fileURLToPath(new URL('../src/views/', import.meta.url))
const source = path => readFileSync(new URL(path, import.meta.url), 'utf8')
const vueFiles = dir => readdirSync(dir).flatMap(name => {
  const path = join(dir, name)
  if (statSync(path).isDirectory()) return vueFiles(path)
  return path.endsWith('.vue') ? [path] : []
})
const dataTableTags = text => [...text.matchAll(/<data-table\b/g)].map(match => {
  const start = match.index
  let quote = ''
  for (let end = start; end < text.length; end++) {
    const character = text[end]
    if (quote) {
      if (character === quote && text[end - 1] !== '\\') quote = ''
    } else if (character === '"' || character === "'") {
      quote = character
    } else if (character === '>') {
      return text.slice(start, end + 1)
    }
  }
  throw new Error('Unterminated DataTable opening tag')
})

test('width values are bounded and non-finite persisted values are discarded', () => {
  assert.equal(clampColumnWidth(12), MIN_COLUMN_WIDTH)
  assert.equal(clampColumnWidth(92.6), 93)
  assert.equal(clampColumnWidth(9000), MAX_COLUMN_WIDTH)
  assert.equal(clampColumnWidth(30, 120), 120)
  assert.deepEqual(readColumnWidths(() => JSON.stringify({
    devices: { 'prop:id': 90, invalid: 'wide', nan: null, broken: Infinity },
  })), { widths: { devices: { 'prop:id': 90 } }, failed: false })
  assert.deepEqual(readColumnWidths(() => null), { widths: {}, failed: false })
  assert.deepEqual(readColumnWidths(() => '{broken'), { widths: {}, failed: true })
  assert.deepEqual(readColumnWidths(() => { throw new Error('storage disabled') }), { widths: {}, failed: true })
})

test('DataTable resize handle captures pointer completion on the same control', () => {
  const table = source('../src/components/ui/DataTable.vue')
  assert.match(table, /@pointerdown="startColumnResize\(\$event, column\)"/)
  assert.match(table, /setPointerCapture\(event\.pointerId\)/)
  for (const [event, handler] of [
    ['pointermove', 'moveColumnResize'],
    ['pointerup', 'finishColumnResize'],
    ['pointercancel', 'cancelColumnResize'],
  ]) {
    assert.ok(table.includes(`@${event}="${handler}($event)"`), `${event} is handled by the resize control`)
  }
  assert.doesNotMatch(table, /document\.addEventListener\('pointer(?:move|up|cancel)'/)
})

test('table and stable column keys isolate preferences and survive sparse writes', () => {
  const storage = memoryStorage()
  assert.equal(writeColumnWidth(storage.read, storage.write, 'devices.all', 'prop:id', 180), true)
  assert.equal(writeColumnWidth(storage.read, storage.write, 'contacts.admin', 'prop:id', 240), true)
  assert.equal(writeColumnWidth(storage.read, storage.write, 'devices.all', 'prop:alias', 320), true)
  assert.deepEqual(readColumnWidths(storage.read), { failed: false, widths: {
    'devices.all': { 'prop:id': 180, 'prop:alias': 320 },
    'contacts.admin': { 'prop:id': 240 },
  } })
  assert.equal(storage.value.includes('peer_visible_columns'), false)
  assert.equal(COLUMN_WIDTHS_STORAGE_KEY, 'deskforge_table_widths_v1')
})

test('writes apply each column minimum; reset removes only its override and keeps other tables', () => {
  const storage = memoryStorage()
  writeColumnWidth(storage.read, storage.write, 'devices.all', 'prop:alias', 120, 160)
  writeColumnWidth(storage.read, storage.write, 'contacts.personal', 'prop:alias', 270)
  assert.equal(readColumnWidths(storage.read).widths['devices.all']['prop:alias'], 160)
  assert.equal(resetColumnWidth(storage.read, storage.write, 'devices.all', 'prop:alias'), true)
  assert.deepEqual(readColumnWidths(storage.read), {
    failed: false,
    widths: { 'contacts.personal': { 'prop:alias': 270 } },
  })
  assert.equal(resetColumnWidth(storage.read, storage.write, 'contacts.personal', 'prop:alias'), true)
  assert.equal(storage.value, null)
})

test('invalid identities and unavailable writes do not claim persistence', () => {
  const storage = memoryStorage()
  assert.equal(writeColumnWidth(storage.read, storage.write, '../bad', 'prop:id', 120), false)
  assert.equal(writeColumnWidth(storage.read, () => { throw new Error('quota') }, 'devices.all', 'prop:id', 120), false)
  assert.equal(writeColumnWidth(() => { throw new Error('blocked') }, storage.write, 'devices.all', 'prop:id', 120), false)
  assert.equal(resetColumnWidth(storage.read, () => { throw new Error('quota') }, 'devices.all', 'prop:id'), false)
  assert.equal(resetColumnWidth(() => { throw new Error('blocked') }, storage.write, 'devices.all', 'prop:id'), false)
  assert.deepEqual(readColumnWidths(storage.read), { failed: false, widths: {} })
})

test('malformed or unreadable preferences are never overwritten by a width operation', () => {
  for (const initial of ['{broken', JSON.stringify([])]) {
    const storage = memoryStorage(initial)
    assert.equal(writeColumnWidth(storage.read, storage.write, 'devices.all', 'prop:id', 180), false)
    assert.equal(resetColumnWidth(storage.read, storage.write, 'devices.all', 'prop:id'), false)
    assert.equal(storage.value, initial)
  }
  const inaccessible = memoryStorage('{"contacts.admin":{"prop:alias":240}}')
  assert.equal(writeColumnWidth(() => { throw new Error('blocked') }, inaccessible.write, 'devices.all', 'prop:id', 180), false)
  assert.equal(inaccessible.value, '{"contacts.admin":{"prop:alias":240}}')
})

test('width identities accept semantic keys and fail closed for absent, invalid, or duplicate keys', () => {
  assert.equal(resolveColumnWidthIdentity({ key: 'status-column' }), 'key:status-column')
  assert.equal(resolveColumnWidthIdentity({ label: 'Status' }), '')
  assert.equal(resolveColumnWidthIdentity({ slot: 'alias', key: 'different-key' }), 'slot:alias')
  assert.equal(isValidColumnWidthIdentity('key:status-column'), true)
  assert.equal(isValidColumnWidthIdentity(''), false)
  assert.equal(isValidColumnWidthIdentity('key:bad/key'), false)
  assert.deepEqual([...uniqueColumnWidthIdentities([
    'prop:alias', 'key:status-column', '', 'prop:alias', 'key:bad/key',
  ])], ['key:status-column'])
})

test('every shared DataTable placement has one stable scoped preference id', () => {
  const expected = new Map([
    ['views/access/index.vue', ['access.user-group-rules', 'access.device-group-grants', 'access.unverified-report']],
    ['views/address_book/collection.vue', ['address-book.collections.admin']],
    ['views/address_book/index.vue', ['contacts.admin']],
    ['views/address_book/rule.vue', ['address-book.rules.personal', 'address-book.rules.admin']],
    ['views/audit/connList.vue', ['audit.connections']],
    ['views/audit/fileList.vue', ['audit.files', 'audit.file-details']],
    ['views/custom-client/index.vue', ['custom-client.build-history']],
    ['views/device-token/index.vue', ['device-tokens.admin']],
    ['views/group/deviceGroupList.vue', ['groups.devices']],
    ['views/group/index.vue', ['groups.admin']],
    ['views/login/log.vue', ['login.history.admin']],
    ['views/my/address_book/collection.vue', ['address-book.collections.personal']],
    ['views/my/address_book/index.vue', ['contacts.personal']],
    ['views/my/info.vue', ['profile.identity-providers']],
    ['views/my/login_log/index.vue', ['login.history.personal']],
    ['views/my/peer/index.vue', ['devices.personal']],
    ['views/my/share_record/index.vue', ['share-records.personal']],
    ['views/my/tag/index.vue', ['tags.personal']],
    ['views/oauth/index.vue', ['oauth.providers.admin']],
    ['views/org/audit.vue', ['org.audit.login', 'org.audit.connections', 'org.audit.files', 'org.audit.server']],
    ['views/org/deviceGroups.vue', ['org.device-groups']],
    ['views/org/devices.vue', ['org.devices']],
    ['views/org/users.vue', ['org.users']],
    ['views/organizations/index.vue', ['admin.organizations']],
    ['views/peer/index.vue', ['devices.all', 'devices.import-errors']],
    ['views/rustdesk/control.vue', ['server.commands.catalog']],
    ['views/rustdesk/usage.vue', ['server.commands.relay-usage']],
    ['views/server/metrics.vue', ['server.metrics.rate-limit-denials']],
    ['views/server/upgrade.vue', ['server.upgrade.environment']],
    ['views/share_record/index.vue', ['share-records.admin']],
    ['views/tag/index.vue', ['tags.admin']],
    ['views/user/index.vue', ['users.admin']],
    ['views/user/token.vue', ['users.sessions']],
  ])
  const actualFiles = vueFiles(viewsRoot)
    .filter(path => dataTableTags(readFileSync(path, 'utf8')).length > 0)
    .map(path => `views/${relative(viewsRoot, path).replaceAll('\\', '/')}`)
    .sort()
  assert.deepEqual(actualFiles, [...expected.keys()].sort(), 'discovered shared DataTable view inventory')

  const allIds = []
  let declarations = 0
  for (const [viewPath, expectedIds] of expected) {
    const tags = dataTableTags(source(`../src/${viewPath}`))
    declarations += tags.length
    const actualIds = tags.flatMap(tag => {
      const attributes = [...tag.matchAll(/\s(:?table-id)\s*=\s*"([^"]*)"/g)]
      assert.equal(attributes.length, 1, `${viewPath}: each DataTable needs one stable table-id`)
      const [, binding, value] = attributes[0]
      if (binding === ':table-id') {
        assert.equal(viewPath, 'views/address_book/rule.vue', 'only the shared Rules component has scoped IDs')
        assert.equal(value, "props.is_my ? 'address-book.rules.personal' : 'address-book.rules.admin'")
        return [...value.matchAll(/'([^']+)'/g)].map(([, id]) => id)
      }
      return [value]
    })
    assert.deepEqual(actualIds, expectedIds, viewPath)
    allIds.push(...actualIds)
  }

  assert.equal(declarations, 40, 'source declaration inventory')
  assert.equal(allIds.length, 41, 'logical placements including both shared Rules modes')
  assert.equal(new Set(allIds).size, allIds.length, 'table IDs must never collide')
  for (const id of allIds) assert.equal(isValidColumnWidthIdentity(id), true, id)
})

test('tuple-backed DataTable columns use semantic slot identities without changing mobile rows', () => {
  const audit = source('../src/views/audit/fileList.vue')
  assert.match(audit, /\{ label: T\('FileName'\), type: 'text', slot: 'fileName' \}/)
  assert.match(audit, /\{ label: T\('Size'\), type: 'size', slot: 'size' \}/)
  assert.match(audit, /<template #fileName="\{ row: _row \}">\s*<cell-text :text="_row\[0\]" \/>/)
  assert.doesNotMatch(audit, /prop:\s*['"](?:0|1)['"]/)

  const usage = source('../src/views/rustdesk/usage.vue')
  assert.match(usage, /:columns="tableColumns"/)
  assert.match(usage, /columns\.value\.map\(\(\{ prop: _prop, \.\.\.column \}\) => column\)/)
  const usageTableColumns = usageColumns(key => key).map(({ prop: _prop, ...column }) => column)
  assert.deepEqual(usageTableColumns.map(resolveColumnWidthIdentity), [
    'slot:usageIp', 'slot:usageTime', 'slot:usageTotal',
    'slot:usageHighest', 'slot:usageAverage', 'slot:usageSpeed',
  ])
  assert.equal(uniqueColumnWidthIdentities(usageTableColumns.map(resolveColumnWidthIdentity)).size, 6)
})

test('service ordinals stay visible as non-resizable built-in index columns', () => {
  const peer = source('../src/views/peer/index.vue')
  assert.match(peer, /\{ type: 'index', index: \(index: number\) => importResult\.failures\[index\]\?\.index \?\? index, label: T\('Index'\), width: 80 \}/)
  assert.match(source('../src/components/ui/DataTable.vue'), /!isBuiltinColumn\(column\)/)
})

test('column-width controls remain localized in all supported locales', () => {
  const table = source('../src/components/ui/DataTable.vue')
  assert.match(table, /Boolean\(props\.tableId && uniqueResizeIdentities\.value\.has\(columnIdentity\(column\)\)/)
  assert.match(table, /resolveColumnType\(column\) !== 'actions'/)
  assert.match(table, /resolveColumnWidthIdentity\(column\)/)
  assert.match(table, /uniqueColumnWidthIdentities\(props\.columns/)

  for (const locale of ['en', 'ru', 'zh_CN']) {
    const messages = JSON.parse(source(`../src/utils/i18n/${locale}.json`))
    assert.ok(messages.ResizeTableColumn.One.includes('{column}'), `${locale} column name placeholder`)
    assert.ok(messages.ResizeTableColumnHelp.One.includes('Home'), `${locale} reset key`)
    for (const key of ['NarrowTableColumn', 'WidenTableColumn']) {
      assert.ok(messages[key].One.includes('{column}'), `${locale} ${key} column name placeholder`)
    }
    assert.ok(messages.ResetTableColumnWidth.One.trim(), `${locale} reset action`)
    assert.ok(messages.TableColumnWidthLoadFailed.One.trim(), `${locale} load failure`)
    assert.ok(messages.TableColumnWidthNotSaved.One.trim(), `${locale} save failure`)
  }
})
