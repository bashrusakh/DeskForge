import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { getColumnProps } from '../src/components/ui/dataTableColumns.ts'
import { isTextTruncated, observeTruncation } from '../src/components/ui/textTruncation.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('DisclosureTooltip owns accessible hover, focus, touch, Escape and outside dismissal', () => {
  const tooltip = src('components/ui/DisclosureTooltip.vue')
  assert.match(tooltip, /<el-tooltip[\s\S]*role="tooltip"/)
  assert.match(tooltip, /v-model:visible="visible"/)
  assert.match(tooltip, /:trigger="\['hover', 'focus'\]"/)
  assert.match(tooltip, /:trigger-keys="\[\]"/)
  assert.match(tooltip, /:enterable="true"/)
  assert.match(tooltip, /<button[\s\S]*type="button"[\s\S]*class="disclosure-tooltip__trigger"/)
  assert.match(tooltip, /@click="open"/)
  assert.match(tooltip, /<slot v-if="\$slots\.trigger" name="trigger" :open="open" :close="close"/)
  assert.match(tooltip, /addEventListener\('keydown', onKeydown\)/)
  assert.match(tooltip, /addEventListener\('pointerdown', onPointerDown, true\)/)
  assert.match(tooltip, /event\.key === 'Escape'/)
  assert.doesNotMatch(tooltip, /stopPropagation|preventDefault/)
  assert.match(tooltip, /:aria-label="triggerLabel \|\| undefined"/)
  assert.match(tooltip, /aria-describedby/)
  assert.match(tooltip, /\.disclosure-tooltip__trigger:focus-visible\s*\{[^}]*outline:\s*2px solid var\(--focus-ring-color\)/)
  assert.match(tooltip, /\.disclosure-tooltip__content\s*\{[^}]*max-width:\s*min\(420px, calc\(100vw - 48px\)\)/)
  assert.match(tooltip, /overflow-wrap:\s*anywhere/)
  assert.doesNotMatch(tooltip, /\btitle=/)
})

