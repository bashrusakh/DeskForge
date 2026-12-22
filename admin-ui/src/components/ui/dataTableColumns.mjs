import { hasRowUnixInstant, isBlankServerDate, readInstantFromRow } from '../../utils/serverTime.mjs'

export const COLUMN_TYPES = ['text', 'status', 'tag', 'date', 'number', 'size', 'actions']
const BUILTIN_TYPES = new Set(['selection', 'index', 'expand'])
const DATE_KEYS = new Set(['created_at', 'updated_at', 'last_online_time', 'expires_at', 'expired_at', 'close_time'])
const ID_KEYS = new Set(['id', 'peer_id', 'from_peer'])

const normalizeKey = key => String(key || '')
    .replace(/([a-z0-9])([A-Z])/g, '$1_$2')
    .toLowerCase()

const leafKey = column => normalizeKey(column.prop || column.slot || '').split('.').pop()
const valueAtPath = (row, prop) => String(prop).split('.').reduce((value, key) => value?.[key], row)
export function dateCellProps(row, column) {
  const prop = String(column?.prop || '')
  if (!prop) return { value: null, unit: 'seconds', legacy: false }
  const hasUnix = hasRowUnixInstant(row, prop)
  const instant = readInstantFromRow(row, prop, { unit: 'seconds' })
  if (instant !== null) return { value: instant, unit: 'milliseconds', legacy: false }
  if (hasUnix) return { value: null, unit: 'seconds', legacy: false }
  const raw = valueAtPath(row, prop)
  if (isBlankServerDate(raw)) return { value: null, unit: 'seconds', legacy: false }
  return { value: raw, unit: 'seconds', legacy: true }
}

export function resolveColumnType(column) {
  if (COLUMN_TYPES.includes(column?.type)) return column.type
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

export function alignForType(type) {
  return type === 'number' || type === 'size' || type === 'actions' ? 'right' : 'left'
}

function contentConstraint(column, type) {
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

const numeric = value => {
  if (value === undefined || value === null || value === '') return null
  const parsed = Number(value)
  return Number.isFinite(parsed) ? parsed : null
}

// CellText expects a scalar string/number. Legacy cells such as tags arrays are
// shown exactly as before (String conversion), without a Vue prop-type warning.
export function formatCellValue(value) {
  if (value === null || value === undefined) return ''
  if (typeof value === 'string' || typeof value === 'number') return value
  return String(value)
}

function applyConstraint(props, constraint) {
  const width = numeric(props.width)
  const minWidth = numeric(props.minWidth)
  if (constraint.width !== undefined) {
    if (width !== null) {
      if (width < constraint.width) props.width = constraint.width
    } else if (minWidth !== null) {
      if (minWidth < constraint.width) props.minWidth = constraint.width
    } else {
      props.width = constraint.width
    }
  } else if (width !== null) {
    if (width < constraint.minWidth) {
      delete props.width
      props.minWidth = constraint.minWidth
    }
  } else if (minWidth !== null) {
    if (minWidth < constraint.minWidth) props.minWidth = constraint.minWidth
  } else {
    props.minWidth = constraint.minWidth
  }
  const floor = constraint.minWidth ?? constraint.width
  if (numeric(props.minWidth) !== null && numeric(props.minWidth) < floor) {
    props.minWidth = floor
  }
  if (props.width === undefined && props.minWidth === undefined) {
    props.minWidth = floor
  }
}

export function isBuiltinColumn(column) {
  return BUILTIN_TYPES.has(column?.type)
}

export function getColumnProps(column, { fixedActions = true } = {}) {
  const {
    slot: _slot,
    wrap,
    align: _align,
    headerAlign: _headerAlign,
    showOverflowTooltip: _showOverflowTooltip,
    preserveWidth,
    ...rest
  } = column
  if (isBuiltinColumn(rest)) {
    const props = { ...rest }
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
  const props = { ...rest, align, headerAlign: align }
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
