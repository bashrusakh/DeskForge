<template>
  <div class="data-table">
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
          @sort-change="$emit('sort-change', $event)"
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
            v-bind="getColumnProps(column, { fixedActions })"
            :formatter="getColumnFormatter(column)"
        >
          <template v-if="column.slot && $slots[column.slot]" #default="scope">
            <slot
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
  </div>
</template>

<script setup lang="ts">
import { computed, provide, useSlots, type PropType } from 'vue'
import EmptyState from './EmptyState.vue'
import { T } from '@/utils/i18n'
import { useAppStore } from '@/store/app'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { formatDateTime } from '@/utils/displayTime.ts'
import { getColumnProps, resolveColumnType, type TableColumn } from './dataTableColumns.ts'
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
})

defineEmits<{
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

const getCell = (row: unknown, prop?: string): unknown => {
  if (!prop) {
    return ''
  }

  const value = String(prop)
      .split('.')
      .reduce<unknown>((current, key) =>
        current === null || current === undefined ? undefined : Reflect.get(Object(current), key), row)
  return value ?? ''
}
</script>

<style scoped lang="scss">
.data-table {
  width: 100%;
}

.data-table__scroller {
  width: v-bind(scrollWidth);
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
  display: block;
  max-height: 32px;
  overflow: hidden;
  line-height: 16px;
  text-overflow: clip;
  white-space: normal;
  overflow-wrap: normal;
  word-break: normal;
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

:deep(.table-actions .el-button) {
  margin: 4px;
}
</style>
