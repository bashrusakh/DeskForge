export interface ColumnSetting {
  name: string
  visible: boolean
  label: string
}

export const defaultPeerColumnSettings: readonly ColumnSetting[] = Object.freeze([
  { name: 'id', visible: true, label: 'Id' },
  { name: 'hostname', visible: true, label: 'Hostname' },
  { name: 'alias', visible: false, label: 'Alias' },
  { name: 'owner_group', visible: true, label: 'OwnerGroup' },
  { name: 'group_id', visible: false, label: 'Group' },
  { name: 'username', visible: true, label: 'Username' },
  { name: 'os', visible: true, label: 'Os' },
  { name: 'last_online_time', visible: true, label: 'LastOnlineTime' },
  { name: 'last_online_ip', visible: false, label: 'LastOnlineIp' },
  { name: 'version', visible: false, label: 'Version' },
  { name: 'cpu', visible: false, label: 'Cpu' },
  { name: 'memory', visible: false, label: 'Memory' },
  { name: 'uuid', visible: false, label: 'Uuid' },
  { name: 'created_at', visible: false, label: 'CreatedAt' },
  { name: 'updated_at', visible: false, label: 'UpdatedAt' },
])

export function cloneColumnSettings (columns: readonly ColumnSetting[]): ColumnSetting[] {
  return columns.map(column => ({ ...column }))
}

// Stored preferences cannot introduce unknown columns, invalid visibility
// flags or duplicates. Preserve known ordering and include new defaults.
export function readColumnSettings (read: () => string | null, defaults: readonly ColumnSetting[]): ColumnSetting[] {
  try {
    const saved: unknown = JSON.parse(read() ?? 'null')
    if (!Array.isArray(saved)) return cloneColumnSettings(defaults)
    const byName = new Map(defaults.map(column => [column.name, column]))
    const result: ColumnSetting[] = []
    for (const column of saved) {
      const known = byName.get(column?.name)
      if (!known || typeof column.visible !== 'boolean') continue
      result.push({ ...known, visible: column.visible })
      byName.delete(known.name)
    }
    return [...result, ...cloneColumnSettings([...byName.values()])]
  } catch {
    return cloneColumnSettings(defaults)
  }
}

export function moveColumn (columns: ColumnSetting[], index: number, delta: number): boolean {
  const next = index + delta
  if (!Number.isInteger(index) || ![-1, 1].includes(delta) || index < 0 ||
      index >= columns.length || next < 0 || next >= columns.length) return false
  const [column] = columns.splice(index, 1)
  columns.splice(next, 0, column)
  return true
}

export function persistColumnSettings (draft: readonly ColumnSetting[], write: (value: string) => void): ColumnSetting[] {
  const snapshot = cloneColumnSettings(draft)
  write(JSON.stringify(snapshot))
  return snapshot
}
