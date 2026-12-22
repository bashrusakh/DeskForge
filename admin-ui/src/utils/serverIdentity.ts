import type { AdminConfig, ServerIdentity } from '@/types/api'

// Server identity shown in the admin shell. The API's public admin config is
// the single source: version may be empty when the running image has no
// readable version resource, and beta is only meaningful next to a known
// version.
export function readServerIdentity (data?: AdminConfig | null): ServerIdentity {
  const version = typeof data?.version === 'string' ? data.version.trim() : ''
  const commit = typeof data?.commit === 'string' ? data.commit.trim() : ''
  return {
    version,
    commit,
    beta: version !== '' && data?.beta === true,
    state: 'ready',
  }
}

export function serverVersionText (identity: Partial<ServerIdentity> | null | undefined, t: (key: string) => string): string {
  const state = identity?.state || 'loading'
  if (state === 'loading') return t('ServerVersionLoading')
  if (!identity?.version) {
    return state === 'error' ? t('ServerVersionUnavailable') : t('ServerVersionUnknown')
  }
  return identity.version
}
