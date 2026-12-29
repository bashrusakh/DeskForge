export interface DeviceColumn {
  prop?: string
  slot?: string
  width?: number
  minWidth?: number
  showOverflowTooltip?: boolean
  fixed?: boolean | string
  preserveWidth?: boolean
  [key: string]: unknown
}

interface ColumnDimension {
  width?: number
  minWidth?: number
  showOverflowTooltip?: boolean
  fixed?: boolean | string
  preserveWidth?: boolean
}

// Device tables override shared layout: compact IDs, tighter hostname, wider
// IP and compact in-flow 84px Actions. Dates/status stay with getColumnProps.
const dimensions: Record<string, ColumnDimension> = {
  // Shared device-table standard (main).
  id: { width: 140 },
  hostname: { minWidth: 108 },
  last_online_ip: { minWidth: 160 },
  // Device-management columns not covered by the shared column contract.
  guid: { minWidth: 230 },
  match_state: { minWidth: 160 },
  last_hbbs_seen: { width: 180 },
  last_sysinfo_at: { width: 180 },
  rowActions: { width: 84, fixed: false, preserveWidth: true },
}

export function deviceColumnWidth (column: DeviceColumn): DeviceColumn {
  const key = column.prop || column.slot || ''
  const size = dimensions[key]
  if (!size) return column
  const { width, minWidth, ...rest } = column
  return { ...rest, ...size }
}
