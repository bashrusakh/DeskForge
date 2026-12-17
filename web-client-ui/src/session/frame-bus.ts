// The frame sink owns decoded pixels and reports only presented format and
// capture generation. Queued conversions from a previous target are ignored.
import { CanvasFrameSink } from '@core/frame-sink'
import type { FrameSink, YuvFrame } from '@core/frame-sink'

type FormatListener = (format: { width: number; height: number; generation: number }) => void

export class SessionFrameSink implements FrameSink {
  private listeners = new Set<FormatListener>()
  private width = 0
  private height = 0
  private generation = -1
  private presentedGeneration = -1
  private confirmed = false
  private sink = new CanvasFrameSink((format) => {
    if (!this.confirmed || format.generation !== this.generation) return
    if (format.width === this.width && format.height === this.height &&
        format.generation === this.presentedGeneration) return
    this.width = format.width
    this.height = format.height
    this.presentedGeneration = format.generation
    for (const listener of this.listeners) listener(format)
  })

  attach(canvas: HTMLCanvasElement): void {
    this.sink.attach(canvas)
  }

  setCapture(generation: number, confirmed: boolean): void {
    this.generation = generation
    this.confirmed = confirmed
    this.sink.setGeneration(generation)
  }

  draw(frame: YuvFrame): void {
    if (this.confirmed) this.sink.draw(frame)
  }

  detach(): void {
    this.confirmed = false
    this.sink.detach()
    this.width = 0
    this.height = 0
    this.presentedGeneration = -1
  }

  onFormat(listener: FormatListener): () => void {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }
}

export const sessionFrameSink = new SessionFrameSink()
