// Hash bootstrap for the Vue web client. The legacy Dart page (ljw.js) read
// #/?id=...&share_token=... from location.hash and exchanged the token
// before opening a session. The parsing and the success decision stay pure
// here so they can be tested without a browser or the core exchange.
import type { SharedPeer } from '@core/share'

export interface ConnectHash {
  id: string
  shareToken: string
}

export function parseConnectHash(hash: string): ConnectHash {
  // ljw.js semantics: window.location.hash.substring(3) drops "#/?".
  const query = String(hash || '').substring(3)
  const kv: Record<string, string> = {}
  for (const pair of query.split('&')) {
    if (!pair) continue
    const index = pair.indexOf('=')
    const key = index < 0 ? pair : pair.slice(0, index)
    if (!key) continue
    // Split on the first "=" only: share tokens may carry base64 padding.
    kv[key] = index < 0 ? '' : pair.slice(index + 1)
  }
  return { id: kv.id || '', shareToken: kv.share_token || '' }
}

export type ShareBootResult =
  | { kind: 'none' }
  | { kind: 'guest'; remoteId: string }
  | { kind: 'failed' }

export type HashBootResult = ShareBootResult & { id: string }

export interface ShareBootDeps {
  exchange: (token: string) => Promise<SharedPeer | null>
  readRemoteId: () => string
  writeRemoteId: (id: string) => void
  stripHash: () => void
}

// Resolve the hash: prefill the remote id, exchange a share token, and only
// auto-connect when the exchange itself succeeded. The exchange result is the
// success signal (null for a rejected/expired token or a transport error), so
// a pre-existing peer record with the same id cannot turn a failed exchange
// into an auto-connect.
export async function resolveHashConnect(
  hash: string,
  deps: ShareBootDeps
): Promise<HashBootResult> {
  const { id, shareToken } = parseConnectHash(hash)
  if (id) deps.writeRemoteId(id)
  if (!shareToken) return { kind: 'none', id }
  let exchanged: SharedPeer | null
  try {
    exchanged = await deps.exchange(shareToken)
  } catch {
    return { kind: 'failed', id }
  }
  if (!exchanged) return { kind: 'failed', id }
  const remoteId = String(exchanged.peer?.info?.id || deps.readRemoteId() || '')
  if (!remoteId) return { kind: 'failed', id }
  deps.stripHash()
  return { kind: 'guest', remoteId, id }
}
