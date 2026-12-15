// Peer option helpers. Options are stored raw and an absent entry means "never
// touched", so the switch and the canvas must share one effective default
// instead of each interpreting undefined differently.

export function peerOptionFlag(
  settings: Record<string, any> | undefined,
  name: string,
  fallback = false
): boolean {
  const value = settings?.[name]
  return value === undefined || value === null ? fallback : !!value
}

// Stored peer option for "remember password". The legacy bridge persisted it
// as a boolean on the peer record; tolerate string/number values from older
// records. An absent record means unchecked.
export function peerRememberDefault(peer: { remember?: unknown } | undefined): boolean {
  return !!peer?.remember
}

// show-remote-cursor defaults to ON: the canvas draws the remote cursor while
// the peer has not embedded it, matching the desktop client's visible cursor.
export const SHOW_REMOTE_CURSOR_DEFAULT = true
