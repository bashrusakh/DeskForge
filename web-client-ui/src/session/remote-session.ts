// Singleton facade over the core connection cycle: the cycle owns the
// session context and each transport attempt is a fresh Connection. It
// installs the Vue sink before creating the cycle; the core never touches the
// Pinia store directly.
import type { ConnectionContext } from '@core/connection'
import ConnectionCycle from '@core/connection-cycle'
import type { SharedPeer } from '@core/share'
import type { TransportStats } from '@core/transport-stats'
import { initAudio, playAudio } from '@core/audio'
import { checkIfRetry } from '@core/gen_js_from_hbb'
import { getPeers, removePeer as removeStoredPeer } from '@core/peers-store'
import { useSessionStore } from '../store/session'
import { createVueSink } from './vue-sink'
import { putCursor } from './cursor-cache'
import { sessionFrameSink } from './frame-bus'
import { reconnectSession } from './reconnect'
import type { MouseModifiers, Size } from './pointer'

// Stored peer options for the settings mirror; password/tmppwd are filtered
// by the store's setSettings.
function readPeerSettings(id: string): Record<string, any> {
  try {
    return getPeers()[id] || {}
  } catch {
    // localStorage unavailable; Connection falls back to empty options.
    return {}
  }
}

export class RemoteSession {
  private cycle: ConnectionCycle | null = null
  private readonly sessionEndListeners = new Set<() => void>()

  onSessionEnd(listener: () => void): () => void {
    this.sessionEndListeners.add(listener)
    return () => this.sessionEndListeners.delete(listener)
  }

  private notifySessionEnd(): void {
    for (const listener of [...this.sessionEndListeners]) {
      try {
        listener()
      } catch (error) {
        console.warn('[DeskForge] session end listener failed', error)
      }
    }
  }

  connect(id: string, share?: SharedPeer): void {
    const store = useSessionStore()
    if (this.cycle) this.notifySessionEnd()
    this.cycle?.close()
    this.cycle = null
    if (!share) store.leaveGuest()
    store.beginConnect(id)
    const stored = share ? undefined : readPeerSettings(id)
    store.setSettings(stored ?? {})
    const sink = createVueSink({
      store,
      frameSink: sessionFrameSink,
      isRetry: checkIfRetry,
      isAudioMuted: () => store.audioMuted,
      initAudio,
      playAudio,
      putCursor,
    })
    // The cycle shares this context across attempts: a retry keeps the
    // unsaved password, guest identity and security floor without reusing the
    // attempt object.
    const context: ConnectionContext = {
      id,
      options: share ? { ...share.peer } : (stored ?? {}),
      sink,
      secure: false,
      established: false,
    }
    if (share) {
      const { credential, ...guest } = share
      context.guest = guest
      context.pendingShareCredential = credential
    }
    this.cycle = new ConnectionCycle(context)
    void this.cycle.start()
  }

  login(password?: string, remember?: boolean): void {
    const connection = this.cycle?.connection
    if (!connection) return
    if (remember !== undefined) connection.setRemember(remember)
    connection.login(password)
  }

  close(): void {
    this.notifySessionEnd()
    this.cycle?.close()
    this.cycle = null
    useSessionStore().closeSession()
  }

  reconnect(): void {
    const cycle = this.cycle
    if (!cycle) return
    const store = useSessionStore()
    const guestSettings = store.guest ? { ...store.settings } : undefined
    reconnectSession(store, guestSettings ? () => guestSettings : readPeerSettings, () => void cycle.reconnect())
    const live = cycle.connection?.getImageQuality()
    if (typeof live === 'string' && live) store.setSetting('image-quality', live)
  }

  refresh(): void {
    this.cycle?.connection?.refresh()
  }

  toggleOption(name: string): void {
    this.cycle?.connection?.toggleOption(name)
    this.syncOption(name)
  }

  setImageQuality(value: string, persist = true): void {
    const connection = this.cycle?.connection
    connection?.setImageQuality(value, persist)
    if (persist) {
      this.syncOption('image-quality')
    } else if (connection) {
      useSessionStore().setSetting('image-quality', connection.getImageQuality())
    }
  }

  setCodecPreference(value: string): void {
    this.cycle?.connection?.setCodecPreference(value)
    this.syncOption('codec-preference')
  }

  getImageQuality(): string | undefined {
    return this.cycle?.connection?.getImageQuality() ?? useSessionStore().settings['image-quality']
  }

  async getTransportStats(): Promise<TransportStats | null> {
    const connection = this.cycle?.connection
    if (!connection) return null
    try {
      return await connection.getTransportStats()
    } catch {
      return null
    }
  }

  getOption(name: string): any {
    const connection = this.cycle?.connection
    return connection ? connection.getOption(name) : useSessionStore().settings[name]
  }

  setOption(name: string, value: any): void {
    this.cycle?.connection?.setOption(name, value)
    this.syncOption(name)
  }

  lockScreen(): void {
    this.cycle?.connection?.lockScreen()
  }

  ctrlAltDel(): void {
    this.cycle?.connection?.ctrlAltDel()
  }

  switchDisplay(display: number): void {
    this.cycle?.connection?.switchDisplay(display)
  }

  changeDisplayResolution(size: Size): void {
    const store = useSessionStore()
    const connection = this.cycle?.connection
    if (!connection || !store.beginResolutionRequest(size)) return
    const request = store.resolutionRequest!
    try {
      connection.changeDisplayResolution(request.display, request.width, request.height)
    } catch {
      store.expireResolutionRequest(request)
      return
    }
    // There is no success ACK. A matching peer event establishes the state.
    setTimeout(() => store.expireResolutionRequest(request), 10000)
  }

  inputKey(
    name: string,
    down: boolean,
    press: boolean,
    alt: boolean,
    ctrl: boolean,
    shift: boolean,
    command: boolean
  ): void {
    this.cycle?.connection?.inputKey(name, down, press, alt, ctrl, shift, command)
  }

  inputString(seq: string): void {
    this.cycle?.connection?.inputString(seq)
  }

  inputMouse(mask: number, x: number, y: number, mods: MouseModifiers): void {
    this.cycle?.connection?.inputMouse(mask, x, y, mods.alt, mods.ctrl, mods.shift, mods.command)
  }

  sendChat(text: string): void {
    this.cycle?.connection?.sendChat(text)
  }

  inputOsPassword(seq: string): void {
    void this.cycle?.connection?.inputOsPassword(seq)
  }

  removePeer(id: string): void {
    removeStoredPeer(id)
    useSessionStore().forgetPeer()
  }

  private syncOption(name: string): void {
    useSessionStore().setSetting(name, this.cycle?.connection?.getOption(name))
  }
}

export const remoteSession = new RemoteSession()
