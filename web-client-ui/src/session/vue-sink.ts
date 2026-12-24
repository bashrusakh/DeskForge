// SessionSink implementation for the Vue shell. Events go to the Pinia
// store, frames go to the canvas frame sink, and cursor bitmaps go to the
// non-reactive cursor cache.
import type { SessionEvent, SessionSink, DecodePath } from '@core/session-sink'
import type { FrameSink, NativeFrame, PresentationMetrics, YuvFrame } from '@core/frame-sink'
import type { CursorDataLike } from './cursor-cache'
import { copyTextToClipboard } from './clipboard.ts'

export interface SessionStoreLike {
  handleEvent(event: SessionEvent): void
  pushMsgbox(
    msg: { type: string; title: string; text: string; hasRetry?: boolean },
    autoDismissMs?: number
  ): void
  setDecodePath(path: DecodePath): void
  recordClipboardFailure?(): void
}

export interface VueSinkOptions {
  store: SessionStoreLike
  frameSink: FrameSink
  isRetry?: (type: string, title: string, text: string) => boolean
  isAudioMuted?: () => boolean
  initAudio?: (channels: number, sampleRate: number) => void
  playAudio?: (packet: Uint8Array) => void
  putCursor?: (data: CursorDataLike) => void
  copyText?: (text: string) => void | boolean | Promise<void | boolean>
  successDelayMs?: number
}

export class VueSink implements SessionSink {
  private options: VueSinkOptions

  constructor(options: VueSinkOptions) {
    this.options = options
  }

  msgbox(type: string, title: string, text: string): void {
    if (!type || (type === 'error' && !text)) return
    const hasRetry = this.options.isRetry?.(type, title, text) ?? false
    this.options.store.pushMsgbox(
      { type, title, text, hasRetry },
      this.options.successDelayMs ?? 1200
    )
  }

  emit(event: SessionEvent): void {
    if (event.name === 'cursor_data') this.options.putCursor?.(event.payload)
    this.options.store.handleEvent(event)
  }

  drawFrame(frame: YuvFrame): void {
    this.options.frameSink.draw(frame)
  }

  drawNativeFrame(frame: NativeFrame): boolean {
    return this.options.frameSink.drawNativeFrame?.(frame) ?? false
  }

  resetFrames(): void {
    this.options.frameSink.reset?.()
  }

  takePresentedFrames(): number {
    return this.options.frameSink.takePresentedFrames?.() ?? 0
  }

  takePresentationMetrics(): PresentationMetrics | null {
    return this.options.frameSink.takePresentationMetrics?.() ?? null
  }

  copyToClipboard(text: string, isCurrent: () => boolean): void | boolean | Promise<void | boolean> {
    if (!isCurrent()) return
    const copy = this.options.copyText
    // No injected copy: use the full browser chain (async clipboard, then the
    // legacy textarea/execCommand fallback for plain-HTTP deployments).
    const result: void | boolean | Promise<void | boolean> = copy
      ? copy(text)
      : copyTextToClipboard(text, undefined, isCurrent)
    if (result && typeof (result as Promise<unknown>).then === 'function') {
      return (result as Promise<void | boolean>).then(
        (ok) => {
          if (isCurrent() && ok === false) this.options.store.recordClipboardFailure?.()
          return ok
        },
        () => {
          if (isCurrent()) this.options.store.recordClipboardFailure?.()
          return false
        }
      )
    }
    if (isCurrent() && result === false) this.options.store.recordClipboardFailure?.()
    return result
  }

  initAudio(channels: number, sampleRate: number): void {
    this.options.initAudio?.(channels, sampleRate)
  }

  playAudio(packet: Uint8Array): void {
    // Approved D1: mute is local and reversible; the packet is dropped here
    // so nothing is sent to the peer and no volume state exists.
    if (this.options.isAudioMuted?.()) return
    this.options.playAudio?.(packet)
  }

  onDecodePath(path: DecodePath): void {
    this.options.store.setDecodePath(path)
  }
}

export function createVueSink(options: VueSinkOptions): VueSink {
  return new VueSink(options)
}
