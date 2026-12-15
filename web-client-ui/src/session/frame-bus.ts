// Shared frame sink between the session facade (VueSink.drawFrame) and the
// RemoteCanvas component. Wraps the core CanvasFrameSink and reports format
// changes so the canvas overlay can resize without frames entering Pinia.
import { CanvasFrameSink } from '@core/frame-sink'
import type { FrameSink, YuvFrame } from '@core/frame-sink'

type FormatListener = (frame: YuvFrame) => void

export class SessionFrameSink implements FrameSink {
  private sink = new CanvasFrameSink()
  private listeners = new Set<FormatListener>()
  private width = 0
  private height = 0

  attach(canvas: HTMLCanvasElement): void {
    this.sink.attach(canvas)
  }

  draw(frame: YuvFrame): void {
    this.sink.draw(frame)
    const { displayWidth, displayHeight } = frame.format
    if (displayWidth !== this.width || displayHeight !== this.height) {
      this.width = displayWidth
      this.height = displayHeight
      for (const listener of this.listeners) listener(frame)
    }
  }

  detach(): void {
    this.sink.detach()
    this.width = 0
    this.height = 0
  }

  onFormat(listener: FormatListener): () => void {
    this.listeners.add(listener)
    return () => {
      this.listeners.delete(listener)
    }
  }
}

export const sessionFrameSink = new SessionFrameSink()
