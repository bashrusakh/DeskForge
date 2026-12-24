// Reactive session state for the web client. Only plain UI data lives here:
// the core Connection, workers, canvases and decoded frames stay outside
// Pinia (frames go straight to the frame sink).
import { defineStore } from 'pinia'
import type { ConnectionReadyPayload, DecodePath, QualityStatus, SessionEvent } from '@core/session-sink'
import type { PeerInfo } from '@core/message'
import { persistLang, resolveLang, type Lang } from '../i18n/lang.ts'
import { clearChallenge } from '../api/account-login.ts'
import { clearCursors } from '../session/cursor-cache.ts'
import { readLocalStorage, writeLocalStorage } from '../session/storage.ts'
import { advertisedResolutions, reportedResolution, resolutionKey, supportsDisplayResolution } from '../session/display-resolution.ts'
import type { DisplayMode, Size } from '../session/pointer.ts'

export type SessionPhase = 'idle' | 'connecting' | 'password' | 'session' | 'error'

export interface SessionMsgBox {
  id: number
  type: string
  title: string
  text: string
  hasRetry: boolean
}

export interface MsgBoxInput {
  type: string
  title: string
  text: string
  hasRetry?: boolean
}

export interface SessionCursor {
  id: string
  x: number
  y: number
  version: number
}

export interface SessionPermissions {
  keyboard: boolean
  clipboard: boolean
  audio: boolean
}

export type PermissionKey = keyof SessionPermissions

export type ChatDirection = 'in' | 'out'

// Session transcript. The `chat` string array mirrors inbound core events
// only; chatLog is the rendered log and also records locally sent messages.
export interface ChatEntry {
  text: string
  at: number
  direction: ChatDirection
}

export type ConnectTab = 'remote' | 'account'

// Display state only: the first-factor challenge secret stays in
// account-login.ts module memory and is never mirrored into Pinia.
export interface MfaState {
  open: boolean
  busy: boolean
  error: string
  terminal: boolean
}

export interface GuestState {
  remoteId: string
}

function emptyMfa(): MfaState {
  return { open: false, busy: false, error: '', terminal: false }
}

function defaultPermissions(): SessionPermissions {
  return { keyboard: true, clipboard: true, audio: true }
}

function unseenPermissions(): Record<PermissionKey, boolean> {
  return { keyboard: false, clipboard: false, audio: false }
}

