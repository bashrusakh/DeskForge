import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { getColumnProps, resolveColumnType } from '../src/components/ui/dataTableColumns.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}
const matches = (text, patterns, label) => {
  for (const pattern of patterns) assert.match(text, pattern, label)
}

test('user view keeps compact tags, CellText and date columns without native titles', () => {
  const view = src('views/user/index.vue')
  matches(view, [
    /import DataTable from '@\/components\/ui\/DataTable\.vue'\n  import CellText from '@\/components\/ui\/CellText\.vue'/,
    /prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/,
    /prop: 'updated_at', label: T\('UpdatedAt'\), type: 'date'/,
    /const sortFields = \["username","nickname","created_at"\]/,
    /key: 'username'[^\n]*\n[^\n]*key: 'email'/,
    /selectable[\s\S]*?row-key="id"[\s\S]*?@selection-change/,
    /<el-pagination/,
  ])
  assert.doesNotMatch(view, /prop: '(?:created_at|updated_at)'[^\n]*slot:/)
  assert.doesNotMatch(view, /\stitle=/)
  assert.doesNotMatch(view, /toLocaleString|toISOString|formatTime\b|new Date\(/)
  assert.doesNotMatch(view, /\bUTC\b/)

  const group = slotText(view, 'group')
  matches(group, [
    /class="data-table__cell-inline"/,
    /<el-tag v-if="row\.group_id">\s*<cell-text :text="listRes\.groups\.find\(g => g\.id === row\.group_id\)\?\.name \|\| '#' \+ row\.group_id" \/>\s*<\/el-tag>/,
    /<span v-else class="data-table__cell-meta">—<\/span>/,
  ])
  assert.doesNotMatch(group, /\btitle=|>\s*-\s*</)

  const role = slotText(view, 'role')
  assert.match(role, /<cell-text :text="T\(roleLabelKey\(row\.role\)\)" \/>/)
  assert.doesNotMatch(role, /\btitle=/)

  const status = slotText(view, 'status')
  assert.match(status, /<el-tag :type="row\.status === ENABLE_STATUS \? 'success' : 'info'">/)
  assert.match(status, /<cell-text :text="T\(row\.status === ENABLE_STATUS \? 'AccountActive' : 'AccountBlocked'\)" \/>/)
  assert.doesNotMatch(status, /\btitle=/)
})

test('login history views use CellText owner/peer slots, em dash fallbacks and displayTime', () => {
  for (const [path, admin] of [['views/login/log.vue', true], ['views/my/login_log/index.vue', false]]) {
    const view = src(path)
    matches(view, [
      /import CellText from '@\/components\/ui\/CellText\.vue'/,
      /import DataTable from '@\/components\/ui\/DataTable\.vue'/,
      /prop: 'created_at', label: T\('CreatedAt'\), type: 'date'/,
      /const sortFields = \["created_at"\]/,
      /selectable[\s\S]*?@selection-change[\s\S]*?row-key="id"/,
      /<el-pagination/,
    ], path)
    assert.doesNotMatch(view, /prop: 'created_at'[^\n]*slot:/, path)
    assert.doesNotMatch(view, /\stitle=/, path)
    assert.doesNotMatch(view, /toLocaleString|toISOString|formatTime\b|new Date\(/, path)
    assert.doesNotMatch(view, /\bUTC\b/, path)

    const peer = slotText(view, 'peer')
    assert.match(peer, /<cell-text :text="row\.device_id \|\| row\.peer\?\.id \|\| '—'" \/>/, path)
    assert.doesNotMatch(peer, /\btitle=/, path)

    if (admin) {
      const owner = slotText(view, 'owner')
      matches(owner, [
        /class="data-table__cell-inline"/,
        /<el-tag v-if="row\.user_id">\s*<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '—'" \/>\s*<\/el-tag>/,
        /<span v-else class="data-table__cell-meta">—<\/span>/,
      ], path)
      assert.doesNotMatch(owner, /\btitle=/, path)
      assert.match(view, /historyRangeField\(T\)/, path)
      assert.match(view, /key: 'user_id'[\s\S]*?label: u\.username/, path)
    } else {
      assert.match(view, /useRepositories\('my'\)/, path)
      assert.doesNotMatch(view, /historyRangeField|toExport/, path)
    }
  }
})

test('user and login repositories keep displayTime CSV formatting', () => {
  const user = src('views/user/composables/index.ts')
  assert.match(user, /useDisplayTime\(\)/)
  assert.match(user, /created_at: display\.formatDateTime\(row\.created_at, \{ withTimeZone: true, fallback: '-' \}\)/)
  assert.match(user, /updated_at: display\.formatDateTime\(row\.updated_at, \{ withTimeZone: true, fallback: '-' \}\)/)
  const login = src('views/login/log.ts')
  assert.match(login, /useDisplayTime\(\)/)
  assert.match(login, /created_at: display\.formatDateTime\(row\.created_at, \{ withTimeZone: true, fallback: '-' \}\)/)
  assert.doesNotMatch(login, /toLocaleString|toISOString/)
})

test('user and login date columns keep the shared date contract', () => {
  for (const key of ['created_at', 'updated_at']) {
    const type = resolveColumnType({ prop: key })
    assert.equal(type, 'date')
    const props = getColumnProps({ prop: key })
    assert.equal(props.width, 156)
    assert.equal('showOverflowTooltip' in props, false)
  }
})
