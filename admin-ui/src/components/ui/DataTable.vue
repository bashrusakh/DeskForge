<template>
  <div ref="rootRef" class="data-table">
    <span v-if="loading" class="visually-hidden" role="status">{{ T('TableLoading') }}</span>
    <div class="data-table__scroller" :inert="loading">
      <el-table
          v-bind="tableProps"
          :class="['data-table__table', tableClass, density === 'compact' ? 'data-table__table--compact' : '']"
          :data="error ? [] : data"
          v-loading="loading"
          :aria-busy="loading"
          :row-key="rowKey || undefined"
          :default-sort="defaultSort"
          :size="tableSize"
          @selection-change="$emit('selection-change', $event)"
          @sort-change="handleSortChange"
          @row-click="$emit('row-click', $event)"
          @row-dblclick="$emit('row-dblclick', $event)"
      >
        <el-table-column
            v-if="selectable"
            type="selection"
            align="center"
            :width="selectionWidth"
            :fixed="selectionFixed"
            :reserve-selection="reserveSelection"
        />
        <el-table-column
            v-if="showIndex"
            type="index"
            :label="indexLabel"
            align="center"
            :width="indexWidth"
            :fixed="indexFixed"
        />
        <el-table-column
            v-for="column in columns"
            :key="column.key || column.prop || column.label"
            v-bind="getEffectiveColumnProps(column)"
            :formatter="getColumnFormatter(column)"
        >
          <template #header>
            <span
                class="data-table__header-label"
                :class="{ 'data-table__header-label--resizable': isResizableColumn(column) }"
            >{{ column.label }}</span>
            <el-popover
                v-if="isResizableColumn(column)"
                :ref="resizePopoverRefFor(column)"
                trigger="click"
                placement="bottom"
                :teleported="true"
                :show-arrow="false"
                role="group"
                :aria-label="T('ResizeTableColumn', { column: column.label })"
                popper-class="data-table__resize-popover"
                @before-enter="setResizePopoverVisibility(true, column)"
                @after-leave="setResizePopoverVisibility(false, column)"
            >
              <div
                  class="data-table__resize-controls"
                  :data-resize-controls="columnIdentity(column)"
                  :data-resize-table="tableId"
                  @keydown.esc.stop.prevent="closeResizeControl(column, true)"
              >
                <el-button
                    :aria-label="T('NarrowTableColumn', { column: column.label })"
                    @click="changeColumnWidth(column, -10)"
                >−</el-button>
                <el-button
                    :aria-label="T('WidenTableColumn', { column: column.label })"
                    @click="changeColumnWidth(column, 10)"
                >+</el-button>
                <el-button text @click="resetColumnWidthFor(column)">{{ T('ResetTableColumnWidth') }}</el-button>
              </div>
              <template #reference>
                <button
                    class="data-table__resize"
                    type="button"
                    :aria-label="T('ResizeTableColumn', { column: column.label })"
                    :aria-description="T('ResizeTableColumnHelp')"
                    :data-column-resize="columnIdentity(column)"
                    :data-resize-table="tableId"
                    aria-keyshortcuts="ArrowLeft ArrowRight Home"
                    :aria-expanded="openResizeColumnId === columnIdentity(column)"
                    @click="noteResizeActivation($event)"
                    @keydown.esc.stop.prevent="closeResizeControl(column, true)"
                    @pointerdown="startColumnResize($event, column)"
                    @keydown="resizeColumnWithKeyboard($event, column)"
                >
                  <span aria-hidden="true"></span>
                </button>
              </template>
            </el-popover>
          </template>
          <template #default="scope">
            <template v-if="!isBuiltinColumn(column)">
              <slot
                  v-if="column.slot && $slots[column.slot]"
                  :name="column.slot || 'cell'"
                  v-bind="{
                    row: scope.row,
                    column: scope.column,
                    $index: scope.$index,
                    cellValue: getCell(scope.row, column.prop)
                  }"
              >
                {{ getCell(scope.row, column.prop) }}
              </slot>
              <cell-text
                  v-else-if="!column.wrap"
                  :text="formatDefaultCell(scope.row, column)"
              />
              <span v-else>{{ formatDefaultCell(scope.row, column) }}</span>
            </template>
          </template>
        </el-table-column>

        <template #empty>
          <div class="data-table__empty">
            <div v-if="loading" role="status">{{ T('TableLoading') }}</div>
            <div v-else-if="error" role="alert">
              {{ T('FailedToLoad') }}
              <el-button text @click="$emit('retry', $event)">{{ T('Refresh') }}</el-button>
            </div>
            <slot v-else name="empty">
              <empty-state
                  :title="emptyTitle || T('TableNoRecords')"
                  :description="emptyDescription"
              >
                <template v-if="$slots['empty-actions']" #actions>
                  <slot name="empty-actions"></slot>
                </template>
              </empty-state>
            </slot>
          </div>
        </template>
      </el-table>
    </div>
    <span v-if="resizeStorageFailed" class="data-table__resize-status" role="status" aria-live="polite">
      {{ T('TableColumnWidthNotSaved') }}
    </span>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, onUpdated, provide, ref, useSlots, watch, type PropType } from 'vue'
