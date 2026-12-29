import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'
import { formatCellValue, getColumnProps, resolveColumnType } from '../src/components/ui/dataTableColumns.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const vueFiles = dir => readdirSync(dir).flatMap(name => {
  const path = join(dir, name)
  if (statSync(path).isDirectory()) return vueFiles(path)
  return path.endsWith('.vue') ? [path] : []
})

test('column types own left/right alignment and matching header alignment', () => {
  for (const [column, type, align] of [
    [{ prop: 'username' }, 'text', 'left'],
    [{ label: 'Status', slot: 'status' }, 'status', 'left'],
    [{ prop: 'owner', slot: 'owner' }, 'text', 'left'],
    [{ prop: 'created_at' }, 'date', 'left'],
    [{ prop: 'last_online_time', slot: 'lastOnlineTime' }, 'date', 'left'],
    [{ prop: 'memory' }, 'size', 'right'],
    [{ prop: 'num' }, 'number', 'right'],
    [{ label: 'Actions', slot: 'rowActions' }, 'actions', 'right'],
    [{ label: 'Actions', type: 'actions', slot: 'actions' }, 'actions', 'right'],
    [{ prop: 'username', type: 'text', align: 'center' }, 'text', 'left']
  ]) {
    assert.equal(resolveColumnType(column), type)
    const props = getColumnProps(column)
    assert.equal(props.align, align)
    assert.equal(props.headerAlign, align)
    assert.equal('type' in props, false)
    assert.ok(String(props.className).split(' ').includes(`data-table__cell--${type}`))
  }
  const rightSortable = getColumnProps({ prop: 'total', type: 'number', sortable: 'custom' })
  assert.equal(rightSortable.align, 'right')
  assert.equal(rightSortable.headerAlign, 'right')
  assert.equal(rightSortable.sortable, 'custom')
})

