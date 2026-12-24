// Browser wiring for the diagnostics recorder: captures the session store,
// queries WebRTC stats only while recording and downloads local JSON files.
import { reactive } from 'vue'
import type { PeerInfo } from '@core/message'
import { qualityProfile } from '@core/quality-profile'
import { CODEC_PREFERENCE, peerSupportsCodec } from '@core/webcodecs'
import { useSessionStore } from '../store/session'
import { remoteSession } from './remote-session'
import {
  DiagnosticsRecorder,
  sanitizeNotice,
  sanitizeTransportRoute,
  type DiagnosticsEnvironment,
  type DiagnosticsMode,
  type DiagnosticsNotice,
  type DiagnosticsPeerSummary,
  type DiagnosticsReport,
  type DiagnosticsSampleState,
  type DiagnosticsSessionSummary,
} from './diagnostics'

type SessionStore = ReturnType<typeof useSessionStore>

export interface DiagnosticsUiState {
  active: boolean
  mode: DiagnosticsMode | null
  remainingMs: number
  profile: string | null
  hasLastReport: boolean
}

function positiveNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : null
}

function captureEnvironment(): DiagnosticsEnvironment {
  const nav = navigator as Navigator & { deviceMemory?: unknown }
  let timezone: string | null = null
  try {
    timezone = Intl.DateTimeFormat().resolvedOptions().timeZone || null
  } catch {
    timezone = null
  }
  const hasWindow = typeof window !== 'undefined'
  const viewport = hasWindow ? { width: window.innerWidth, height: window.innerHeight } : null
  const screen = hasWindow && window.screen
    ? { width: window.screen.width, height: window.screen.height }
    : null
  return {
    userAgent: typeof nav.userAgent === 'string' && nav.userAgent ? nav.userAgent : null,
    platform: typeof nav.platform === 'string' && nav.platform ? nav.platform : null,
    language: typeof nav.language === 'string' && nav.language ? nav.language : null,
    timezone,
    viewport,
    screen,
    devicePixelRatio: hasWindow ? positiveNumber(window.devicePixelRatio) : null,
    secureContext: !!globalThis.isSecureContext,
    hardwareConcurrency: positiveNumber(nav.hardwareConcurrency),
    deviceMemory: positiveNumber(nav.deviceMemory),
    webCodecsAvailable: typeof globalThis.VideoDecoder === 'function',
  }
}

function capturePeer(peer: PeerInfo | null): DiagnosticsPeerSummary | null {
  if (!peer) return null
  const encoding = peer.encoding
  return {
    version: peer.version || null,
    platform: peer.platform || null,
    encoding: encoding ? {
      h264: !!encoding.h264,
      h265: !!encoding.h265,
      vp8: !!encoding.vp8,
      av1: !!encoding.av1,
      i444: encoding.i444 ? {
        vp8: !!encoding.i444.vp8,
        vp9: !!encoding.i444.vp9,
        av1: !!encoding.i444.av1,
        h264: !!encoding.i444.h264,
        h265: !!encoding.i444.h265,
      } : null,
    } : null,
  }
}

export function currentImageQuality(store: SessionStore): string {
  const live = remoteSession.getImageQuality()
  if (typeof live === 'string' && live) return live
  const value = store.settings['image-quality']
  return typeof value === 'string' && value ? value : 'balanced'
}

export function currentCodecPreference(store: SessionStore): string {
  const value = store.settings['codec-preference']
  if (typeof value !== 'string' || !value) return 'auto'
  if (CODEC_PREFERENCE.includes(value) && !peerSupportsCodec(store.peerInfo?.encoding, value)) return 'auto'
  return value
}

function captureSession(store: SessionStore): DiagnosticsSessionSummary {
  const ready = store.connectionReady
  return {
    peer: capturePeer(store.peerInfo),
    connection: {
      secure: ready ? ready.secure : null,
      direct: ready ? ready.direct : null,
      route: sanitizeTransportRoute(ready?.route),
    },
    decodePath: store.decodePath || null,
    imageQuality: currentImageQuality(store),
    codecPreference: currentCodecPreference(store),
    displayMode: store.displayMode || null,
    remote: { x: store.remoteX, y: store.remoteY, width: store.remoteWidth, height: store.remoteHeight },
    viewer: { width: store.viewerSize.width, height: store.viewerSize.height },
    availableCodecs: Array.isArray(store.availableCodecs) ? [...store.availableCodecs] : [],
  }
}

function captureNotice(store: SessionStore): DiagnosticsNotice | null {
  return sanitizeNotice(store.msgbox)
}