import EmptyState from './EmptyState.vue'
import CellText from './CellText.vue'
import { T } from '@/utils/i18n'
import { isFocusable, restoreFocusWhenLost } from '@/utils/focus.ts'
import { useAppStore } from '@/store/app'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { formatDateTime } from '@/utils/displayTime.ts'
import { formatCellValue, getColumnProps, isBuiltinColumn, resolveColumnType, type TableColumn } from './dataTableColumns.ts'
import { COLUMN_WIDTHS_STORAGE_KEY, clampColumnWidth, readColumnWidths, resetColumnWidth, resolveColumnWidthIdentity, uniqueColumnWidthIdentities, writeColumnWidth } from './columnWidths.ts'
import { tableActionBusyKey } from './rowActions.ts'

type TableRow = Record<string, unknown>
type TableSort = { prop?: string, order?: 'ascending' | 'descending' }
type ElTableFormatter = (row: TableRow, column: unknown, cellValue: unknown, index: number) => string

const props = defineProps({
  data: {
    type: Array as PropType<TableRow[]>,
    required: true,
  },
  columns: {
    type: Array as PropType<TableColumn[]>,
    required: true,
  },
  loading: {
    type: Boolean,
    default: false,
  },
  error: { type: Boolean, default: false },
  defaultSort: { type: Object as PropType<TableSort>, default: undefined },
  rowKey: {
    type: [String, Function] as PropType<string | ((row: TableRow) => string)>,
    default: '',
  },
  border: {
    type: Boolean,
    default: false,
  },
  stripe: {
    type: Boolean,
    default: false,
  },
  height: {
    type: [String, Number] as PropType<string | number>,
    default: '',
  },
  maxHeight: {
    type: [String, Number] as PropType<string | number>,
    default: '',
  },
  scrollWidth: {
    type: String,
    default: '100%',
  },
  density: {
    type: String,
    default: 'normal',
    validator: (value: string) => ['normal', 'compact'].includes(value),
  },
  selectable: {
    type: Boolean,
    default: false,
  },
  selectionWidth: {
    type: [String, Number] as PropType<string | number>,
    default: 36,
  },
  selectionFixed: {
    type: [Boolean, String] as PropType<boolean | string>,
    default: false,
  },
  reserveSelection: {
    type: Boolean,
    default: false,
  },
  showIndex: {
    type: Boolean,
    default: false,
  },
  indexLabel: {
    type: String,
    default: '#',
  },
  indexWidth: {
    type: [String, Number] as PropType<string | number>,
    default: 60,
  },
  indexFixed: {
    type: [Boolean, String] as PropType<boolean | string>,
    default: false,
  },
  emptyTitle: {
    type: String,
    default: '',
  },
  emptyDescription: {
    type: String,
    default: '',
  },
  tableClass: {
    type: String,
    default: '',
  },
  tableId: {
    type: String,
    default: '',
  },
})

const emit = defineEmits<{
  'selection-change': [selection: TableRow[]]
  'sort-change': [sort: TableSort]
  'row-click': [row: TableRow]
  'row-dblclick': [row: TableRow]
  retry: [event: Event]
}>()

// The dropdown menu may be teleported outside the inert table DOM.
provide(tableActionBusyKey, computed(() => props.loading || props.error))