test('CellText renders a plain span until truncation or a hint needs disclosure', () => {
  const cell = src('components/ui/CellText.vue')
  const truncation = src('components/ui/textTruncation.ts')
  for (const prop of ['text', 'detail', 'hint', 'alwaysHint', 'empty', 'label']) {
    assert.match(cell, new RegExp(`\\b${prop}:\\s*\\{`))
  }
  assert.match(cell, /import DisclosureTooltip from '\.\/DisclosureTooltip\.vue'/)
  assert.match(cell, /observeTruncation\(el, measure\)/)
  assert.match(cell, /const interactive = computed\(\(\) => truncated\.value \|\| Boolean\(detailText\.value\) \|\| props\.alwaysHint\)/)
  assert.match(cell, /<DisclosureTooltip[\s\S]*?v-if="interactive"[\s\S]*?:content="tooltipText"/)
  assert.match(cell, /<span :ref="setTextEl" class="cell-text">/)
  assert.match(cell, /onActivated\(\(\) => \{/)
  assert.match(cell, /onBeforeUnmount\(\(\) => \{/)
  assert.match(cell, /\.cell-text\s*\{([^}]*)\}/)
  const cellCss = cell.match(/\.cell-text\s*\{([^}]*)\}/)[1]
  for (const rule of [
    /min-width:\s*0/,
    /max-width:\s*100%/,
    /overflow:\s*hidden/,
    /text-overflow:\s*ellipsis/,
    /white-space:\s*nowrap/,
    /text-align:\s*inherit/,
  ]) assert.match(cellCss, rule)
  assert.doesNotMatch(cell, /\btitle=/)
  assert.match(truncation, /scrollWidth > element\.clientWidth \+ 1/)
  assert.match(truncation, /typeof ResizeObserver !== 'undefined'/)
  assert.match(truncation, /typeof MutationObserver !== 'undefined'/)
  assert.match(truncation, /attributeFilter: \['lang'\]/)
})

test('CopyableText moves its tooltip to disclosure and keeps copy affordances', () => {
  const copyable = src('components/ui/CopyableText.vue')
  assert.match(copyable, /<DisclosureTooltip/)
  assert.match(copyable, /:content="disclosureText"/)
  assert.doesNotMatch(copyable, /:title=|\btitle="/)
  assert.equal((copyable.match(/<button\b/g) || []).length, 1)
  assert.match(copyable, /class="copyable-text" type="button" @click="copyAndOpen\(\$event, open\)"/)
  assert.match(copyable, /props\.text \|\| '—'/)
  assert.match(copyable, /CopySuccess/)
  assert.match(copyable, /CopyFailed/)
  assert.match(copyable, /padding:\s*5px 6px/)
  assert.match(copyable, /gap:\s*var\(--space-1\)/)
  assert.match(copyable, /min-height:\s*var\(--control-size-small\)/)
})

test('InfoHint keeps its trigger, popper class and accessible contract on the shared disclosure', () => {
  const hint = src('components/ui/InfoHint.vue')
  assert.match(hint, /<DisclosureTooltip[\s\S]*popper-class="info-hint-popper"/)
  assert.match(hint, /:show-after="250"/)
  assert.match(hint, /:hide-after="150"/)
  assert.match(hint, /class="info-hint__trigger" :aria-label="label" @click="open"/)
  assert.match(hint, /<InfoFilled \/>/)
  assert.match(hint, /class="info-hint__content"/)
  assert.match(hint, /width:\s*var\(--control-size-small\)/)
  assert.match(hint, /min-height:\s*var\(--control-size-small\)/)
  assert.match(hint, /:deep\(\.el-icon\)\s*\{\s*font-size:\s*var\(--control-icon-size\)/)
  assert.equal((hint.match(/<button\b/g) || []).length, 1)
  assert.doesNotMatch(hint, /\btitle=/)
})

test('DataTable uses CellText for plain columns without replacing built-ins, slots or wrap cells', () => {
  const table = src('components/ui/DataTable.vue')
  assert.match(table, /import CellText from '\.\/CellText\.vue'/)
  assert.match(table, /import \{[^}]*\bgetColumnProps\b[^}]*\bisBuiltinColumn\b[^}]*\} from '\.\/dataTableColumns\.ts'/)
  assert.match(table, /<template v-if="!isBuiltinColumn\(column\)">/)
  assert.match(table, /<slot[\s\S]*?v-if="column\.slot && \$slots\[column\.slot\]"/)
  assert.match(table, /<cell-text[\s\S]*?v-else-if="!column\.wrap"[\s\S]*?:text="formatDefaultCell\(scope\.row, column\)"/)
  assert.match(table, /const formatDefaultCell = \(row: TableRow, column: TableColumn\)/)
  assert.match(table, /getColumnFormatter\(column\)/)
  assert.match(table, /formatDateTime\(cellValue, \{/)
  assert.match(table, /:row-key="rowKey \|\| undefined"/)
  assert.match(table, /getColumnProps\(column, \{ fixedActions: fixedActions\.value \}\)/)
  assert.equal('showOverflowTooltip' in getColumnProps({ prop: 'email', showOverflowTooltip: true }), false)
  assert.equal('showOverflowTooltip' in getColumnProps({ slot: 'fileInfo', wrap: true, showOverflowTooltip: false }), false)
})

test('text truncation helper shares one ResizeObserver and cleans up', () => {
  const original = globalThis.ResizeObserver
  const created = []
  class FakeResizeObserver {
    constructor(callback) {
      this.callback = callback
      this.targets = new Set()
      this.disconnected = false
      created.push(this)
    }
    observe(el) { this.targets.add(el) }
    unobserve(el) { this.targets.delete(el) }
    disconnect() { this.disconnected = true; this.targets.clear() }
  }
  globalThis.ResizeObserver = FakeResizeObserver
  try {
    assert.equal(isTextTruncated(null), false)
    assert.equal(isTextTruncated({ scrollWidth: 11, clientWidth: 10 }), false)
    assert.equal(isTextTruncated({ scrollWidth: 12, clientWidth: 10 }), true)
    const a = { scrollWidth: 12, clientWidth: 10 }
    const b = { scrollWidth: 12, clientWidth: 10 }
    let calls = 0
    const stopA = observeTruncation(a, () => { calls++ })
    const stopB = observeTruncation(b, () => { calls++ })
    assert.equal(created.length, 1)
    assert.equal(created[0].targets.size, 2)
    created[0].callback([{ target: a }])
    assert.equal(calls, 1)
    stopA()
    stopA()
    assert.equal(created[0].targets.size, 1)
    stopB()
    assert.equal(created[0].disconnected, true)
    const stopC = observeTruncation({}, () => {})
    assert.equal(created.length, 2)
    stopC()
  } finally {
    if (original === undefined) delete globalThis.ResizeObserver
    else globalThis.ResizeObserver = original
  }
})

test('text truncation helper tolerates environments without ResizeObserver', () => {
  const original = globalThis.ResizeObserver
  delete globalThis.ResizeObserver
  try {
    const stop = observeTruncation({}, () => {})
    stop()
  } finally {
    if (original !== undefined) globalThis.ResizeObserver = original
  }
})
