// The first action is the primary row task. More than two actions use an
// overflow menu so dense tables do not become rows of unrelated buttons.
export function partitionRowActions(actions) {
  const available = actions.filter(action => action.visible !== false)
  return available.length <= 2
    ? { direct: available, overflow: [] }
    : { direct: available.slice(0, 1), overflow: available.slice(1) }
}

export function invokeRowAction(actions, id) {
  const action = actions.find(item => item.id === id)
  if (action && action.visible !== false && !action.disabled) return action.run()
}