test('column sizing enforces content minimums and defaults without dropping wider calls', () => {
  const check = (column, assertProps) => assertProps(getColumnProps(column))
  check({ prop: 'id' }, p => assert.ok(p.width >= 90 && p.width <= 100))
  check({ prop: 'username' }, p => assert.ok(p.minWidth >= 150 && p.minWidth <= 160))
  check({ prop: 'email' }, p => assert.equal(p.minWidth, 220))
  check({ prop: 'hostname' }, p => assert.ok(p.minWidth >= 106 && p.minWidth <= 120))
  check({ prop: 'os' }, p => assert.equal(p.minWidth, 70))
  check({ prop: 'uuid' }, p => assert.equal(p.minWidth, 220))
  check({ prop: 'cpu' }, p => assert.equal(p.minWidth, 180))
  check({ prop: 'created_at' }, p => assert.equal(p.width, 156))
  check({ prop: 'status', slot: 'status' }, p => assert.equal(p.width, 110))
  check({ type: 'selection' }, p => assert.equal(p.width, 36))
  check({ type: 'index' }, p => assert.equal(p.width, 80))
  check({ slot: 'rowActions' }, p => {
    assert.equal(p.width, 156)
    assert.equal(p.fixed, 'right')
  })
  check({ slot: 'rowActions', fixed: false }, p => assert.equal(p.fixed, false))
  assert.equal(getColumnProps({ slot: 'rowActions' }, { fixedActions: false }).fixed, undefined)
  assert.equal(getColumnProps({ slot: 'rowActions', fixed: 'left' }, { fixedActions: true }).fixed, 'left')
  assert.equal(getColumnProps({ slot: 'rowActions', fixed: false }, { fixedActions: false }).fixed, false)
  check({ prop: 'remark' }, p => assert.ok(p.minWidth >= 140 && p.minWidth <= 160))
  check({ prop: 'hostname', width: 80 }, p => {
    assert.equal(p.width, undefined)
    assert.ok(p.minWidth >= 106 && p.minWidth <= 120)
  })
  check({ prop: 'uuid', minWidth: 100 }, p => assert.ok(p.minWidth >= 220))
  check({ prop: 'hostname', width: 260 }, p => assert.equal(p.width, 260))
  check({ prop: 'index', width: 80, preserveWidth: true }, p => {
    assert.equal(p.width, 80)
    assert.equal(p.minWidth, undefined)
    assert.equal('preserveWidth' in p, false)
  })
  check({ prop: 'result', width: 110, preserveWidth: true }, p => {
    assert.equal(p.width, 110)
    assert.equal(p.minWidth, undefined)
  })
  check({ prop: 'index', width: 80 }, p => {
    assert.equal(p.width, undefined)
    assert.equal(p.minWidth, 150)
  })
  check({ prop: 'index', preserveWidth: true }, p => assert.equal(p.minWidth, 150))
  check({ prop: 'email', showOverflowTooltip: false }, p => {
    assert.equal('showOverflowTooltip' in p, false)
    assert.match(p.className, /data-table__cell--text/)
  })
  check({ slot: 'fileInfo', wrap: true, showOverflowTooltip: false }, p => {
    assert.ok(String(p.className).split(' ').includes('data-table__cell--text'))
    assert.ok(String(p.className).split(' ').includes('data-table__cell--wrap'))
    assert.equal('showOverflowTooltip' in p, false)
    assert.ok(p.minWidth >= 140)
  })
  const custom = getColumnProps({ prop: 'x', wrap: true, className: 'custom-class' })
  assert.deepEqual(custom.className.split(' ').sort(), ['custom-class', 'data-table__cell--text', 'data-table__cell--wrap'].sort())
  for (const column of [{ label: 'Custom', slot: 'custom' }, { prop: 'x' }, { prop: 'created_at' }, { slot: 'rowActions' }]) {
    const props = getColumnProps(column)
    assert.ok(props.width !== undefined || props.minWidth !== undefined)
  }
  for (const column of [
    { prop: 'uuid' }, { slot: 'owner' }, { prop: 'created_at' }, { slot: 'status' },
    { prop: 'memory' }, { prop: 'num' }, { slot: 'rowActions' },
  ]) {
    assert.equal('showOverflowTooltip' in getColumnProps(column), false, JSON.stringify(column))
  }
  const memory = getColumnProps({ prop: 'memory' })
  assert.equal(resolveColumnType({ prop: 'memory' }), 'size')
  assert.equal(memory.align, 'right')
  assert.equal('showOverflowTooltip' in memory, false)
  assert.equal('showOverflowTooltip' in getColumnProps({ prop: 'memory', showOverflowTooltip: false }), false)
  assert.equal('showOverflowTooltip' in getColumnProps({ prop: 'num' }), false)
})