const appStore = useAppStore()
const display = useDisplayTime()
const slots = useSlots()
const tableSize = computed(() => props.density === 'compact' ? 'small' : 'default')
const fixedActions = computed(() => !appStore.setting.isMobile)
const savedWidths = ref<Record<string, number>>({})
const openResizeColumnId = ref('')
const resizeStorageFailed = ref(false)
const resizePopoverHides = new Map<string, () => void>()

const columnIdentity = (column: TableColumn): string => resolveColumnWidthIdentity(column)

const setResizePopoverRef = (column: TableColumn, instance: unknown): void => {
  const id = columnIdentity(column)
  if (!id) return
  const hide = instance && typeof instance === 'object' ? Reflect.get(instance, 'hide') : undefined
  if (typeof hide === 'function') {
    resizePopoverHides.set(id, () => Reflect.apply(hide, instance, []))
  } else {
    resizePopoverHides.delete(id)
  }
}

const resizePopoverRefFor = (column: TableColumn) =>
  (instance: unknown): void => setResizePopoverRef(column, instance)

const uniqueResizeIdentities = computed(() => uniqueColumnWidthIdentities(props.columns
  .filter(column => !isBuiltinColumn(column) && resolveColumnType(column) !== 'actions')
  .map(columnIdentity)))

const isResizableColumn = (column: TableColumn): boolean =>
  Boolean(props.tableId && uniqueResizeIdentities.value.has(columnIdentity(column)) && !isBuiltinColumn(column) && resolveColumnType(column) !== 'actions')

const getEffectiveColumnProps = (column: TableColumn) => {
  const result = getColumnProps(column, { fixedActions: fixedActions.value })
  const id = columnIdentity(column)
  const width = id ? savedWidths.value[id] : undefined
  if (props.tableId && isResizableColumn(column) && width !== undefined) {
    result.width = clampColumnWidth(width, Number(result.minWidth) || 64)
  }
  return result
}

const readStoredWidths = (): Record<string, number> => {
  if (!props.tableId || typeof window === 'undefined') return {}
  return readColumnWidths(() => window.localStorage.getItem(COLUMN_WIDTHS_STORAGE_KEY))[props.tableId] ?? {}
}

const persistWidth = (column: TableColumn, width: number, tableId = props.tableId, id = columnIdentity(column)): void => {
  const minWidth = Number(getColumnProps(column, { fixedActions: fixedActions.value }).minWidth) || 64
  if (!tableId || !id || typeof window === 'undefined') return
  const saved = writeColumnWidth(
    () => window.localStorage.getItem(COLUMN_WIDTHS_STORAGE_KEY),
    value => window.localStorage.setItem(COLUMN_WIDTHS_STORAGE_KEY, value),
    tableId,
    id,
    width,
    minWidth,
  )
  resizeStorageFailed.value = !saved
}

const clearStoredWidth = (column: TableColumn): boolean => {
  const id = columnIdentity(column)
  if (!props.tableId || !id || typeof window === 'undefined') return false
  return resetColumnWidth(
    () => window.localStorage.getItem(COLUMN_WIDTHS_STORAGE_KEY),
    value => value === null
      ? window.localStorage.removeItem(COLUMN_WIDTHS_STORAGE_KEY)
      : window.localStorage.setItem(COLUMN_WIDTHS_STORAGE_KEY, value),
    props.tableId,
    id,
  )
}

let activeResize: { column: TableColumn; tableId: string; columnId: string; pointerId: number; startX: number; startWidth: number; previousWidth?: number; moved: boolean } | null = null
let suppressResizeClickUntil = 0
let keyboardResizeActivation = false

const columnMinimum = (column: TableColumn): number => {
  const base = getColumnProps(column, { fixedActions: fixedActions.value })
  return Number(base.minWidth) || 64
}

const applyColumnWidth = (column: TableColumn, width: number, id = columnIdentity(column)): void => {
  if (!id) return
  savedWidths.value = { ...savedWidths.value, [id]: clampColumnWidth(width, columnMinimum(column)) }
}

