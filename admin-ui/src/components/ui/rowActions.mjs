// The first action is the primary row task. Additional actions live in the
// overflow menu; a single action stays direct without an empty menu trigger.
export function partitionRowActions(actions) {
  const available = actions.filter(action => action.visible !== false)
  if (available.length <= 1) return { direct: available, overflow: [] }
  return { direct: available.slice(0, 1), overflow: available.slice(1) }
}

export function invokeRowAction(actions, id) {
  const action = actions.find(item => item.id === id)
  if (action && action.visible !== false && !action.disabled && !action.loading) return action.run()
}
