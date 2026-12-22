// Session-local statistics sampled on the existing RustDesk TestDelay messages.
// Video bitrate measures compressed frame payloads, not the peer's target.
// Decoded FPS counts decoder output reported to the main thread; presented FPS
// counts successful local canvas draws, not compositor refreshes or end-to-end latency.
// Decode queue peak and dropped-frame count come from the WebCodecs worker for
// the interval since the previous sample and are separate from output FPS.
export interface QualityStatus {
  codec: string
  decodedFps: number | null
  presentedFps: number | null
  videoKbps: number | null
  delayMs: number | null
  targetKbps: number | null
  maxDecodeQueueSize: number | null
  droppedFrames: number | null
}

export class QualityMonitor {
  private codec = ''
  private bytes = 0
  private frames = 0
  private lastSample: number | undefined
  private decodeObserved = false
  private maxDecodeQueue: number | null = null
  private droppedCount = 0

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

  sample(now: number, delay: number, target: number, presented?: number): QualityStatus {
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
    }
    this.lastSample = now
    this.bytes = 0
    this.frames = 0
    this.decodeObserved = false
    this.maxDecodeQueue = null
    this.droppedCount = 0
    return status
  }
}
