// Device tables only override the shared column contract where their layout
// differs: compact copyable IDs, a tighter hostname and a wider IP address.
// Dates, status and action columns are owned by getColumnProps.
const dimensions = {
  id: { width: 140, showOverflowTooltip: true },
  hostname: { minWidth: 108, showOverflowTooltip: true },
  last_online_ip: { minWidth: 160, showOverflowTooltip: true },
  // Device-management columns have no shared contract entry: a GUID is long
  // and unbreakable, and the HBBS projection columns are single-line metadata.
  match_state: { minWidth: 160, showOverflowTooltip: true },
  guid: { minWidth: 230, showOverflowTooltip: true },
  last_hbbs_seen: { width: 180 },
  last_sysinfo_at: { width: 180 },
}

export function deviceColumnWidth(column) {
  const key = column.prop || column.slot
  const size = dimensions[key]
  if (!size) return column
  const { width, minWidth, ...rest } = column
  return { ...rest, ...size }
}
