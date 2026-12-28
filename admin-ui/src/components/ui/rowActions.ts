export interface RowAction {
  id?: string
  context?: string
  visible?: boolean
  danger?: boolean
  disabled?: boolean
  loading?: boolean
  run?: () => unknown
}

export interface RowActionGroups<T extends RowAction> {
  direct: T[]
  overflow: T[]
}

// The first safe action is the primary row task. Destructive actions always
// live in the overflow menu; a single safe action stays direct without an
// empty menu trigger.
export function partitionRowActions<T extends RowAction> (actions: T[]): RowActionGroups<T> {
  const available = actions.filter(action => action.visible !== false)
  const primary = available.find(action => action.danger !== true)
  if (!primary) return { direct: [], overflow: available }
  return {
    direct: [primary],
    overflow: available.filter(action => action !== primary),
  }
}

export const tableActionBusyKey = Symbol('data-table-action-busy')

export function invokeRowAction (actions: RowAction[], id: string | undefined, busy = false): unknown {
  if (busy) return
  const action = actions.find(item => item.id === id)
  if (action && action.visible !== false && !action.disabled && !action.loading) return action.run?.()
}
