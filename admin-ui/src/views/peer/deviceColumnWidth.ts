export interface DeviceColumn {
  prop?: string
  slot?: string
  width?: number
  minWidth?: number
  showOverflowTooltip?: boolean
  [key: string]: unknown
}

interface ColumnDimension {
  width?: number
  minWidth?: number
  showOverflowTooltip?: boolean
}

// Device tables only override the shared column contract where their layout
// differs: compact copyable IDs, a tighter hostname and a wider IP address.
// Dates, status and action columns are owned by getColumnProps.
const dimensions: Record<string, ColumnDimension> = {
  // Shared device-table standard (main).
  id: { width: 140, showOverflowTooltip: true },
  hostname: { minWidth: 108, showOverflowTooltip: true },
  last_online_ip: { minWidth: 160, showOverflowTooltip: true },
  // Device-management columns not covered by the shared column contract.
  guid: { minWidth: 230, showOverflowTooltip: true },
  match_state: { minWidth: 160, showOverflowTooltip: true },
  last_hbbs_seen: { width: 180 },
  last_sysinfo_at: { width: 180 },
}

export function deviceColumnWidth (column: DeviceColumn): DeviceColumn {
  const key = column.prop || column.slot || ''
  const size = dimensions[key]
  if (!size) return column
  const { width, minWidth, ...rest } = column
  return { ...rest, ...size }
}
