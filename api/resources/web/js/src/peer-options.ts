// Shared effective peer options: the protocol and presentation must agree on
// the default before a peer record has ever been persisted.
export const SHOW_REMOTE_CURSOR_DEFAULT = true

export function peerOptionFlag(
  settings: Record<string, unknown> | undefined,
  name: string,
  fallback = false
): boolean {
  const value = settings?.[name]
  return value === undefined || value === null ? fallback : !!value
}
