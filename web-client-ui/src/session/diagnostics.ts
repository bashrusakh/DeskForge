// Pure diagnostics recorder and report schema. Browser access, timers and
// session wiring stay in the controller; tests inject clock, capture,
// transport stats, profile actions and download.
import { iceCandidateType, type TransportRoute } from '@core/transport-route'
import type { TransportStats } from '@core/transport-stats'
import { isPresentationPath, type PresentationPath } from '@core/quality-monitor'
import { isCanvasSurface, type CanvasSurface } from '@core/frame-sink'

export type DiagnosticsMode = 'session' | 'profile-sweep'
export type DiagnosticsStopReason = 'completed' | 'stopped' | 'session-ended'

export const DIAGNOSTICS_SCHEMA = 'deskforge.webclient.diagnostics'
export const DIAGNOSTICS_VERSION = 1
export const DIAGNOSTICS_SESSION_DURATION_MS = 60_000
export const DIAGNOSTICS_PROFILE_SLOT_MS = 20_000
export const DIAGNOSTICS_PROFILE_SWEEP = ['low', 'balanced', 'smooth', 'best'] as const
export const DIAGNOSTICS_SAMPLE_INTERVAL_MS = 1_000
const SAMPLE_TOLERANCE_MS = 100

export interface DiagnosticsEnvironment {
  userAgent: string | null
  platform: string | null
  language: string | null
  timezone: string | null
  viewport: { width: number; height: number } | null
  screen: { width: number; height: number } | null
  devicePixelRatio: number | null
  secureContext: boolean
  hardwareConcurrency: number | null
  deviceMemory: number | null
  webCodecsAvailable: boolean
}

export interface DiagnosticsPeerEncoding {
  h264: boolean
  h265: boolean
  vp8: boolean
  av1: boolean
  i444: {
    vp8: boolean
    vp9: boolean
    av1: boolean
    h264: boolean
    h265: boolean
  } | null
}

export interface DiagnosticsPeerSummary {
  version: string | null
  platform: string | null
  encoding: DiagnosticsPeerEncoding | null
}

export interface DiagnosticsConnectionSummary {
  secure: boolean | null
  direct: boolean | null
  route: TransportRoute | null
}

export interface DiagnosticsRemoteGeometry {
  x: number
  y: number
  width: number
  height: number
}

export interface DiagnosticsViewerGeometry {
  width: number
  height: number
}

export const DIAGNOSTICS_NOTICE_TYPES = [
  'error',
  'input-password',
  're-input-password',
  'connecting',
  'success',
] as const

export type DiagnosticsNoticeType = (typeof DIAGNOSTICS_NOTICE_TYPES)[number] | 'other'

export interface DiagnosticsNotice {
  type: DiagnosticsNoticeType
}

export interface DiagnosticsSessionSummary {
  peer: DiagnosticsPeerSummary | null
  connection: DiagnosticsConnectionSummary
  decodePath: string | null
  imageQuality: string | null
  codecPreference: string | null
  displayMode: string | null
  remote: DiagnosticsRemoteGeometry
  viewer: DiagnosticsViewerGeometry
  availableCodecs: string[]
}

export interface DiagnosticsSampleState {
  codec: string | null
  decodedFps: number | null
  presentedFps: number | null
  videoKbps: number | null
  delayMs: number | null
  targetKbps: number | null
  maxDecodeQueueSize: number | null
  droppedFrames: number | null
  workerCoalescedFrames: number | null
  mainCoalescedFrames: number | null
  drawAvgMs: number | null
  drawMaxMs: number | null
  rafWaitAvgMs: number | null
  rafWaitMaxMs: number | null
  presentationPath: PresentationPath | null
  presentationSurface: CanvasSurface | null
  canvasWidth: number | null
  canvasHeight: number | null
  inputToPresentAvgMs: number | null
  inputToPresentMaxMs: number | null
  inputToPresentSamples: number | null
  frameGapAvgMs: number | null
  frameGapMaxMs: number | null
  inputMessagesSent: number | null
  sendBufferedMaxBytes: number | null
  imageQuality: string | null
  requestedFps: number | null
  codecPreference: string | null
  displayMode: string | null
  remote: DiagnosticsRemoteGeometry
  viewer: DiagnosticsViewerGeometry
  captureReady: boolean
  visibilityState: string | null
  focused: boolean
  route: TransportRoute | null
  secure: boolean | null
  direct: boolean | null
  decodePath: string | null
  msgbox: DiagnosticsNotice | null
}

