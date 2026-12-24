// Session-local statistics sampled on the existing RustDesk TestDelay messages.
// Video bitrate measures compressed frame payloads, not the peer's target.
// Decoded FPS counts decoder output reported to the main thread; presented FPS
// counts successful local canvas draws, not compositor refreshes or end-to-end latency.
// Decode queue peak and dropped-frame count come from the WebCodecs worker for
// the interval since the previous sample and are separate from output FPS.
// Presentation attribution reports worker/main-thread coalescing, draw and
// animation-frame wait timing, the observed WebCodecs result path, the latest
// presentation surface and its canvas backing dimensions for the same interval.
// Input-to-present latency measures discrete input sends through the next
// successfully presented WebCodecs frame (deltas over 1000 ms are discarded as
// stale); frame gap measures the interval between consecutive successful
// presentations. Neither covers OGV fallback draws or compositor latency.
import { isCanvasSurface, type CanvasSurface, type PresentationMetrics } from "./frame-sink";

export const PRESENTATION_PATHS = [
  "webcodecs:raster",
  "webcodecs:native",
  "webcodecs:bitmap",
  "webcodecs:yuv",
] as const;

export type PresentationPath = (typeof PRESENTATION_PATHS)[number];

export function isPresentationPath(value: unknown): value is PresentationPath {
  return typeof value === "string" && (PRESENTATION_PATHS as readonly string[]).includes(value);
}

export interface QualityStatus {
  codec: string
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
  inputToPresentSamples: number
  frameGapAvgMs: number | null
  frameGapMaxMs: number | null
  inputMessagesSent: number | null
  sendBufferedMaxBytes: number | null
}

function nonNegativeFinite(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}

function nonNegativeInteger(value: unknown): number | null {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : null;
}

function roundMs(value: number): number {
  return Math.round(value * 1000) / 1000;
}

// An input whose next presented frame arrives later than this is stale
// (static screen, suspended stream) and is discarded instead of skewing the
// average.
const INPUT_TO_PRESENT_CAP_MS = 1000

export class QualityMonitor {
  private codec = ''
  private bytes = 0
  private frames = 0
  private lastSample: number | undefined
  private decodeObserved = false
  private maxDecodeQueue: number | null = null
  private droppedCount = 0
  private workerCoalescedCount = 0
  private workerCoalescedObserved = false
  private mainCoalescedCount = 0
  private mainCoalescedObserved = false
  private rafWaitCount = 0
  private rafWaitTotal = 0
  private rafWaitMax = 0
  private latestPresentationPath: PresentationPath | null = null
  private pendingInputAt: number | null = null
  private inputLatencyCount = 0
  private inputLatencyTotal = 0
  private inputLatencyMax = 0
  // Survives sample boundaries so the first presentation of the next
  // interval still yields a real gap; only a stream/source reset clears it.
  private lastPresentedAt: number | null = null
  private frameGapCount = 0
  private frameGapTotal = 0
  private frameGapMax = 0
  private inputSentObserved = false
  private inputSentCount = 0
  private bufferedObserved = false
  private bufferedMax: number | null = null

  video(codec: string, frames: { data: Uint8Array }[]): void {
    this.codec = codec
    for (const frame of frames) this.bytes += frame.data.byteLength
  }

  decoded(count = 1): void {
    this.frames += count
  }

  decodeQueueSize(size: number): void {
    if (!Number.isSafeInteger(size) || size < 0) return
    this.decodeObserved = true
    this.maxDecodeQueue = this.maxDecodeQueue === null ? size : Math.max(this.maxDecodeQueue, size)
  }

  dropped(count = 1): void {
    if (!Number.isSafeInteger(count) || count <= 0) return
    this.decodeObserved = true
    this.droppedCount += count
  }

  workerCoalesced(count = 1): void {
    if (!Number.isSafeInteger(count) || count < 0) return
    this.workerCoalescedObserved = true
    this.workerCoalescedCount += count
  }

  mainCoalesced(count = 1): void {
    if (!Number.isSafeInteger(count) || count < 0) return
    this.mainCoalescedObserved = true
    this.mainCoalescedCount += count
  }

  rafWait(ms: number): void {
    if (typeof ms !== 'number' || !Number.isFinite(ms) || ms < 0) return
    this.mainCoalescedObserved = true
    this.rafWaitCount += 1
    this.rafWaitTotal += ms
    if (ms > this.rafWaitMax) this.rafWaitMax = ms
  }

  presentationPath(path: unknown): void {
    if (!isPresentationPath(path)) return
    this.latestPresentationPath = path
    this.mainCoalescedObserved = true
  }

  // Only discrete input is attributable to a presented frame: a plain pointer
  // move must not flood the metric. The oldest unserved input is kept so a
  // presentation measures the longest outstanding wait once. Every call is a
  // sent input message and counts toward inputMessagesSent.
  input(now: number, discrete: boolean): void {
    this.inputSentObserved = true
    this.inputSentCount += 1
    if (!discrete || this.pendingInputAt !== null) return
    const at = nonNegativeFinite(now)
    if (at === null) return
    this.pendingInputAt = at
  }

