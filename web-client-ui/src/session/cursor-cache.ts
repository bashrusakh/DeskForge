// Remote cursor bitmaps, cached by cursor_data id. Kept outside Pinia: the
// colors buffer is frame-like data, not reactive UI state. The store only
// mirrors the selected cursor id/position.

export interface CursorImage {
  id: number
  hotx: number
  hoty: number
  width: number
  height: number
  url: string
}

export interface CursorDataLike {
  id: number
  hotx: number
  hoty: number
  width: number
  height: number
  colors: Uint8Array
}

const cache = new Map<number, CursorImage>()

export function putCursor(data: CursorDataLike): void {
  if (!data.width || !data.height || !data.colors?.length) return
  const canvas = document.createElement('canvas')
  canvas.width = data.width
  canvas.height = data.height
  const ctx = canvas.getContext('2d')
  if (!ctx) return
  // Copy into a fresh ArrayBuffer-backed view: ImageData rejects
  // SharedArrayBuffer-backed typed arrays under TS 5.9's generic views.
  const rgba = new Uint8ClampedArray(data.colors)
  try {
    ctx.putImageData(new ImageData(rgba, data.width, data.height), 0, 0)
  } catch (e) {
    console.warn('[DeskForge] invalid cursor bitmap', e)
    return
  }
  cache.set(data.id, {
    id: data.id,
    hotx: data.hotx,
    hoty: data.hoty,
    width: data.width,
    height: data.height,
    url: canvas.toDataURL(),
  })
}

export function getCursor(id: number): CursorImage | undefined {
  return cache.get(id)
}

export function clearCursors(): void {
  cache.clear()
}