const currentColumnWidth = (column: TableColumn, header?: HTMLElement | null): number => {
  const id = columnIdentity(column)
  const explicit = id ? savedWidths.value[id] : undefined
  const measured = header?.getBoundingClientRect().width
  const configured = Number(getColumnProps(column, { fixedActions: fixedActions.value }).width)
  return explicit ?? (measured && measured > 0 ? measured : configured || columnMinimum(column))
}

const changeColumnWidth = (column: TableColumn, amount: number, current = currentColumnWidth(column)): void => {
  const id = columnIdentity(column)
  if (!id || !isResizableColumn(column)) return
  const width = clampColumnWidth(current + amount, columnMinimum(column))
  applyColumnWidth(column, width)
  persistWidth(column, width)
}

const resetColumnWidthFor = (column: TableColumn): void => {
  const id = columnIdentity(column)
  if (!id || !isResizableColumn(column)) return
  const next = { ...savedWidths.value }
  delete next[id]
  savedWidths.value = next
  resizeStorageFailed.value = !clearStoredWidth(column)
  closeResizeControl(column, true)
}

const noteResizeActivation = (event: MouseEvent): void => {
  event.stopPropagation()
  if (suppressResizeClickUntil > 0) {
    const suppress = performance.now() <= suppressResizeClickUntil
    suppressResizeClickUntil = 0
    if (suppress) {
      keyboardResizeActivation = false
      event.preventDefault()
      event.stopImmediatePropagation()
      return
    }
  }
  keyboardResizeActivation = event.detail === 0
}

const setResizePopoverVisibility = (visible: boolean, column: TableColumn): void => {
  const id = columnIdentity(column)
  if (!visible) {
    if (openResizeColumnId.value === id) openResizeColumnId.value = ''
    keyboardResizeActivation = false
    return
  }
  if (!id || !isResizableColumn(column)) return
  const previousId = openResizeColumnId.value
  if (previousId && previousId !== id) resizePopoverHides.get(previousId)?.()
  const trigger = [...(rootRef.value?.querySelectorAll<HTMLButtonElement>('.data-table__resize') ?? [])]
    .find(button => button.dataset.columnResize === id && button.dataset.resizeTable === props.tableId)
  if (savedWidths.value[id] === undefined) {
    const header = trigger?.closest('th')
    if (header) applyColumnWidth(column, header.getBoundingClientRect().width, id)
  }
  openResizeColumnId.value = id
  if (keyboardResizeActivation) {
    nextTick(() => {
      const controls = [...document.querySelectorAll<HTMLElement>('[data-resize-controls]')]
        .find(item => item.dataset.resizeControls === id && item.dataset.resizeTable === props.tableId)
      controls?.querySelector<HTMLButtonElement>('button')?.focus()
    })
  }
  keyboardResizeActivation = false
}

const closeResizeControl = (column: TableColumn, restoreFocus = false): void => {
  const id = columnIdentity(column)
  resizePopoverHides.get(id)?.()
  if (openResizeColumnId.value === id && !resizePopoverHides.has(id)) openResizeColumnId.value = ''
  if (!restoreFocus) return
  nextTick(() => {
    const trigger = [...(rootRef.value?.querySelectorAll<HTMLButtonElement>('.data-table__resize') ?? [])]
      .find(button => button.dataset.columnResize === id)
    trigger?.focus()
  })
}

const finishColumnResize = (event: PointerEvent): void => {
  const resize = activeResize
  if (!resize || resize.pointerId !== event.pointerId) return
  activeResize = null
  document.removeEventListener('pointermove', moveColumnResize)
  document.removeEventListener('pointerup', finishColumnResize)
  document.removeEventListener('pointercancel', cancelColumnResize)
  suppressResizeClickUntil = resize.moved ? performance.now() + 500 : 0
  if (resize.moved) {
    const width = savedWidths.value[resize.columnId]
    if (width !== undefined) persistWidth(resize.column, width, resize.tableId, resize.columnId)
  }
}

const cancelColumnResize = (event: PointerEvent): void => {
  if (!activeResize || activeResize.pointerId !== event.pointerId) return
  const { column, columnId, previousWidth } = activeResize
  activeResize = null
  document.removeEventListener('pointermove', moveColumnResize)
  document.removeEventListener('pointerup', finishColumnResize)
  document.removeEventListener('pointercancel', cancelColumnResize)
  suppressResizeClickUntil = 0
  if (!columnId) return
  const next = { ...savedWidths.value }
  if (previousWidth === undefined) delete next[columnId]
  else next[columnId] = previousWidth
  savedWidths.value = next
}

