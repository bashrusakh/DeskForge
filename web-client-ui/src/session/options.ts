export { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../../../api/resources/web/js/src/peer-options.ts'

// Stored peer option for "remember password". The legacy bridge persisted it
// as a boolean on the peer record; tolerate string/number values from older
// records. An absent record means unchecked.
export function peerRememberDefault(peer: { remember?: unknown } | undefined): boolean {
  return !!peer?.remember
}