export const useSessionStore = defineStore('session', {
  state: () => ({
    phase: 'idle' as SessionPhase,
    remoteId: '',
    connectionReady: null as ConnectionReadyPayload | null,
    peerInfo: null as PeerInfo | null,
    displays: [] as PeerInfo['displays'],
    currentDisplay: 0,
    // Local capture generation: changes on peer-confirmed stream boundaries,
    // not frame dimensions. Two monitors may have identical resolutions.
    captureGeneration: 0,
    captureConfirmed: false,
    presentedGeneration: -1,
    remoteWidth: 0,
    remoteHeight: 0,
    remoteX: 0,
    remoteY: 0,
    cursorPositionKnown: false,
    cursorPositionLocal: false,
    cursorEmbedded: false,
    permissions: defaultPermissions(),
    permissionsSeen: unseenPermissions(),
    chat: [] as string[],
    chatLog: [] as ChatEntry[],
    chatUnread: 0,
    clipboard: '',
    clipboardFailures: 0,
    // Toolbar state: input blocking is peer-side and momentary, mute is a
    // local playback flag that never reaches the peer. audioMuted deliberately
    // survives reconnects and session close: it is a tab-level playback
    // preference, so a user who muted noisy audio is not unmuted by a
    // reconnect. Only the mute toggle changes it.
    inputBlocked: false,
    audioMuted: false,
    msgbox: null as SessionMsgBox | null,
    msgboxQueue: [] as SessionMsgBox[],
    msgboxSeq: 0,
    decodePath: '' as DecodePath | '',
    availableCodecs: ['vp9'] as string[],
    qualityStatus: null as QualityStatus | null,
    // Local display preference, independent of peer options and reconnects.
    showQualityMonitor: false,
    displayMode: (readLocalStorage('web-client-display-mode') === 'actual' ? 'actual' : 'fit') as DisplayMode,
    viewerSize: { width: 0, height: 0 },
    resolutionModes: [] as Size[],
    resolutionRequest: null as (Size & { display: number }) | null,
    unconfirmedResolution: null as (Size & { display: number }) | null,
    // Peer option mirror (password/tmppwd intentionally excluded) and global
    // localStorage option mirror.
    settings: {} as Record<string, any>,
    options: {} as Record<string, any>,
    user: null as Record<string, any> | null,
    hasAccessToken: false,
    mfa: emptyMfa(),
    guest: null as GuestState | null,
    connectTab: 'remote' as ConnectTab,
    cursor: { id: '0', x: 0, y: 0, version: 0 } as SessionCursor,
    peersVersion: 0,
    // UI language, shared with the admin panel through localStorage 'lang'.
    lang: resolveLang() as Lang,
  }),
  getters: {
    inSession: (state) => state.phase === 'session',
    connecting: (state) => state.phase === 'connecting',
    captureReady: (state) => state.phase === 'session' && state.captureConfirmed &&
      state.remoteWidth > 0 && state.remoteHeight > 0 &&
      state.presentedGeneration === state.captureGeneration,
    canSendDesktopInput(): boolean {
      return this.captureReady && this.permissions.keyboard
    },
    resolutionUnconfirmed: (state) => state.unconfirmedResolution !== null,
    remoteResolution(state): Size | undefined {
      const display = state.displays[state.currentDisplay]
      if (state.peerInfo?.platform === 'Mac OS') {
        // Only a topology report carries the scale; SwitchDisplay alone
        // cannot confirm a macOS logical mode after a scale change.
        return display && reportedResolution(display, state.peerInfo.platform, display.scale)
      }
      return reportedResolution({ width: state.remoteWidth, height: state.remoteHeight }, state.peerInfo?.platform, display?.scale)
    },
    canChangeResolution: (state): boolean => state.phase === 'session' && state.captureConfirmed && state.permissions.keyboard &&
      !!state.displays[state.currentDisplay] && supportsDisplayResolution(state.peerInfo?.version) &&
      state.resolutionModes.length > 0,
    activeDisplay(state) {
      return state.displays[state.currentDisplay]
    },
  },
  actions: {
    boot() {
      try {
        const hasStorage = typeof localStorage !== 'undefined'
        this.hasAccessToken = hasStorage && !!localStorage.getItem('access_token')
        const raw = hasStorage ? localStorage.getItem('user_info') : null
        this.user = raw ? JSON.parse(raw) : null
      } catch {
        this.hasAccessToken = false
        this.user = null
      }
    },
    beginConnect(id: string) {
      this.resetCapture(false)
      this.phase = 'connecting'
      this.remoteId = id
      this.connectionReady = null
      this.peerInfo = null
      this.displays = []
      this.currentDisplay = 0
      this.viewerSize = { width: 0, height: 0 }
      this.resolutionModes = []
      this.resolutionRequest = null
      this.unconfirmedResolution = null
      this.remoteWidth = 0
      this.remoteHeight = 0
      this.cursorEmbedded = false
      this.permissions = defaultPermissions()
      this.permissionsSeen = unseenPermissions()
      this.chat = []
      this.chatLog = []
      this.chatUnread = 0
      this.clipboard = ''
      this.clipboardFailures = 0
      this.inputBlocked = false
      this.msgbox = null
      this.msgboxQueue = []
      this.decodePath = ''
      this.availableCodecs = ['vp9']
      this.qualityStatus = null
      this.settings = {}
      this.cursor = { id: '0', x: 0, y: 0, version: 0 }
      this.remoteX = 0
      this.remoteY = 0
      this.cursorPositionKnown = false
      this.cursorPositionLocal = false
      // Cursor bitmaps are keyed by peer-assigned ids; keeping them across
      // sessions would let a stale id draw an old cursor in the new session.
      clearCursors()
    },
    closeSession() {
      this.resetCapture(false)
      this.qualityStatus = null
      this.availableCodecs = ['vp9']
      this.phase = 'idle'
      this.connectionReady = null
      this.peerInfo = null
      this.displays = []
      this.currentDisplay = 0
      this.viewerSize = { width: 0, height: 0 }
      this.resolutionModes = []
      this.resolutionRequest = null
      this.unconfirmedResolution = null
      this.remoteWidth = 0
      this.remoteHeight = 0
      this.cursorEmbedded = false
      this.remoteX = 0
      this.remoteY = 0
      this.cursorPositionKnown = false
      this.cursorPositionLocal = false
      clearCursors()
    },
    setPeerInfo(info: PeerInfo) {
      this.peerInfo = info
      this.displays = info.displays || []
      this.currentDisplay = info.current_display || 0
      this.resolutionModes = advertisedResolutions(info.resolutions?.resolutions)
      this.resolutionRequest = null
      this.unconfirmedResolution = null
      this.applyDisplay()
      this.resetCapture(this.remoteWidth > 0 && this.remoteHeight > 0)
      // A login/connecting notice must not block an established session.
      if (this.msgbox?.type === 'connecting') this.dismissMsgbox()
      this.phase = 'session'
    },
    resetCapture(confirmed: boolean) {
      this.captureConfirmed = false
      this.captureGeneration++
      this.presentedGeneration = -1
      this.captureConfirmed = confirmed
    },
    markCapturePresented(generation: number) {
      if (this.captureConfirmed && generation === this.captureGeneration) {
        this.presentedGeneration = generation
      }
    },
    setDisplayMode(mode: DisplayMode) {
      if (mode !== 'fit' && mode !== 'actual') return
      this.displayMode = mode
      writeLocalStorage('web-client-display-mode', mode)
    },
    beginResolutionRequest(size: Size): boolean {
      if (!this.canChangeResolution || this.resolutionRequest ||
          !this.resolutionModes.some(mode => resolutionKey(mode) === resolutionKey(size))) return false
      if (!this.remoteResolution || resolutionKey(size) === resolutionKey(this.remoteResolution)) return false
      this.unconfirmedResolution = null
      this.resolutionRequest = { ...size, display: this.currentDisplay }
      return true
    },
    expireResolutionRequest(request: Size & { display: number }) {
      if (this.resolutionRequest !== request) return
      this.resolutionRequest = null
      this.unconfirmedResolution = request
    },
    confirmResolution() {
      const current = this.remoteResolution
      if (!current) return
      const matches = (request: Size & { display: number }) => request.display === this.currentDisplay &&
        resolutionKey(request) === resolutionKey(current)
      if (this.resolutionRequest && matches(this.resolutionRequest)) this.resolutionRequest = null
      if (this.unconfirmedResolution && matches(this.unconfirmedResolution)) this.unconfirmedResolution = null
    },
    applyDisplay() {
      const display = this.displays[this.currentDisplay]
      if (!display) {
        this.remoteX = this.remoteY = this.remoteWidth = this.remoteHeight = 0
        this.cursorEmbedded = false
        return
      }
      this.remoteX = display.x
      this.remoteY = display.y
      this.remoteWidth = display.width
      this.remoteHeight = display.height
      this.cursorEmbedded = !!display.cursor_embedded
    },
    handleEvent(event: SessionEvent) {
      switch (event.name) {
        case 'available_codecs':
          this.availableCodecs = event.payload
          break
        case 'quality_status':
          this.qualityStatus = event.payload
          break
        case 'connection_ready':
          this.connectionReady = event.payload
          break
        case 'peer_info':
          this.setPeerInfo(event.payload)
          break
        case 'supported_encoding':
          if (this.peerInfo) {
            this.peerInfo = { ...this.peerInfo, encoding: event.payload }
          }
          break
        case 'displays_changed': {
          const previous = this.activeDisplay
          this.displays = event.payload
          const active = this.activeDisplay
          // Topology has no authoritative current_display. Do not select
          // display zero or reuse modes for a different monitor at this index.
          if (!active || (previous && previous.name !== active.name)) {
            // The old capture target no longer identifies a monitor. Keep
            // input disabled until a new SwitchDisplay confirms the target.
            this.resetCapture(false)
            this.currentDisplay = -1
            this.resolutionModes = []
            this.resolutionRequest = null
            this.unconfirmedResolution = null
            this.applyDisplay()
          } else {
            // Topology snapshots do not carry the capture service's cursor
            // embedding state; preserve it until a SwitchDisplay says otherwise.
            const embedded = this.cursorEmbedded
            // Topology and video travel on separate peer channels. A changed
            // active rectangle is not a stream boundary; wait for SwitchDisplay
            // (which travels with video and resets the decoder).
            if (active.x !== this.remoteX || active.y !== this.remoteY ||
                active.width !== this.remoteWidth || active.height !== this.remoteHeight) {
              this.resetCapture(false)
            }
            this.applyDisplay()
            this.cursorEmbedded = embedded
          }
          this.cursorPositionKnown = false
          this.cursorPositionLocal = false
          this.confirmResolution()
          break
        }
        case 'switch_display': {
          const changedDisplay = this.currentDisplay !== event.payload.display
          if (changedDisplay) {
            this.resolutionRequest = null
            this.unconfirmedResolution = null
          }
          if (changedDisplay || event.payload.resolutions) {
            this.resolutionModes = advertisedResolutions(event.payload.resolutions?.resolutions)
          }
          this.currentDisplay = event.payload.display
          this.cursorPositionKnown = false
          this.cursorPositionLocal = false
          this.remoteX = event.payload.x ?? this.activeDisplay?.x ?? 0
          this.remoteY = event.payload.y ?? this.activeDisplay?.y ?? 0
          if (event.payload.width && event.payload.height) {
            this.remoteWidth = event.payload.width
            this.remoteHeight = event.payload.height
          } else {
            this.applyDisplay()
          }
          this.cursorEmbedded = !!event.payload.cursor_embedded
          const display = this.activeDisplay
          if (display && this.peerInfo?.platform !== 'Mac OS' && event.payload.width && event.payload.height) {
            this.displays[this.currentDisplay] = { ...display, x: this.remoteX, y: this.remoteY,
              width: this.remoteWidth, height: this.remoteHeight, cursor_embedded: this.cursorEmbedded }
          }
          // Connection has reset its decoder before delivering this event.
          this.resetCapture(this.remoteWidth > 0 && this.remoteHeight > 0)
          if (this.peerInfo?.platform !== 'Mac OS') this.confirmResolution()
          break
        }
        case 'permission':
          if (event.payload.keyboard !== undefined) {
            this.permissions.keyboard = event.payload.keyboard
            this.permissionsSeen.keyboard = true
            if (!event.payload.keyboard && this.resolutionRequest) {
              this.unconfirmedResolution = this.resolutionRequest
              this.resolutionRequest = null
            }
          }
          if (event.payload.clipboard !== undefined) {
            this.permissions.clipboard = event.payload.clipboard
            this.permissionsSeen.clipboard = true
          }
          if (event.payload.audio !== undefined) {
            this.permissions.audio = event.payload.audio
            this.permissionsSeen.audio = true
          }
          break
        case 'cursor_data':
          // Bitmap colors are cached outside Pinia; only metadata is reactive.
          this.cursor.id = event.payload.id
          this.cursor.version++
          break
        case 'cursor_id':
          this.cursor.id = event.payload.id
          break
        case 'cursor_position':
          this.cursor.x = event.payload.x
          this.cursor.y = event.payload.y
          this.cursorPositionKnown = true
          this.cursorPositionLocal = false
          break
        case 'clipboard':
          this.clipboard = event.payload
          break
        case 'chat_client_mode':
          // The core has no outbound echo: `chat` stays inbound-only, while
          // the transcript records our own sent messages separately.
          this.chat.push(event.payload)
          this.chatLog.push({ text: event.payload, at: Date.now(), direction: 'in' })
          this.chatUnread++
          break
      }
    },
    pushMsgbox(msg: MsgBoxInput, autoDismissMs = 0) {
      const entry: SessionMsgBox = {
        id: ++this.msgboxSeq,
        type: msg.type,
        title: msg.title,
        text: msg.text,
        hasRetry: !!msg.hasRetry,
      }
      // A connecting notice is transient: any newer message replaces it.
      if (this.msgbox && this.msgbox.type === 'connecting') {
        this.msgbox = entry
      } else if (!this.msgbox) {
        this.msgbox = entry
      } else {
        this.msgboxQueue.push(entry)
      }
      if (entry.type === 'input-password' || entry.type === 're-input-password') {
        this.phase = 'password'
      } else if (entry.type === 'connecting') {
        this.phase = 'connecting'
      } else if (entry.type === 'error') {
        this.phase = 'error'
      }
      if (entry.type === 'success' && autoDismissMs > 0) {
        setTimeout(() => this.dismissMsgbox(entry.id), autoDismissMs)
      }
    },
    dismissMsgbox(id?: number) {
      if (!this.msgbox) return
      if (id !== undefined && this.msgbox.id !== id) {
        this.msgboxQueue = this.msgboxQueue.filter((entry) => entry.id !== id)
        return
      }
      const closed = this.msgbox
      this.msgbox = this.msgboxQueue.shift() ?? null
      if (closed.type === 'error' && !closed.hasRetry) {
        this.phase = 'idle'
      } else if (closed.type === 'input-password' || closed.type === 're-input-password') {
        this.phase = 'connecting'
      }
      if (this.msgbox) {
        if (this.msgbox.type === 'input-password' || this.msgbox.type === 're-input-password') {
          this.phase = 'password'
        } else if (this.msgbox.type === 'connecting') {
          this.phase = 'connecting'
        } else if (this.msgbox.type === 'error') {
          this.phase = 'error'
        }
      }
    },
    recordLocalCursorPosition(position: { x: number; y: number }) {
      // RustDesk deliberately excludes the originating client from its own
      // cursor-position broadcasts. Preserve the last absolute move locally.
      this.cursor.x = position.x
      this.cursor.y = position.y
      this.cursorPositionKnown = true
      this.cursorPositionLocal = true
    },
    setDecodePath(path: DecodePath) {
      this.decodePath = path
    },
    recordOutgoingChat(text: string) {
      const value = text.trim()
      if (!value) return
      // No unread count: the sender already knows what they sent.
      this.chatLog.push({ text: value, at: Date.now(), direction: 'out' })
    },
    markChatRead() {
      this.chatUnread = 0
    },
    toggleInputBlocked() {
      this.inputBlocked = !this.inputBlocked
    },
    toggleAudioMute() {
      this.audioMuted = !this.audioMuted
    },
    recordClipboardFailure() {
      this.clipboardFailures++
    },
    setSettings(options: Record<string, any>) {
      const safe: Record<string, any> = {}
      for (const [name, value] of Object.entries(options || {})) {
        if (name === 'password' || name === 'tmppwd') continue
        safe[name] = value
      }
      this.settings = safe
    },
    setSetting(name: string, value: any) {
      if (value === undefined) {
        delete this.settings[name]
      } else {
        this.settings[name] = value
      }
    },
    setOption(name: string, value: any) {
      if (name === 'access_token') {
        this.hasAccessToken = !!value
        return
      }
      this.options[name] = value
    },
    forgetPeer() {
      this.peersVersion++
    },
    setConnectTab(tab: ConnectTab) {
      this.connectTab = tab
    },
    setLang(lang: Lang) {
      this.lang = lang
      persistLang(lang)
    },
    signedIn(user: Record<string, any>) {
      this.user = user
      this.hasAccessToken = true
    },
    signedOut() {
      this.user = null
      this.hasAccessToken = false
    },
    openMfa() {
      this.mfa = { open: true, busy: false, error: '', terminal: false }
    },
    mfaBusy() {
      this.mfa.busy = true
      this.mfa.error = ''
    },
    mfaRetryable(message: string) {
      this.mfa.busy = false
      this.mfa.error = message
    },
    // The challenge is dead once the server reports blocked/expired: retire it
    // immediately instead of waiting for the user to press Cancel.
    mfaTerminal(message: string) {
      this.mfa.busy = false
      this.mfa.terminal = true
      this.mfa.error = message
      clearChallenge()
    },
    closeMfa() {
      clearChallenge()
      this.mfa = emptyMfa()
    },
    mfaSucceeded(user: Record<string, any>) {
      this.signedIn(user)
      this.closeMfa()
    },
    enterGuest(remoteId: string) {
      this.guest = { remoteId }
    },
    leaveGuest() {
      this.guest = null
    },
  },
})
