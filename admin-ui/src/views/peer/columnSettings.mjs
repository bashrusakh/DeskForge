export function cloneColumnSettings(columns) {
  return columns.map(column => ({ ...column }))
}

// Stored preferences cannot introduce unknown columns, invalid visibility
// flags or duplicates. Preserve known ordering and include new defaults.
export function readColumnSettings(read, defaults) {
  try {
    const saved = JSON.parse(read())
    if (!Array.isArray(saved)) return cloneColumnSettings(defaults)
    const byName = new Map(defaults.map(column => [column.name, column]))
    const result = []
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

export function moveColumn(columns, index, delta) {
  const next = index + delta
  if (!Number.isInteger(index) || ![-1, 1].includes(delta) || index < 0 ||
      index >= columns.length || next < 0 || next >= columns.length) return false
  const [column] = columns.splice(index, 1)
  columns.splice(next, 0, column)
  return true
}

export function persistColumnSettings(draft, write) {
  const snapshot = cloneColumnSettings(draft)
  write(JSON.stringify(snapshot))
  return snapshot
}