const moveColumnResize = (event: PointerEvent): void => {
  if (!activeResize || activeResize.pointerId !== event.pointerId) return
  if (event.clientX !== activeResize.startX) activeResize.moved = true
  applyColumnWidth(activeResize.column, activeResize.startWidth + event.clientX - activeResize.startX, activeResize.columnId)
}

const startColumnResize = (event: PointerEvent, column: TableColumn): void => {
  if (event.button !== 0 || !isResizableColumn(column)) return
  const header = (event.currentTarget as HTMLElement).closest('th')
  if (!header) return
  event.stopPropagation()
  const id = columnIdentity(column)
  const tableId = props.tableId
  if (!tableId || !id) return
  const current = id ? savedWidths.value[id] : undefined
  const startWidth = current ?? header.getBoundingClientRect().width
  if (current === undefined) applyColumnWidth(column, startWidth, id)
  activeResize = {
    column,
    tableId,
    columnId: id,
    pointerId: event.pointerId,
    startX: event.clientX,
    startWidth,
    previousWidth: current,
    moved: false,
  }
  document.addEventListener('pointermove', moveColumnResize)
  document.addEventListener('pointerup', finishColumnResize)
  document.addEventListener('pointercancel', cancelColumnResize)
}

const resizeColumnWithKeyboard = (event: KeyboardEvent, column: TableColumn): void => {
  if (!isResizableColumn(column)) return
  if (event.key === 'Enter' || event.key === ' ') {
    keyboardResizeActivation = true
    return
  }
  const id = columnIdentity(column)
  if (!id) return
  const current = savedWidths.value[id] ?? (event.currentTarget as HTMLElement).closest('th')?.getBoundingClientRect().width
  const step = event.shiftKey ? 50 : 10
  if (event.key === 'Home') {
    event.preventDefault()
    event.stopPropagation()
    resetColumnWidthFor(column)
  } else if (current !== undefined && (event.key === 'ArrowLeft' || event.key === 'ArrowRight')) {
    event.preventDefault()
    event.stopPropagation()
    changeColumnWidth(column, event.key === 'ArrowRight' ? step : -step, current)
  }
}

const dateFormatter = computed<ElTableFormatter>(() => {
  const locale = display.locale.value
  const timeZone = display.timeZone.value
  return (_row, _column, cellValue) => formatDateTime(cellValue, {
    locale, timeZone, fallback: '—',
  })
})

const hasRenderedSlot = (column: TableColumn): boolean => Boolean(column.slot && slots[column.slot])

// Date columns without a custom cell slot format through the shared display
// preference; callers keep their own formatter and slots keep preformatted cells.
const getColumnFormatter = (column: TableColumn): ElTableFormatter | undefined => {
  if (typeof column.formatter === 'function') return column.formatter as ElTableFormatter
  if (resolveColumnType(column) !== 'date' || hasRenderedSlot(column)) return undefined
  return dateFormatter.value
}

const tableProps = computed(() => ({
  border: props.border,
  stripe: props.stripe,
  height: props.height || undefined,
  maxHeight: props.maxHeight || undefined,
}))

const getCell = (row: unknown, prop?: string): string | number => {
  if (!prop) {
    return ''
  }

  const value = String(prop)
      .split('.')
      .reduce<unknown>((current, key) =>
        current === null || current === undefined ? undefined : Reflect.get(Object(current), key), row)
  return formatCellValue(value)
}

const formatDefaultCell = (row: TableRow, column: TableColumn): string | number => {
  const value = getCell(row, column.prop)
  const formatter = getColumnFormatter(column)
  if (formatter) return formatter(row, null, value, 0)
  return value
}

const rootRef = ref<HTMLElement | null>(null)
let pendingSortFocus: { trigger: HTMLElement; header: HTMLElement } | null = null
let bodyScrollWrap: HTMLElement | null = null
let tableObserver: MutationObserver | null = null