test('audit history and token expiry columns reserve room for full localized timestamps', () => {
  const auditConn = src('views/audit/connList.vue')
  assert.match(auditConn, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(auditConn, /prop: 'close_time'[^\n]*type: 'date'[^\n]*minWidth: 190/)
  const auditFile = src('views/audit/fileList.vue')
  assert.match(auditFile, /prop: 'created_at'[^\n]*type: 'date'[^\n]*minWidth: 330/)
  assert.match(auditFile, /type: 'index'[^\n]*width: 120/)
  const token = src('views/user/token.vue')
  assert.match(token, /prop: 'expired_at'[^\n]*minWidth: 200/)
})

test('table styles enforce cell density, composite helpers, headers and scroll policy', () => {
  const table = src('components/ui/DataTable.vue')
  const style = src('styles/style.scss')
  const presence = src('components/ui/PeerPresence.vue')
  const rowActions = src('components/ui/RowActions.vue')
  const rowActionsCss = rowActions.slice(rowActions.indexOf('<style'), rowActions.indexOf('</style>'))
  const cssBlock = selector => {
    const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
    const match = table.match(new RegExp(`${escaped}\\s*\\{([^}]*)\\}`))
    assert.ok(match, `missing CSS block for ${selector}`)
    return match[1]
  }

  assert.match(table, /getColumnProps\(column, \{ fixedActions: fixedActions\.value \}\)/)
  assert.match(table, /padding:\s*0 12px/)
  assert.match(table, /el-table-column--selection > \.cell/)
  assert.match(table, /padding:\s*0 8px/)
  assert.match(table, /selectionWidth:[\s\S]*?default:\s*36/)
  assert.match(table, /text-align:\s*inherit/)
  assert.match(table, /white-space:\s*nowrap/)
  assert.match(table, /text-overflow:\s*ellipsis/)
  assert.match(table, /overflow-wrap:\s*normal/)
  assert.match(table, /word-break:\s*normal/)
  assert.match(table, /data-table__cell--wrap/)
  assert.match(table, /max-height:\s*32px/)
  assert.match(table, /height:\s*var\(--table-row-height/)
  assert.match(table, /white-space:\s*normal/)
  for (const [token, value] of [
    ['--table-row-height', '44px'],
    ['--table-cell-inset', '12px'],
    ['--table-cell-gap', '4px'],
    ['--table-tag-height', '20px'],
    ['--table-tag-padding-x', '6px'],
    ['--table-control-height', '24px'],
  ]) {
    assert.match(style, new RegExp(`${token}:\\s*${value}\\s*;`))
  }
  for (const text of [table, style]) {
    assert.doesNotMatch(text, /word-break:\s*break-all/)
    assert.doesNotMatch(text, /overflow-wrap:\s*anywhere/)
  }
  assert.match(style, /\.row-actions-menu \.row-actions__item--danger/)

  const baseHeader = cssBlock(':deep(.data-table__table th.el-table__cell > .cell)')
  assert.match(baseHeader, /display:\s*block/)
  assert.match(baseHeader, /max-height:\s*32px/)
  assert.match(baseHeader, /overflow:\s*hidden/)
  assert.match(baseHeader, /line-height:\s*16px/)
  assert.match(baseHeader, /text-overflow:\s*clip/)
  assert.match(baseHeader, /white-space:\s*normal/)
  assert.match(baseHeader, /overflow-wrap:\s*normal/)
  assert.match(baseHeader, /word-break:\s*normal/)
  const sortableHeader = cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable > .cell)')
  assert.match(sortableHeader, /display:\s*flex/)
  assert.match(sortableHeader, /align-items:\s*center/)
  assert.match(sortableHeader, /min-width:\s*0/)
  const headerLabel = cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable > .cell .data-table__header-label)')
  assert.match(headerLabel, /display:\s*-webkit-box/)
  assert.match(headerLabel, /flex:\s*0 1 auto/)
  assert.match(headerLabel, /min-width:\s*0/)
  assert.match(headerLabel, /-webkit-box-orient:\s*vertical/)
  assert.match(headerLabel, /-webkit-line-clamp:\s*2/)
  assert.match(headerLabel, /overflow:\s*hidden/)
  assert.match(headerLabel, /line-height:\s*16px/)
  assert.match(headerLabel, /text-overflow:\s*ellipsis/)
  assert.match(headerLabel, /white-space:\s*normal/)
  assert.match(headerLabel, /overflow-wrap:\s*normal/)
  assert.match(headerLabel, /word-break:\s*normal/)
  const sortCaret = cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable > .cell .caret-wrapper)')
  assert.match(sortCaret, /flex:\s*0 0 auto/)
  assert.match(sortCaret, /margin-inline-start:\s*-2px/)
  assert.match(cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable.is-left > .cell)'), /justify-content:\s*flex-start/)
  assert.match(cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable.is-center > .cell)'), /justify-content:\s*center/)
  assert.match(cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable.is-right > .cell)'), /justify-content:\s*flex-end/)
  assert.match(table, /<template #header>[\s\S]*?class="data-table__header-label"[\s\S]*?<el-popover[\s\S]*?class="data-table__resize"[\s\S]*?<\/button>[\s\S]*?<\/template>/)
  assert.match(table, /:aria-description="T\('ResizeTableColumnHelp'\)"/)
  assert.doesNotMatch(table, /aria-describedby/)
  assert.match(table, /@click="noteResizeActivation\(\$event\)"/)
  assert.match(table, /trigger="click"/)
  assert.match(table, /@before-enter="setResizePopoverVisibility\(true, column\)"/)
  assert.match(table, /@after-leave="setResizePopoverVisibility\(false, column\)"/)
  assert.doesNotMatch(table, /:visible="openResizeColumnId/)
  assert.match(table, /inset-inline-end:\s*0/)
  assert.match(table, /width:\s*24px/)
  assert.match(table, /data-table__resize\)[^{]*\{[^}]*min-height:\s*24px/)
  const resizeTrack = cssBlock(':deep(.data-table__table th.el-table__cell > .cell:has(.data-table__resize))')
  assert.match(resizeTrack, /min-height:\s*24px/)
  assert.doesNotMatch(resizeTrack, /padding-inline-end:/)
  assert.match(cssBlock(':deep(.data-table__header-label--resizable)'), /padding-inline-end:\s*24px/)
  assert.match(cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable > .cell .data-table__header-label--resizable)'), /padding-inline-end:\s*0/)
  assert.match(cssBlock(':deep(.data-table__table th.el-table__cell.is-sortable > .cell:has(.data-table__resize) .caret-wrapper)'), /margin-inline-end:\s*24px/)
  assert.match(cssBlock(':deep(.data-table__resize > span)'), /background:\s*var\(--color-muted\)/)
  assert.match(table, /@sort-change="handleSortChange"/)

  const tagRule = cssBlock(':deep(.data-table__table .el-tag)')
  assert.match(tagRule, /height:\s*var\(--table-tag-height/)
  assert.match(tagRule, /padding:\s*0 var\(--table-tag-padding-x/)
  assert.match(tagRule, /max-width:\s*100%/)
  assert.match(tagRule, /min-width:\s*0/)
  assert.doesNotMatch(tagRule, /color:|background|border/)
  const tagContent = cssBlock(':deep(.data-table__table .el-tag__content)')
  assert.match(tagContent, /min-width:\s*0/)
  assert.match(tagContent, /overflow:\s*hidden/)
  assert.match(tagContent, /text-overflow:\s*ellipsis/)
  assert.match(tagContent, /white-space:\s*nowrap/)

  const stack = cssBlock(':deep(.data-table__table .data-table__cell-stack)')
  assert.match(stack, /display:\s*flex/)
  assert.match(stack, /flex-direction:\s*column/)
  assert.match(stack, /align-items:\s*flex-start/)
  assert.match(stack, /gap:\s*var\(--table-cell-gap/)
  assert.match(stack, /min-width:\s*0/)
  assert.match(stack, /max-width:\s*100%/)
  const inline = cssBlock(':deep(.data-table__table .data-table__cell-inline)')
  assert.match(inline, /display:\s*flex/)
  assert.match(inline, /flex-direction:\s*row/)
  assert.match(inline, /align-items:\s*center/)
  assert.match(inline, /gap:\s*var\(--table-cell-gap/)
  assert.match(inline, /min-width:\s*0/)
  assert.match(inline, /max-width:\s*100%/)
  assert.match(inline, /white-space:\s*nowrap/)
  assert.match(cssBlock(':deep(.data-table__table .data-table__cell-inline > *)'), /min-width:\s*0/)
  const meta = cssBlock(':deep(.data-table__table .data-table__cell-meta)')
  assert.match(meta, /color:\s*var\(--color-muted\)/)
  assert.match(meta, /font-size:\s*var\(--font-size-secondary\)/)
  assert.match(meta, /white-space:\s*nowrap/)
  const tags = cssBlock(':deep(.data-table__table .data-table__cell-tags)')
  assert.match(tags, /display:\s*flex/)
  assert.match(tags, /flex-wrap:\s*wrap/)
  assert.match(tags, /gap:\s*var\(--table-cell-gap/)
  assert.match(tags, /min-width:\s*0/)
  assert.match(tags, /max-width:\s*100%/)

  const copyable = cssBlock(':deep(.data-table__table .copyable-text)')
  assert.match(copyable, /padding-inline:\s*4px/)
  assert.match(copyable, /min-height:\s*var\(--table-control-height/)

  assert.match(cssBlock(':deep(.data-table__table .el-table__body td.data-table__cell--actions > .cell .row-actions > .el-button:last-child)'), /margin-inline-end:\s*-2px/)
  assert.match(cssBlock(':deep(.data-table__table .el-table__body td.data-table__cell--actions > .cell .row-actions > .el-dropdown:last-child)'), /margin-inline-end:\s*-4px/)
  assert.match(rowActionsCss, /min-width:\s*var\(--control-size-small\)/)
  assert.match(rowActionsCss, /min-height:\s*var\(--control-size-small\)/)

  assert.match(table, /\.el-table--scrollable-x \.el-table-fixed-column--right\)[^{]*\{[^}]*position:\s*static !important/)
  assert.match(table, /\.el-table--scrollable-x \.el-table-fixed-column--right\.is-first-column::before\)[^{]*\{[^}]*content:\s*none !important/)
  assert.match(table, /\.el-table--scrollable-x \.el-table__fixed-right-patch\)\s*\{[^}]*display:\s*none !important/)
  const horizontalScrollbar = cssBlock(':deep(.data-table__table.el-table--scrollable-x .el-table__body-wrapper .el-scrollbar__bar.is-horizontal)')
  assert.match(horizontalScrollbar, /display:\s*block !important/)

  const props = table.slice(table.indexOf('defineProps('), table.indexOf('defineEmits'))
  assert.doesNotMatch(props, /\bsize:\s*\{/)
  assert.match(table, /density:\s*\{[\s\S]*?validator:\s*\(value:\s*string\)\s*=>\s*\['normal', 'compact'\]\.includes\(value\)/)
  assert.match(table, /const tableSize = computed\(\(\) => props\.density === 'compact' \? 'small' : 'default'\)/)
  assert.match(table, /:size="tableSize"/)
  assert.match(table, /data-table__table--compact/)
  assert.match(table, /height:\s*calc\(var\(--table-row-height, 44px\) - 8px\)/)

  assert.match(presence, /gap:\s*var\(--space-1\)/)
  assert.doesNotMatch(presence, /gap:\s*6px/)
})

test('DataTable normalizes non-scalar cell values before CellText without changing display', () => {
  const table = src('components/ui/DataTable.vue')
  const cell = src('components/ui/CellText.vue')
  assert.match(table, /import \{[^}]*\bformatCellValue\b[^}]*\} from '\.\/dataTableColumns\.ts'/)
  assert.match(table, /return formatCellValue\(value\)/)
  assert.match(cell, /const textOf = \(value: unknown\): string => value === null \|\| value === undefined \? '' : String\(value\)/)
  assert.equal(formatCellValue(['one', 'two']), 'one,two')
  assert.equal(formatCellValue([]), '')
  assert.equal(formatCellValue({ id: 1 }), '[object Object]')
  assert.equal(formatCellValue(0), 0)
  assert.equal(formatCellValue(false), 'false')
  assert.equal(formatCellValue(null), '')
  assert.equal(formatCellValue(undefined), '')
})

test('views no longer pass manual column align values', () => {
  const files = vueFiles(fileURLToPath(new URL('../src/views', import.meta.url)))
  for (const file of files) {
    const text = readFileSync(file, 'utf8')
    assert.doesNotMatch(text, /\balign:\s*['"](?:left|center|right)['"]/, file)
  }
})

test('DataTable wires sort focus restoration, header scroll sync and aria-sort normalization', () => {
  const table = src('components/ui/DataTable.vue')
  assert.match(table, /@sort-change="handleSortChange"/)
  assert.match(table, /pendingSortFocus = findSortableHeader\(document\.activeElement as HTMLElement \| null\)/)
  assert.match(table, /restoreFocusWhenLost\(pending\.header, \[trigger\]\)/)
  assert.match(table, /addEventListener\('scroll', handleBodyScroll, \{ passive: true \}\)/)
  assert.match(table, /removeEventListener\('scroll', handleBodyScroll\)/)
  assert.match(table, /normalizeAriaSort = \(\): void => \{[\s\S]*?sort !== null && sort !== 'ascending' && sort !== 'descending'\) header\.removeAttribute\('aria-sort'\)/)
  assert.match(table, /new MutationObserver\(\(\) => \{[\s\S]*?bindBodyScroll\(\)[\s\S]*?normalizeAriaSort\(\)[\s\S]*?tableObserver\?\.disconnect\(\)[\s\S]*?unbindBodyScroll\(\)/)
})
