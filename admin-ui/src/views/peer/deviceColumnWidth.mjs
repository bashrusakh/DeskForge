// Keep bounded metadata columns fixed; give descriptive fields the remaining
// width through Element Plus minWidth weighting. No viewport-specific caps.
const dimensions = {
  id: { width: 170 },
  cpu: { minWidth: 180, showOverflowTooltip: true },
  hostname: { minWidth: 170, showOverflowTooltip: true },
  memory: { width: 120, showOverflowTooltip: true },
  os: { minWidth: 190, showOverflowTooltip: true },
  match_state: { minWidth: 160, showOverflowTooltip: true },
  guid: { minWidth: 230, showOverflowTooltip: true },
  last_hbbs_seen: { width: 180 },
  last_online_time: { width: 180 },
  last_sysinfo_at: { width: 180 },
  last_online_ip: { width: 190, showOverflowTooltip: true },
  username: { minWidth: 150, showOverflowTooltip: true },
  group_id: { minWidth: 150, showOverflowTooltip: true },
  uuid: { minWidth: 220, showOverflowTooltip: true },
  version: { width: 110, showOverflowTooltip: true },
  alias: { minWidth: 180, showOverflowTooltip: true },
  created_at: { width: 175, showOverflowTooltip: true },
  updated_at: { width: 175, showOverflowTooltip: true },
  status: { width: 145 },
}

export function deviceColumnWidth(column) {
  const size = dimensions[column.prop || column.slot]
  if (!size) return column
  const { width, minWidth, ...rest } = column
  return { ...rest, ...size }
}