const findSortableHeader = (target: HTMLElement | null): { trigger: HTMLElement; header: HTMLElement } | null => {
  const root = rootRef.value
  if (!root || !target || target === document.body || !root.contains(target)) return null
  const header = target.closest<HTMLElement>('th.is-sortable')
  if (!header || !header.closest('.el-table__header-wrapper')) return null
  const trigger = target.closest<HTMLElement>('.caret-wrapper') ?? header.querySelector<HTMLElement>('.caret-wrapper')
  return trigger ? { trigger, header } : null
}

const normalizeAriaSort = (): void => {
  const root = rootRef.value
  if (!root) return
  for (const header of root.querySelectorAll<HTMLElement>('.el-table__header-wrapper th.is-sortable')) {
    const sort = header.getAttribute('aria-sort')
    if (sort !== null && sort !== 'ascending' && sort !== 'descending') header.removeAttribute('aria-sort')
  }
}

const restoreSortFocus = (): void => {
  const pending = pendingSortFocus
  pendingSortFocus = null
  if (!pending) return
  const root = rootRef.value
  if (!root || !root.contains(pending.header) || !pending.header.isConnected) return
  const trigger = pending.trigger.isConnected
    ? pending.trigger
    : pending.header.querySelector<HTMLElement>('.caret-wrapper')
  if (!trigger || !trigger.isConnected || trigger.closest('th.is-sortable') !== pending.header) return
  if (!isFocusable(trigger)) return
  restoreFocusWhenLost(pending.header, [trigger])
}

const handleSortChange = (sort: TableSort): void => {
  pendingSortFocus = findSortableHeader(document.activeElement as HTMLElement | null)
  emit('sort-change', sort)
  nextTick(() => {
    normalizeAriaSort()
    if (!props.loading) restoreSortFocus()
  })
}

const handleBodyScroll = (event: Event): void => {
  const root = rootRef.value
  const wrap = event.currentTarget instanceof HTMLElement ? event.currentTarget : null
  if (!root || !wrap) return
  const header = root.querySelector<HTMLElement>('.el-table__header-wrapper')
  if (header) header.scrollLeft = wrap.scrollLeft
}

const unbindBodyScroll = (): void => {
  bodyScrollWrap?.removeEventListener('scroll', handleBodyScroll)
  bodyScrollWrap = null
}

// Element Plus can replace or remount its internal scroll wrappers; bind to the
// current inner wrapper and remove the previous listener before rebinding.
const bindBodyScroll = (): void => {
  const wrap = rootRef.value?.querySelector<HTMLElement>('.el-table__body-wrapper .el-scrollbar__wrap') ?? null
  if (wrap === bodyScrollWrap) return
  unbindBodyScroll()
  bodyScrollWrap = wrap
  bodyScrollWrap?.addEventListener('scroll', handleBodyScroll, { passive: true })
}

const observeTable = (): void => {
  const root = rootRef.value
  if (!root || tableObserver || typeof MutationObserver === 'undefined') return
  tableObserver = new MutationObserver(() => {
    bindBodyScroll()
    normalizeAriaSort()
  })
  tableObserver.observe(root, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ['aria-sort'],
  })
}

watch(() => props.loading, (loading) => {
  if (loading || !pendingSortFocus) return
  nextTick(() => {
    normalizeAriaSort()
    restoreSortFocus()
  })
})

onMounted(() => {
  savedWidths.value = readStoredWidths()
  bindBodyScroll()
  normalizeAriaSort()
  observeTable()
  nextTick(() => {
    bindBodyScroll()
    normalizeAriaSort()
  })
})

watch(() => props.tableId, () => {
  for (const hide of resizePopoverHides.values()) hide()
  document.removeEventListener('pointermove', moveColumnResize)
  document.removeEventListener('pointerup', finishColumnResize)
  document.removeEventListener('pointercancel', cancelColumnResize)
  activeResize = null
  suppressResizeClickUntil = 0
  openResizeColumnId.value = ''
  savedWidths.value = readStoredWidths()
})

onUpdated(() => {
  bindBodyScroll()
  normalizeAriaSort()
})