export interface DiagnosticsSample extends DiagnosticsSampleState {
  tMs: number
  at: string
  transportStats: TransportStats | null
}

export type DiagnosticsEvent =
  | { tMs: number; at: string; type: 'start'; mode: DiagnosticsMode }
  | { tMs: number; at: string; type: 'stop'; reason: DiagnosticsStopReason }
  | { tMs: number; at: string; type: 'profile-change'; profile: string }
  | { tMs: number; at: string; type: 'profile-restore'; profile: string }
  | { tMs: number; at: string; type: 'route-change'; route: TransportRoute | null; secure: boolean | null; direct: boolean | null }
  | { tMs: number; at: string; type: 'decode-path-change'; decodePath: string | null }
  | { tMs: number; at: string; type: 'visibility-change'; visibilityState: string | null; focused: boolean }
  | { tMs: number; at: string; type: 'msgbox-change'; msgbox: DiagnosticsNotice | null }

export interface DiagnosticsReport {
  schema: typeof DIAGNOSTICS_SCHEMA
  version: typeof DIAGNOSTICS_VERSION
  mode: DiagnosticsMode
  startedAt: string
  endedAt: string
  durationMs: number
  stopReason: DiagnosticsStopReason
  environment: DiagnosticsEnvironment
  session: DiagnosticsSessionSummary
  samples: DiagnosticsSample[]
  events: DiagnosticsEvent[]
}

export interface DiagnosticsCapture {
  environment(): DiagnosticsEnvironment
  session(): DiagnosticsSessionSummary
  sample(): DiagnosticsSampleState
}

export interface DiagnosticsClock {
  monotonic(): number
  wall(): number
}

export interface DiagnosticsProfileActions {
  current(): string | undefined
  set(profile: string): void
}

export interface DiagnosticsDependencies {
  clock: DiagnosticsClock
  capture: DiagnosticsCapture
  transportStats: () => Promise<TransportStats | null>
  download: (report: DiagnosticsReport, filename: string) => void
  profiles: DiagnosticsProfileActions
}

function isQualityProfile(value: string | undefined): value is (typeof DIAGNOSTICS_PROFILE_SWEEP)[number] {
  return typeof value === 'string' && (DIAGNOSTICS_PROFILE_SWEEP as readonly string[]).includes(value)
}

export function sanitizeTransportRoute(route: TransportRoute | null | undefined): TransportRoute | null {
  if (!route || typeof route !== 'object') return null
  if (route.transport === 'direct') {
    return {
      transport: 'direct',
      local: iceCandidateType(route.local),
      remote: iceCandidateType(route.remote),
    }
  }
  if (route.transport === 'relay') {
    const result: Extract<TransportRoute, { transport: 'relay' }> = { transport: 'relay' }
    if (route.local !== undefined) result.local = iceCandidateType(route.local)
    if (route.remote !== undefined) result.remote = iceCandidateType(route.remote)
    return result
  }
  return null
}

export function classifyNoticeType(value: unknown): DiagnosticsNoticeType {
  return typeof value === 'string' && (DIAGNOSTICS_NOTICE_TYPES as readonly string[]).includes(value)
    ? value as DiagnosticsNoticeType
    : 'other'
}

export function sanitizeNotice(notice: { type?: unknown } | null | undefined): DiagnosticsNotice | null {
  if (!notice || typeof notice !== 'object') return null
  return { type: classifyNoticeType(notice.type) }
}

function nonNegativeFinite(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : null
}

function nonNegativeInteger(value: unknown): number | null {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : null
}

function positiveInteger(value: unknown): number | null {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : null
}

export function sanitizePresentationPath(value: unknown): PresentationPath | null {
  return isPresentationPath(value) ? value : null
}

