// Reconnect sequencing shared by the facade and node tests. beginConnect()
// resets the session store, including the settings mirror, so the stored peer
// options are re-applied before the core connection reconnects. Without this
// the settings switches show their defaults after a reconnect.
export interface ReconnectStore {
  remoteId: string
  beginConnect(id: string): void
  setSettings(settings: Record<string, any>): void
}

export function reconnectSession(
  store: ReconnectStore,
  readPeerSettings: (id: string) => Record<string, any>,
  reconnect: () => void
): void {
  const id = store.remoteId
  store.beginConnect(id)
  store.setSettings(readPeerSettings(id))
  reconnect()
}
