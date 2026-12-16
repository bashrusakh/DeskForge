// Session-local statistics sampled on the existing RustDesk TestDelay messages.
// Video bitrate measures compressed frame payloads, not the peer's target.
// FPS counts decoded frames passed to the frame sink, not display refreshes.
export interface QualityStatus {
  codec: string
  decodedFps: number | null
  videoKbps: number | null
  delayMs: number | null
  targetKbps: number | null
}

export class QualityMonitor {
  private codec = ''
  private bytes = 0
  private frames = 0
  private lastSample: number | undefined

  video(codec: string, frames: { data: Uint8Array }[]): void {
    this.codec = codec
    for (const frame of frames) this.bytes += frame.data.byteLength
  }

  decoded(): void {
    this.frames++
  }

  sample(now: number, delay: number, target: number): QualityStatus {
    const elapsed = this.lastSample === undefined ? 0 : now - this.lastSample
    const status: QualityStatus = {
      codec: this.codec,
      decodedFps: elapsed > 0 ? Math.round(this.frames * 1000 / elapsed) : null,
      videoKbps: elapsed > 0 ? Math.round(this.bytes * 8 / elapsed) : null,
      delayMs: delay > 0 ? delay : null,
      targetKbps: target > 0 ? target : null,
    }
    this.lastSample = now
    this.bytes = 0
    this.frames = 0
    return status
  }
}