export function sanitizePresentationSurface(value: unknown): CanvasSurface | null {
  return isCanvasSurface(value) ? value : null
}

function routeKey(route: TransportRoute | null, secure: boolean | null, direct: boolean | null): string {
  return JSON.stringify({ route, secure, direct })
}

export function diagnosticsFilename(report: Pick<DiagnosticsReport, 'mode' | 'startedAt'>): string {
  return `deskforge-diagnostics-${report.mode}-${report.startedAt.replace(/[:.]/g, '-')}.json`
}

export class DiagnosticsRecorder {
  private active = false
  private mode: DiagnosticsMode | null = null
  private startedAt = ''
  private startedMonotonic = 0
  private durationMs = 0
  private samples: DiagnosticsSample[] = []
  private events: DiagnosticsEvent[] = []
  private environment: DiagnosticsEnvironment | null = null
  private session: DiagnosticsSessionSummary | null = null
  private nextSampleAt = 0
  private profileIndex = -1
  private activeProfile: string | null = null
  private originalProfile: string | null = null
  private lastRoute = ''
  private lastDecodePath: string | null = null
  private lastImageQuality: string | null = null
  private lastVisibility: string | null = null
  private lastMsgbox = ''
  private hasSample = false
  private statsPending = false
  private run = 0
  private lastReport: DiagnosticsReport | null = null

  constructor(private readonly deps: DiagnosticsDependencies) {}

  get isActive(): boolean {
    return this.active
  }

  get currentMode(): DiagnosticsMode | null {
    return this.mode
  }

  get currentProfile(): string | null {
    return this.activeProfile
  }

  get hasLastReport(): boolean {
    return this.lastReport !== null
  }

  remainingMs(): number {
    if (!this.active) return 0
    return Math.max(0, this.durationMs - this.elapsed())
  }

  async start(mode: DiagnosticsMode): Promise<void> {
    if (this.active) return
    const now = this.deps.clock.monotonic()
    const startedAt = this.iso(this.deps.clock.wall())
    const environment = this.deps.capture.environment()
    const session = this.deps.capture.session()
    this.run++
    this.mode = mode
    this.active = true
    this.statsPending = false
    this.startedMonotonic = now
    this.startedAt = startedAt
    this.durationMs = mode === 'profile-sweep'
      ? DIAGNOSTICS_PROFILE_SWEEP.length * DIAGNOSTICS_PROFILE_SLOT_MS
      : DIAGNOSTICS_SESSION_DURATION_MS
    this.environment = environment
    this.session = session
    this.samples = []
    this.events = [{ tMs: 0, at: startedAt, type: 'start', mode }]
    this.nextSampleAt = DIAGNOSTICS_SAMPLE_INTERVAL_MS
    this.profileIndex = -1
    this.activeProfile = null
    this.originalProfile = null
    this.hasSample = false
    this.lastRoute = ''
    this.lastDecodePath = null
    this.lastImageQuality = null
    this.lastVisibility = null
    this.lastMsgbox = ''
    if (mode === 'profile-sweep') {
      const current = this.deps.profiles.current()
      this.originalProfile = isQualityProfile(current) ? current : 'balanced'
      this.applyProfile(0)
    }
    this.captureSample()
  }

  async poll(): Promise<void> {
    if (!this.active) return
    const elapsed = this.elapsed()
    if (elapsed >= this.durationMs) {
      this.stop('completed')
      return
    }
    if (this.mode === 'profile-sweep') this.updateProfile(elapsed)
    if (elapsed + SAMPLE_TOLERANCE_MS < this.nextSampleAt) return
    const grid = Math.max(elapsed, this.nextSampleAt)
    this.nextSampleAt = (Math.floor(grid / DIAGNOSTICS_SAMPLE_INTERVAL_MS) + 1) * DIAGNOSTICS_SAMPLE_INTERVAL_MS
    this.captureSample()
  }

