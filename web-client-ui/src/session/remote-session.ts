// Singleton facade over the one core Connection instance, mirroring the
// legacy globals.js newConn() close-then-create lifecycle. It installs the
// Vue sink before creating the Connection; the Connection never touches the
// Pinia store directly.
import Connection from '@core/connection'
import { initAudio, playAudio } from '@core/audio'
import { checkIfRetry } from '@core/gen_js_from_hbb'
import { getPeers, removePeer as removeStoredPeer } from '@core/peers-store'
import { fetchServerConf } from '@core/server-conf'
import { apiBase } from '../api/account-login'
import { useSessionStore } from '../store/session'
import { createVueSink } from './vue-sink'
import { putCursor } from './cursor-cache'
import { sessionFrameSink } from './frame-bus'
import type { MouseModifiers } from './pointer'

export class RemoteSession {
  private conn: Connection | null = null

  connect(id: string): void {
    const store = useSessionStore()
    this.conn?.close()
    this.conn = null
    store.beginConnect(id)
    try {
      store.setSettings(getPeers()[id] || {})
    } catch {
      // localStorage unavailable; Connection falls back to empty options.
    }
    const sink = createVueSink({
      store,
      frameSink: sessionFrameSink,
      isRetry: checkIfRetry,
      isAudioMuted: () => store.audioMuted,
      initAudio,
      playAudio,
      putCursor,
    })
    this.conn = new Connection(sink)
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
    store.beginConnect(store.remoteId)
    void conn.reconnect()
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

  setGlobalOption(name: string, value: string): void {
    try {
      localStorage.setItem(name, value)
    } catch {
      // Private mode: keep the in-memory mirror only.
    }
    useSessionStore().setOption(name, value)
    if (name === 'access_token' && value) {
      fetchServerConf(value, apiBase(), { reloadOnNewPeers: false })
    }
  }

  private syncOption(name: string): void {
    useSessionStore().setSetting(name, this.conn?.getOption(name))
  }
}

export const remoteSession = new RemoteSession()