function captureSample(store: SessionStore): DiagnosticsSampleState {
  const quality = store.qualityStatus
  const ready = store.connectionReady
  const visibilityState = typeof document !== 'undefined' && typeof document.visibilityState === 'string'
    ? document.visibilityState
    : null
  const focused = typeof document !== 'undefined' && typeof document.hasFocus === 'function'
    ? document.hasFocus()
    : false
  return {
    codec: quality ? quality.codec ?? null : null,
    decodedFps: quality?.decodedFps ?? null,
    presentedFps: quality?.presentedFps ?? null,
    videoKbps: quality?.videoKbps ?? null,
    delayMs: quality?.delayMs ?? null,
    targetKbps: quality?.targetKbps ?? null,
    maxDecodeQueueSize: quality?.maxDecodeQueueSize ?? null,
    droppedFrames: quality?.droppedFrames ?? null,
    workerCoalescedFrames: quality?.workerCoalescedFrames ?? null,
    mainCoalescedFrames: quality?.mainCoalescedFrames ?? null,
    drawAvgMs: quality?.drawAvgMs ?? null,
    drawMaxMs: quality?.drawMaxMs ?? null,
    rafWaitAvgMs: quality?.rafWaitAvgMs ?? null,
    rafWaitMaxMs: quality?.rafWaitMaxMs ?? null,
    presentationPath: quality?.presentationPath ?? null,
    presentationSurface: quality?.presentationSurface ?? null,
    canvasWidth: quality?.canvasWidth ?? null,
    canvasHeight: quality?.canvasHeight ?? null,
    inputToPresentAvgMs: quality?.inputToPresentAvgMs ?? null,
    inputToPresentMaxMs: quality?.inputToPresentMaxMs ?? null,
    inputToPresentSamples: quality?.inputToPresentSamples ?? null,
    frameGapAvgMs: quality?.frameGapAvgMs ?? null,
    frameGapMaxMs: quality?.frameGapMaxMs ?? null,
    inputMessagesSent: quality?.inputMessagesSent ?? null,
    sendBufferedMaxBytes: quality?.sendBufferedMaxBytes ?? null,
    imageQuality: currentImageQuality(store),
    requestedFps: qualityProfile(currentImageQuality(store))?.fps ?? null,
    codecPreference: currentCodecPreference(store),
    displayMode: store.displayMode || null,
    remote: { x: store.remoteX, y: store.remoteY, width: store.remoteWidth, height: store.remoteHeight },
    viewer: { width: store.viewerSize.width, height: store.viewerSize.height },
    captureReady: store.captureReady,
    visibilityState,
    focused,
    route: sanitizeTransportRoute(ready?.route),
    secure: ready ? ready.secure : null,
    direct: ready ? ready.direct : null,
    decodePath: store.decodePath || null,
    msgbox: captureNotice(store),
  }
}

function downloadReport(report: DiagnosticsReport, filename: string): void {
  const blob = new Blob([JSON.stringify(report, null, 2) + '\n'], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  anchor.rel = 'noopener'
  anchor.style.display = 'none'
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

class DiagnosticsController {
  readonly state = reactive<DiagnosticsUiState>({
    active: false,
    mode: null,
    remainingMs: 0,
    profile: null,
    hasLastReport: false,
  })

  private readonly recorder = new DiagnosticsRecorder({
    clock: { monotonic: () => performance.now(), wall: () => Date.now() },
    capture: {
      environment: () => captureEnvironment(),
      session: () => captureSession(useSessionStore()),
      sample: () => captureSample(useSessionStore()),
    },
    transportStats: () => remoteSession.getTransportStats(),
    download: downloadReport,
    profiles: {
      current: () => remoteSession.getImageQuality() || 'balanced',
      set: (profile) => remoteSession.setImageQuality(profile, false),
    },
  })

  private timer: ReturnType<typeof setInterval> | undefined

  constructor() {
    remoteSession.onSessionEnd(() => this.handleSessionEnd())
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', this.onVisibilityChange)
    }
  }

  async start(mode: DiagnosticsMode): Promise<void> {
    if (this.recorder.isActive) return
    const pending = this.recorder.start(mode)
    this.sync()
    if (this.recorder.isActive) this.ensureTimer()
    try {
      await pending
    } catch (error) {
      console.warn('[DeskForge] diagnostics recording failed', error)
    } finally {
      this.sync()
    }
  }

  stop(): void {
    try {
      this.recorder.stop('stopped')
    } finally {
      this.sync()
    }
  }

  downloadLast(): boolean {
    return this.recorder.downloadLast()
  }

  handleSessionEnd(): void {
    if (!this.recorder.isActive) return
    try {
      this.recorder.stop('session-ended')
    } finally {
      this.sync()
    }
  }

  private readonly onVisibilityChange = (): void => {
    if (this.recorder.isActive) this.recorder.notifyVisibilityChange()
  }

  private ensureTimer(): void {
    if (this.timer !== undefined) return
    this.timer = setInterval(() => {
      this.sync()
      void this.recorder.poll()
        .catch((error) => console.warn('[DeskForge] diagnostics sampling failed', error))
        .finally(() => this.sync())
    }, 1000)
  }

  private clearTimer(): void {
    if (this.timer === undefined) return
    clearInterval(this.timer)
    this.timer = undefined
  }

  private sync(): void {
    const active = this.recorder.isActive
    this.state.active = active
    this.state.mode = active ? this.recorder.currentMode : null
    this.state.remainingMs = active ? this.recorder.remainingMs() : 0
    this.state.profile = active ? this.recorder.currentProfile : null
    this.state.hasLastReport = this.recorder.hasLastReport
    if (!active) this.clearTimer()
  }
}

export const diagnostics = new DiagnosticsController()