  notifyVisibilityChange(): void {
    if (!this.active || !this.hasSample) return
    const state = this.deps.capture.sample()
    const visibilityState = state.visibilityState ?? null
    if (visibilityState === this.lastVisibility) return
    const tMs = this.tMs()
    this.events.push({
      tMs,
      at: this.iso(this.deps.clock.wall()),
      type: 'visibility-change',
      visibilityState,
      focused: state.focused === true,
    })
    this.lastVisibility = visibilityState
  }

  stop(reason: DiagnosticsStopReason = 'stopped'): DiagnosticsReport | null {
    if (!this.active || !this.mode) return null
    const mode = this.mode
    const durationMs = this.tMs()
    const at = this.iso(this.deps.clock.wall())
    this.run++
    if (mode === 'profile-sweep') {
      const profile = this.originalProfile ?? 'balanced'
      this.setProfile(profile)
      this.events.push({ tMs: durationMs, at, type: 'profile-restore', profile })
    }
    this.events.push({ tMs: durationMs, at, type: 'stop', reason })
    const report: DiagnosticsReport = {
      schema: DIAGNOSTICS_SCHEMA,
      version: DIAGNOSTICS_VERSION,
      mode,
      startedAt: this.startedAt,
      endedAt: at,
      durationMs,
      stopReason: reason,
      environment: this.environment as DiagnosticsEnvironment,
      session: this.session as DiagnosticsSessionSummary,
      samples: this.samples.slice(),
      events: this.events.slice(),
    }
    this.active = false
    this.statsPending = false
    this.mode = null
    this.activeProfile = null
    this.profileIndex = -1
    this.lastReport = report
    this.tryDownload(report)
    return report
  }

  downloadLast(): boolean {
    if (!this.lastReport) return false
    return this.tryDownload(this.lastReport)
  }

  private tryDownload(report: DiagnosticsReport): boolean {
    try {
      this.deps.download(report, diagnosticsFilename(report))
      return true
    } catch (error) {
      console.warn('[DeskForge] diagnostics download failed', error)
      return false
    }
  }

  private elapsed(): number {
    return Math.max(0, this.deps.clock.monotonic() - this.startedMonotonic)
  }

  private tMs(): number {
    return Math.max(0, Math.round(this.elapsed()))
  }

  private iso(wallMs: number): string {
    return new Date(wallMs).toISOString()
  }

  private applyProfile(index: number): void {
    const profile = DIAGNOSTICS_PROFILE_SWEEP[index]
    this.profileIndex = index
    this.activeProfile = profile
    this.setProfile(profile)
    this.recordProfileChange(profile, this.tMs(), this.iso(this.deps.clock.wall()))
  }

  private recordProfileChange(profile: string, tMs: number, at: string): void {
    this.lastImageQuality = profile
    this.events.push({ tMs, at, type: 'profile-change', profile })
  }

  private updateProfile(elapsed: number): void {
    const index = Math.min(
      DIAGNOSTICS_PROFILE_SWEEP.length - 1,
      Math.floor(elapsed / DIAGNOSTICS_PROFILE_SLOT_MS),
    )
    if (index === this.profileIndex) return
    this.applyProfile(index)
  }

  private setProfile(profile: string): void {
    try {
      this.deps.profiles.set(profile)
    } catch {
      // Recording continues even if the peer session can no longer apply it.
    }
  }

