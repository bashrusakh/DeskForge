// Shared canvas sink; only dimensions of frames actually drawn reach Vue.
import { CanvasFrameSink } from '@core/frame-sink'

const listeners = new Set<(width: number, height: number) => void>()
let width = 0
let height = 0
export const sessionFrameSink = new CanvasFrameSink((w, h) => {
  if (w === width && h === height) return
  width = w
  height = h
  for (const listener of listeners) listener(w, h)
})

export function onFrameFormat(listener: (width: number, height: number) => void): () => void {
  listeners.add(listener)
  if (width && height) listener(width, height)
  return () => {
    listeners.delete(listener)
    if (!listeners.size) width = height = 0
  }
}