onBeforeUnmount(() => {
  document.removeEventListener('pointermove', moveColumnResize)
  document.removeEventListener('pointerup', finishColumnResize)
  document.removeEventListener('pointercancel', cancelColumnResize)
  activeResize = null
  tableObserver?.disconnect()
  tableObserver = null
  unbindBodyScroll()
  pendingSortFocus = null
})
</script>

<style scoped lang="scss">
.data-table {
  width: 100%;
  min-width: 0;
}

.data-table__scroller {
  width: v-bind(scrollWidth);
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
}

.data-table__table {
  width: 100%;
}

.data-table__empty {
  width: 100%;
  padding: 24px;
  min-height: 268px;
  display: flex;
  flex-direction: column;
  justify-content: center;
}

:deep(.data-table__empty .empty-state) {
  min-height: 220px;
}

:deep(.data-table__table .el-table__cell) {
  font-size: 13px;
}

:deep(.data-table__table th.el-table__cell) {
  padding: 8px 0;
  font-size: 12px;
  vertical-align: middle;
}

:deep(.data-table__table .el-table__body td.el-table__cell) {
  height: var(--table-row-height, 44px);
  padding: 0;
  vertical-align: middle;
}

:deep(.data-table__table.data-table__table--compact .el-table__body td.el-table__cell) {
  height: calc(var(--table-row-height, 44px) - 8px);
}

:deep(.data-table__table th.el-table__cell > .cell),
:deep(.data-table__table .el-table__body td.el-table__cell > .cell) {
  padding: 0 12px;
  text-align: inherit;
}

:deep(.data-table__table th.el-table__cell.el-table-column--selection > .cell),
:deep(.data-table__table .el-table__body td.el-table__cell.el-table-column--selection > .cell) {
  padding: 0 8px;
}

:deep(.data-table__table th.el-table__cell > .cell) {
  position: relative;
  display: block;
  max-height: 32px;
  overflow: hidden;
  line-height: 16px;
  text-overflow: clip;
  white-space: normal;
  overflow-wrap: normal;
  word-break: normal;
}

:deep(.data-table__resize) {
  position: absolute;
  z-index: 1;
  inset-block: 0;
  inset-inline-end: 0;
  width: 24px;
  min-height: 24px;
  padding: 0;
  border: 0;
  background: transparent;
  cursor: col-resize;
  touch-action: none;
}

:deep(.data-table__header-label--resizable) {
  padding-inline-end: 24px;
}

:deep(.data-table__table th.el-table__cell > .cell:has(.data-table__resize)) {
  min-height: 24px;
}

.data-table__resize-status {
  display: block;
  padding: 4px 12px;
  color: var(--color-danger);
  font-size: var(--font-size-secondary);
}

:deep(.data-table__resize > span) {
  position: absolute;
  inset-block: 4px;
  inset-inline-start: 11px;
  width: 2px;
  border-radius: 1px;
  background: var(--color-muted);
}

:deep(.data-table__resize:hover > span),
:deep(.data-table__resize:focus-visible > span),
:deep(.data-table__resize[aria-expanded='true'] > span) {
  background: var(--color-primary);
}

:deep(.data-table__resize:focus-visible) {
  outline: 2px solid var(--color-primary);
  outline-offset: -2px;
}

:deep(.data-table__table th.el-table__cell.is-sortable > .cell) {
  display: flex;
  align-items: center;
  min-width: 0;
}

:deep(.data-table__table th.el-table__cell.is-sortable > .cell .data-table__header-label) {
  display: -webkit-box;
  flex: 0 1 auto;
  min-width: 0;
  max-height: 32px;
  overflow: hidden;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
  line-height: 16px;
  text-overflow: ellipsis;
  white-space: normal;
  overflow-wrap: normal;
  word-break: normal;
}

:deep(.data-table__table th.el-table__cell.is-sortable > .cell .data-table__header-label--resizable) {
  padding-inline-end: 0;
}

:deep(.data-table__table th.el-table__cell.is-sortable > .cell:has(.data-table__resize) .caret-wrapper) {
  height: 24px;
  margin-inline-end: 24px;
}

/* Keep Element Plus's two sort arrows centered inside the expanded hit target. */
:deep(.data-table__table th.el-table__cell.is-sortable > .cell:has(.data-table__resize) .caret-wrapper .sort-caret.ascending) {
  top: 0;
}

