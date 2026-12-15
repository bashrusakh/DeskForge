// Keep bounded metadata fixed; give descriptive fields the remaining width
// through Element Plus minWidth weighting so the default seven columns fit
// without horizontal scroll at 1280px while action columns remain right-fixed.
const dimensions = {
  id: { width: 140, showOverflowTooltip: true },
  cpu: { minWidth: 180, showOverflowTooltip: true },
  hostname: { minWidth: 108, showOverflowTooltip: true },
  memory: { width: 120, showOverflowTooltip: true },
  os: { minWidth: 76, showOverflowTooltip: true },
  last_online_time: { width: 156, showOverflowTooltip: true },
  last_online_ip: { minWidth: 160, showOverflowTooltip: true },
  username: { minWidth: 150, showOverflowTooltip: true },
  group_id: { minWidth: 150, showOverflowTooltip: true },
  uuid: { minWidth: 220, showOverflowTooltip: true },
  version: { minWidth: 140, showOverflowTooltip: true },
  alias: { minWidth: 160, showOverflowTooltip: true },
  created_at: { width: 156, showOverflowTooltip: true },
  updated_at: { width: 156, showOverflowTooltip: true },
  status: { width: 104 },
  rowActions: { width: 156 },
  actions: { width: 156 },
}

export function deviceColumnWidth(column) {
  const key = column.prop || column.slot
  const size = dimensions[key]
  if (!size) return column
  const { width, minWidth, ...rest } = column
  return { ...rest, ...size }
}
