// Device tables only override the shared column contract where their layout
// differs: compact copyable IDs, a tighter hostname and a wider IP address.
// Dates, status and action columns are owned by getColumnProps.
const dimensions = {
  id: { width: 140, showOverflowTooltip: true },
  hostname: { minWidth: 108, showOverflowTooltip: true },
  last_online_ip: { minWidth: 160, showOverflowTooltip: true },

}

export function deviceColumnWidth(column) {
  const key = column.prop || column.slot
  const size = dimensions[key]
  if (!size) return column
  const { width, minWidth, ...rest } = column
  return { ...rest, ...size }
}