:deep(.data-table__table th.el-table__cell.is-sortable > .cell:has(.data-table__resize) .caret-wrapper .sort-caret.descending) {
  bottom: 2px;
}

:deep(.data-table__table th.el-table__cell.is-sortable.is-left > .cell) {
  justify-content: flex-start;
}

:deep(.data-table__table th.el-table__cell.is-sortable.is-center > .cell) {
  justify-content: center;
}

:deep(.data-table__table th.el-table__cell.is-sortable.is-right > .cell) {
  justify-content: flex-end;
}

:deep(.data-table__table th.el-table__cell.is-sortable > .cell .caret-wrapper) {
  flex: 0 0 auto;
  margin-inline-start: -2px;
}

:deep(.data-table__table .el-table__body td.el-table__cell > .cell) {
  line-height: 20px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  overflow-wrap: normal;
  word-break: normal;
}

:deep(.data-table__table .el-table__body td.data-table__cell--wrap > .cell),
:deep(.data-table__table .el-table__body td.data-table__cell--wrap > .cell.el-tooltip) {
  overflow: hidden;
  text-overflow: clip;
  white-space: normal;
  overflow-wrap: normal;
  word-break: normal;
}

:deep(.data-table__table th.el-table__cell .caret-wrapper) {
  vertical-align: middle;
}

:deep(.data-table__table .el-table__body td.el-table__cell .el-tag),
:deep(.data-table__table .el-table__body td.el-table__cell .el-button) {
  vertical-align: middle;
}

:deep(.data-table__table .el-tag) {
  height: var(--table-tag-height, 20px);
  padding: 0 var(--table-tag-padding-x, 6px);
  max-width: 100%;
  min-width: 0;
}

:deep(.data-table__table .el-tag__content) {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

:deep(.data-table__table .data-table__cell-stack) {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--table-cell-gap, 4px);
  min-width: 0;
  max-width: 100%;
}

:deep(.data-table__table .data-table__cell-inline) {
  display: flex;
  flex-direction: row;
  align-items: center;
  gap: var(--table-cell-gap, 4px);
  min-width: 0;
  max-width: 100%;
  white-space: nowrap;
}

:deep(.data-table__table .data-table__cell-inline > *) {
  min-width: 0;
}

:deep(.data-table__table .data-table__cell-meta) {
  min-width: 0;
  max-width: 100%;
  overflow: hidden;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  text-overflow: ellipsis;
  white-space: nowrap;
}

:deep(.data-table__table .data-table__cell-tags) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--table-cell-gap, 4px);
  min-width: 0;
  max-width: 100%;
}

:deep(.data-table__table .copyable-text) {
  padding-inline: 4px;
  min-height: var(--table-control-height, 24px);
}

:deep(.data-table__table .el-table__body td.data-table__cell--actions > .cell .row-actions > .el-button:last-child) {
  margin-inline-end: -2px;
}

:deep(.data-table__table .el-table__body td.data-table__cell--actions > .cell .row-actions > .el-dropdown:last-child) {
  margin-inline-end: -4px;
}

:deep(.data-table__table.el-table--scrollable-x .el-table-fixed-column--right),
:deep(.data-table__table.el-table--scrollable-x .el-table__fixed-right-patch) {
  position: static !important;
}

:deep(.data-table__table.el-table--scrollable-x .el-table-fixed-column--right.is-first-column::before),
:deep(.data-table__table.el-table--scrollable-x .el-table-fixed-column--right.is-last-column::before) {
  content: none !important;
  box-shadow: none !important;
}

:deep(.data-table__table.el-table--scrollable-x .el-table__fixed-right-patch) {
  display: none !important;
}

:deep(.data-table__table.el-table--scrollable-x .el-table__body-wrapper .el-scrollbar__bar.is-horizontal) {
  display: block !important;
  --el-scrollbar-opacity: 0.65;
  --el-scrollbar-hover-opacity: 0.85;
  --el-scrollbar-bg-color: var(--color-muted);
  --el-scrollbar-hover-bg-color: var(--color-muted);
}

:deep(.table-actions .el-button) {
  margin: 4px;
}
</style>
