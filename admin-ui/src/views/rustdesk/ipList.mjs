export function parseIpList (raw) {
  if (typeof raw !== 'string') return []
  return raw.split(/\r?\n/).filter(i => i)
}

export function listActionsDisabled ({ canSend, loading, busy, loaded, failed }) {
  return !canSend || loading || busy || !loaded || failed
}

export function ipListOption (input) {
  const option = typeof input === 'string' ? input.trim() : ''
  return !option || option === 'all' ? '' : option
}