  // Outbound queue depth observed at input sends and once per sample.
  sendBuffered(bytes: number | null | undefined): void {
    const value = nonNegativeFinite(bytes)
    if (value === null) return
    this.bufferedObserved = true
    this.bufferedMax = this.bufferedMax === null ? value : Math.max(this.bufferedMax, value)
  }

  // Called only for current results successfully handed to the sink.
  framePresented(now: number): void {
    const at = nonNegativeFinite(now)
    if (at === null) return
    if (this.pendingInputAt !== null) {
      const delta = at - this.pendingInputAt
      this.pendingInputAt = null
      if (delta >= 0 && delta <= INPUT_TO_PRESENT_CAP_MS) {
        this.inputLatencyCount += 1
        this.inputLatencyTotal += delta
        if (delta > this.inputLatencyMax) this.inputLatencyMax = delta
      }
    }
    const previous = this.lastPresentedAt
    this.lastPresentedAt = at
    if (previous === null) return
    const gap = at - previous
    if (gap < 0) return
    this.frameGapCount += 1
    this.frameGapTotal += gap
    if (gap > this.frameGapMax) this.frameGapMax = gap
  }

  private resetInterval(): void {
    this.workerCoalescedCount = 0
    this.workerCoalescedObserved = false
    this.mainCoalescedCount = 0
    this.mainCoalescedObserved = false
    this.rafWaitCount = 0
    this.rafWaitTotal = 0
    this.rafWaitMax = 0
    this.latestPresentationPath = null
    this.inputLatencyCount = 0
    this.inputLatencyTotal = 0
    this.inputLatencyMax = 0
    this.frameGapCount = 0
    this.frameGapTotal = 0
    this.frameGapMax = 0
    this.inputSentCount = 0
    this.bufferedObserved = false
    this.bufferedMax = null
  }

  resetPresentation(): void {
    this.resetInterval()
    this.pendingInputAt = null
    this.lastPresentedAt = null
    // Event-driven input observation is sticky across samples so quiet
    // intervals report 0; a stream/source reset restarts it at null.
    this.inputSentObserved = false
  }

  sample(
    now: number,
    delay: number,
    target: number,
    presented?: number,
    presentation?: PresentationMetrics | null,
  ): QualityStatus {
    const elapsed = this.lastSample === undefined ? 0 : now - this.lastSample
    const status: QualityStatus = {
      codec: this.codec,
      decodedFps: elapsed > 0 ? Math.round(this.frames * 1000 / elapsed) : null,
      presentedFps: elapsed > 0 && presented !== undefined ? Math.round(presented * 1000 / elapsed) : null,
      videoKbps: elapsed > 0 ? Math.round(this.bytes * 8 / elapsed) : null,
      delayMs: delay > 0 ? delay : null,
      targetKbps: target > 0 ? target : null,
      maxDecodeQueueSize: this.decodeObserved ? this.maxDecodeQueue : null,
      droppedFrames: this.decodeObserved ? this.droppedCount : null,
      workerCoalescedFrames: this.workerCoalescedObserved ? this.workerCoalescedCount : null,
      mainCoalescedFrames: this.mainCoalescedObserved ? this.mainCoalescedCount : null,
      drawAvgMs: nonNegativeFinite(presentation?.drawAvgMs),
      drawMaxMs: nonNegativeFinite(presentation?.drawMaxMs),
      rafWaitAvgMs: this.rafWaitCount > 0 ? roundMs(this.rafWaitTotal / this.rafWaitCount) : null,
      rafWaitMaxMs: this.rafWaitCount > 0 ? roundMs(this.rafWaitMax) : null,
      presentationPath: this.latestPresentationPath,
      presentationSurface: presentation && isCanvasSurface(presentation.presentationSurface)
        ? presentation.presentationSurface
        : null,
      canvasWidth: nonNegativeInteger(presentation?.canvasWidth),
      canvasHeight: nonNegativeInteger(presentation?.canvasHeight),
      inputToPresentAvgMs: this.inputLatencyCount > 0 ? roundMs(this.inputLatencyTotal / this.inputLatencyCount) : null,
      inputToPresentMaxMs: this.inputLatencyCount > 0 ? roundMs(this.inputLatencyMax) : null,
      inputToPresentSamples: this.inputLatencyCount,
      frameGapAvgMs: this.frameGapCount > 0 ? roundMs(this.frameGapTotal / this.frameGapCount) : null,
      frameGapMaxMs: this.frameGapCount > 0 ? roundMs(this.frameGapMax) : null,
      inputMessagesSent: this.inputSentObserved ? this.inputSentCount : null,
      sendBufferedMaxBytes: this.bufferedObserved ? this.bufferedMax : null,
    }
    this.lastSample = now
    this.bytes = 0
    this.frames = 0
    this.decodeObserved = false
    this.maxDecodeQueue = null
    this.droppedCount = 0
    this.resetInterval()
    return status
  }
}
