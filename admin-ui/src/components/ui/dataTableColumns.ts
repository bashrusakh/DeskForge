export const COLUMN_TYPES = ['text', 'status', 'tag', 'date', 'number', 'size', 'actions'] as const
export type ColumnType = typeof COLUMN_TYPES[number]

const BUILTIN_TYPES = new Set(['selection', 'index', 'expand'])
const DATE_KEYS = new Set(['created_at', 'updated_at', 'last_online_time', 'expires_at', 'expired_at', 'close_time'])
const ID_KEYS = new Set(['id', 'peer_id', 'from_peer'])

export interface TableColumn {
  type?: string
  prop?: string
  slot?: string
  label?: string
  width?: number | string
  minWidth?: number | string
  fixed?: string | boolean
  align?: string
  headerAlign?: string
  showOverflowTooltip?: boolean
  wrap?: boolean
  className?: string
  preserveWidth?: boolean
  [key: string]: unknown
}

export interface ColumnProps {
  type?: string
  align?: string
  headerAlign?: string
  width?: number | string
  minWidth?: number | string
  fixed?: string | boolean
  className?: string
  showOverflowTooltip?: boolean
  [key: string]: unknown
}

interface ColumnConstraint {
  width?: number
  minWidth?: number
}

const normalizeKey = (key: unknown): string => String(key || '')
    .replace(/([a-z0-9])([A-Z])/g, '$1_$2')
    .toLowerCase()

const leafKey = (column: TableColumn | null | undefined): string => normalizeKey(column?.prop || column?.slot || '').split('.').pop() ?? ''

const isColumnType = (value: unknown): value is ColumnType =>
  typeof value === 'string' && (COLUMN_TYPES as readonly string[]).includes(value)

export function resolveColumnType (column: TableColumn | null | undefined): ColumnType {
  if (isColumnType(column?.type)) return column.type
  const key = leafKey(column)
  const slot = column?.slot || ''
  if (slot === 'rowActions' || slot === 'actions' || key === 'actions') return 'actions'
  if (slot === 'status' || key === 'status') return 'status'
  if (DATE_KEYS.has(key) || key.endsWith('_at') || key.endsWith('_time')) return 'date'
  if (key === 'memory' || key === 'size') return 'size'
  if (key === 'num' || key === 'total') return 'number'
  if (key === 'tags' || key === 'tag') return 'tag'
  return 'text'
}

export function alignForType (type: ColumnType): 'right' | 'left' {
  return type === 'number' || type === 'size' || type === 'actions' ? 'right' : 'left'
}

function contentConstraint (column: TableColumn, type: ColumnType): ColumnConstraint {
  const key = leafKey(column)
  if (type === 'actions') return { width: 156 }
  if (type === 'date') return { width: 156 }
  if (type === 'status') return { width: 110 }
  if (type === 'number' || type === 'size') return { minWidth: 120 }
  if (ID_KEYS.has(key)) return { width: 100 }
  if (key === 'email') return { minWidth: 220 }
  if (key === 'username') return { minWidth: 150 }
  if (key === 'hostname') return { minWidth: 106 }
  if (key === 'uuid') return { minWidth: 220 }
  if (key === 'cpu') return { minWidth: 180 }
  if (key === 'alias') return { minWidth: 160 }
  if (key === 'version') return { minWidth: 140 }
  if (key === 'os') return { minWidth: 70 }
  return { minWidth: 150 }
}

const numeric = (value: unknown): number | null => {
  if (value === undefined || value === null || value === '') return null
  const parsed = Number(value)
  return Number.isFinite(parsed) ? parsed : null
}

// CellText expects a scalar string/number. Legacy cells such as tags arrays are
// shown exactly as before (String conversion), without a Vue prop-type warning.
export function formatCellValue (value: unknown): string | number {
  if (value === null || value === undefined) return ''
  if (typeof value === 'string' || typeof value === 'number') return value
  return String(value)
}

function applyConstraint (props: ColumnProps, constraint: ColumnConstraint): void {
  const width = numeric(props.width)
  const minWidth = numeric(props.minWidth)
  const widthConstraint = constraint.width
  const minWidthConstraint = constraint.minWidth
  if (widthConstraint !== undefined) {
    if (width !== null) {
      if (width < widthConstraint) props.width = widthConstraint
    } else if (minWidth !== null) {
      if (minWidth < widthConstraint) props.minWidth = widthConstraint
    } else {
      props.width = widthConstraint
    }
  } else if (width !== null) {
    if (minWidthConstraint !== undefined && width < minWidthConstraint) {
      delete props.width
      props.minWidth = minWidthConstraint
    }
  } else if (minWidth !== null) {
    if (minWidthConstraint !== undefined && minWidth < minWidthConstraint) props.minWidth = minWidthConstraint
  } else if (minWidthConstraint !== undefined) {
    props.minWidth = minWidthConstraint
  }
  const floor = minWidthConstraint ?? widthConstraint
  const currentMinWidth = numeric(props.minWidth)
  if (floor !== undefined && currentMinWidth !== null && currentMinWidth < floor) {
    props.minWidth = floor
  }
  if (props.width === undefined && props.minWidth === undefined && floor !== undefined) {
    props.minWidth = floor
  }
}

export function isBuiltinColumn (column: TableColumn | null | undefined): boolean {
  return typeof column?.type === 'string' && BUILTIN_TYPES.has(column.type)
}

export function getColumnProps (column: TableColumn, { fixedActions = true }: { fixedActions?: boolean } = {}): ColumnProps {
  const {
    slot: _slot,
    wrap,
    align: _align,
    headerAlign: _headerAlign,
    showOverflowTooltip: _showOverflowTooltip,
    preserveWidth,
    ...rest
  } = column
  if (typeof rest.type === 'string' && BUILTIN_TYPES.has(rest.type)) {
    const props: ColumnProps = { ...rest }
    if (props.type === 'index' || props.type === 'selection') {
      props.align = 'center'
      props.headerAlign = 'center'
    }
    if (props.width === undefined && props.minWidth === undefined) {
      props.width = props.type === 'index' ? 80 : props.type === 'selection' ? 36 : 44
    }
    return props
  }
  delete rest.type
  const type = resolveColumnType(column)
  const align = alignForType(type)
  const props: ColumnProps = { ...rest, align, headerAlign: align }
  if (type === 'actions' && props.fixed === undefined && fixedActions) props.fixed = 'right'
  props.className = [
    props.className,
    `data-table__cell--${type}`,
    wrap ? 'data-table__cell--wrap' : null,
  ].filter(Boolean).join(' ')
  const explicitWidth = numeric(props.width)
  if (preserveWidth === true && explicitWidth !== null && explicitWidth > 0) {
    // Opt-in for compact service columns in dialogs with a known short value.
  } else {
    applyConstraint(props, contentConstraint(column, type))
  }
  return props
}
