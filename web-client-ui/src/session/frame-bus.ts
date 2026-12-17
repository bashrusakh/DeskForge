// Shared canvas sink; only dimensions/surface of frames actually drawn reach Vue.
import { CanvasFrameSink, type CanvasSurface } from '@core/frame-sink'

type FormatListener = (width: number, height: number, surface: CanvasSurface) => void
const listeners = new Set<FormatListener>()
let width = 0
let height = 0
let surface: CanvasSurface = '2d'
export const sessionFrameSink = new CanvasFrameSink((w, h, nextSurface) => {
  if (w === width && h === height && nextSurface === surface) return
  width = w
  height = h
  surface = nextSurface
  for (const listener of listeners) listener(w, h, surface)
})

export function onFrameFormat(listener: FormatListener): () => void {
  listeners.add(listener)
  if (width && height) listener(width, height, surface)
  return () => {
    listeners.delete(listener)
    if (!listeners.size) {
      width = height = 0
      surface = '2d'
    }
  }
}
