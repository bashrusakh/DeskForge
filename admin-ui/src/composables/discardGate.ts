export interface DiscardGateOptions {
  dirty: () => boolean
  busy: () => boolean
  authenticated: () => boolean
  confirm: () => unknown
  notifyBusy?: () => void
}

export interface DiscardTarget {
  path?: string
}

// Concurrent navigation attempts share one confirmation, never multiple
// dialogs. Session termination is allowed without trapping the user.
export function createDiscardGate ({ dirty, busy, authenticated, confirm, notifyBusy }: DiscardGateOptions):
  (target?: DiscardTarget | null) => Promise<boolean> {
  let pending: Promise<boolean> | null = null
  return async target => {
    if (!authenticated() || target?.path === '/login') return true
    if (busy()) {
      notifyBusy?.()
      return false
    }
    if (!dirty()) return true
    if (!pending) pending = Promise.resolve().then(confirm).then(Boolean, () => false).finally(() => { pending = null })
    return pending
  }
}
