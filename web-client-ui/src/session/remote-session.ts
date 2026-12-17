// Singleton facade over the one core Connection instance, mirroring the
// legacy globals.js newConn() close-then-create lifecycle. It installs the
// Vue sink before creating the Connection; the Connection never touches the
// Pinia store directly.
import Connection from '@core/connection'
import type { SharedPeer } from '@core/share'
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
  private conn: Connection | null = null

  connect(id: string, share?: SharedPeer): void {
    const store = useSessionStore()
    this.conn?.close()
    this.conn = null
    if (!share) store.leaveGuest()
    store.beginConnect(id)
    store.setSettings(share ? {} : readPeerSettings(id))
    const sink = createVueSink({
      store,
      frameSink: sessionFrameSink,
      isRetry: checkIfRetry,
      isAudioMuted: () => store.audioMuted,
      initAudio,
      playAudio,
      putCursor,
    })
    this.conn = new Connection(sink, share)
    void this.conn.start(id)
  }

  login(password?: string, remember?: boolean): void {
    if (!this.conn) return
    if (remember !== undefined) this.conn.setRemember(remember)
    this.conn.login(password)
  }

  close(): void {
    this.conn?.close()
    this.conn = null
    useSessionStore().closeSession()
  }

  reconnect(): void {
    const conn = this.conn
    if (!conn) return
    const store = useSessionStore()
    const guestSettings = store.guest ? { ...store.settings } : undefined
    reconnectSession(store, guestSettings ? () => guestSettings : readPeerSettings, () => void conn.reconnect())
  }

  refresh(): void {
    this.conn?.refresh()
  }

  toggleOption(name: string): void {
    this.conn?.toggleOption(name)
    this.syncOption(name)
  }

  setImageQuality(value: string): void {
    this.conn?.setImageQuality(value)
    this.syncOption('image-quality')
  }

  setCodecPreference(value: string): void {
    this.conn?.setCodecPreference(value)
    this.syncOption('codec-preference')
  }

  getImageQuality(): string | undefined {
    return this.conn?.getImageQuality() ?? useSessionStore().settings['image-quality']
  }

  getOption(name: string): any {
    return this.conn ? this.conn.getOption(name) : useSessionStore().settings[name]
  }

  setOption(name: string, value: any): void {
    this.conn?.setOption(name, value)
    this.syncOption(name)
  }

  lockScreen(): void {
    this.conn?.lockScreen()
  }

  ctrlAltDel(): void {
    this.conn?.ctrlAltDel()
  }

  switchDisplay(display: number): void {
    this.conn?.switchDisplay(display)
  }

  changeDisplayResolution(size: Size): void {
    const store = useSessionStore()
    if (!this.conn || !store.beginResolutionRequest(size)) return
    const request = store.resolutionRequest!
    try {
      this.conn.changeDisplayResolution(request.display, request.width, request.height)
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
    this.conn?.inputKey(name, down, press, alt, ctrl, shift, command)
  }

  inputString(seq: string): void {
    this.conn?.inputString(seq)
  }

  inputMouse(mask: number, x: number, y: number, mods: MouseModifiers): void {
    this.conn?.inputMouse(mask, x, y, mods.alt, mods.ctrl, mods.shift, mods.command)
  }

  sendChat(text: string): void {
    this.conn?.sendChat(text)
  }

  inputOsPassword(seq: string): void {
    void this.conn?.inputOsPassword(seq)
  }

  removePeer(id: string): void {
    removeStoredPeer(id)
    useSessionStore().forgetPeer()
  }

  private syncOption(name: string): void {
    useSessionStore().setSetting(name, this.conn?.getOption(name))
  }
}

export const remoteSession = new RemoteSession()