  private captureSample(): void {
    if (!this.active) return
    const run = this.run
    const tMs = this.tMs()
    const at = this.iso(this.deps.clock.wall())
    const state = this.deps.capture.sample()
    const sample: DiagnosticsSample = {
      tMs,
      at,
      codec: state.codec ?? null,
      decodedFps: state.decodedFps ?? null,
      presentedFps: state.presentedFps ?? null,
      videoKbps: state.videoKbps ?? null,
      delayMs: state.delayMs ?? null,
      targetKbps: state.targetKbps ?? null,
      maxDecodeQueueSize: state.maxDecodeQueueSize ?? null,
      droppedFrames: state.droppedFrames ?? null,
      workerCoalescedFrames: nonNegativeInteger(state.workerCoalescedFrames),
      mainCoalescedFrames: nonNegativeInteger(state.mainCoalescedFrames),
      drawAvgMs: nonNegativeFinite(state.drawAvgMs),
      drawMaxMs: nonNegativeFinite(state.drawMaxMs),
      rafWaitAvgMs: nonNegativeFinite(state.rafWaitAvgMs),
      rafWaitMaxMs: nonNegativeFinite(state.rafWaitMaxMs),
      presentationPath: sanitizePresentationPath(state.presentationPath),
      presentationSurface: sanitizePresentationSurface(state.presentationSurface),
      canvasWidth: nonNegativeInteger(state.canvasWidth),
      canvasHeight: nonNegativeInteger(state.canvasHeight),
      inputToPresentAvgMs: nonNegativeFinite(state.inputToPresentAvgMs),
      inputToPresentMaxMs: nonNegativeFinite(state.inputToPresentMaxMs),
      inputToPresentSamples: nonNegativeInteger(state.inputToPresentSamples),
      frameGapAvgMs: nonNegativeFinite(state.frameGapAvgMs),
      frameGapMaxMs: nonNegativeFinite(state.frameGapMaxMs),
      inputMessagesSent: nonNegativeInteger(state.inputMessagesSent),
      sendBufferedMaxBytes: nonNegativeFinite(state.sendBufferedMaxBytes),
      imageQuality: state.imageQuality ?? null,
      requestedFps: positiveInteger(state.requestedFps),
      codecPreference: state.codecPreference ?? null,
      displayMode: state.displayMode ?? null,
      remote: {
        x: state.remote.x,
        y: state.remote.y,
        width: state.remote.width,
        height: state.remote.height,
      },
      viewer: { width: state.viewer.width, height: state.viewer.height },
      captureReady: state.captureReady === true,
      visibilityState: state.visibilityState ?? null,
      focused: state.focused === true,
      route: sanitizeTransportRoute(state.route),
      secure: state.secure ?? null,
      direct: state.direct ?? null,
      decodePath: state.decodePath ?? null,
      msgbox: sanitizeNotice(state.msgbox),
      transportStats: null,
    }
    this.samples.push(sample)
    // Observe state at capture time so async transport stats cannot reorder
    // later visibility events behind an older sample.
    this.observe(sample, tMs, at)
    this.requestTransportStats(sample, run)
  }

  private requestTransportStats(sample: DiagnosticsSample, run: number): void {
    if (this.statsPending) return
    this.statsPending = true
    let request: Promise<TransportStats | null>
    try {
      request = Promise.resolve(this.deps.transportStats())
    } catch {
      request = Promise.resolve(null)
    }
    void request.then(
      (stats) => {
        if (!this.active || this.run !== run) return
        sample.transportStats = stats ?? null
        this.statsPending = false
      },
      () => {
        if (!this.active || this.run !== run) return
        this.statsPending = false
      },
    )
  }

  private observe(sample: DiagnosticsSample, tMs: number, at: string): void {
    const route = routeKey(sample.route, sample.secure, sample.direct)
    const imageQuality = sample.imageQuality ?? 'unknown'
    const msgbox = JSON.stringify(sample.msgbox)
    if (this.hasSample) {
      if (route !== this.lastRoute) {
        this.events.push({
          tMs,
          at,
          type: 'route-change',
          route: sample.route,
          secure: sample.secure,
          direct: sample.direct,
        })
      }
      if (sample.decodePath !== this.lastDecodePath) {
        this.events.push({ tMs, at, type: 'decode-path-change', decodePath: sample.decodePath })
      }
      if (imageQuality !== this.lastImageQuality) {
        this.recordProfileChange(imageQuality, tMs, at)
      }
      if (sample.visibilityState !== this.lastVisibility) {
        this.events.push({
          tMs,
          at,
          type: 'visibility-change',
          visibilityState: sample.visibilityState,
          focused: sample.focused,
        })
      }
      if (msgbox !== this.lastMsgbox) {
        this.events.push({ tMs, at, type: 'msgbox-change', msgbox: sample.msgbox })
      }
    }
    this.hasSample = true
    this.lastRoute = route
    this.lastDecodePath = sample.decodePath
    this.lastImageQuality = imageQuality
    this.lastVisibility = sample.visibilityState
    this.lastMsgbox = msgbox
  }
}
