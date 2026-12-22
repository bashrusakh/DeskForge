export interface ListActionsState {
  canSend: boolean
  loading: boolean
  busy: boolean
  loaded: boolean
  failed: boolean
}

export function parseIpList (raw: unknown): string[] {
  if (typeof raw !== 'string') return []
  return raw.split(/\r?\n/).filter(i => i)
}

export function listActionsDisabled ({ canSend, loading, busy, loaded, failed }: ListActionsState): boolean {
  return !canSend || loading || busy || !loaded || failed
}

export function ipListOption (input: unknown): string {
  const option = typeof input === 'string' ? input.trim() : ''
  return !option || option === 'all' ? '' : option
}
