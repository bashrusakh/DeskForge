import type { Rect, Size } from './pointer.ts'

export interface CursorShape extends Size {
  url: string
  hotx: number
  hoty: number
}

export function localCursor(shape: CursorShape | undefined): string {
  if (!shape) return 'default'
  // Chromium/Firefox may reject oversized cursor images. The keyword
  // fallback keeps the pointer visible even when the image is unsupported.
  return `url("${shape.url}") ${shape.hotx} ${shape.hoty}, default`
}

// Peer cursor positions are desktop-global. A position on another monitor
// must not be clamped to this monitor's edge.
export function remoteCursorRect(
  display: Rect, remote: Size, origin: { x: number; y: number },
  position: { x: number; y: number }, shape: CursorShape
): Rect | undefined {
  const x = position.x - origin.x
  const y = position.y - origin.y
  if (x < 0 || y < 0 || x >= remote.width || y >= remote.height ||
      !display.width || !display.height) return
  const scale = display.width / remote.width
  return {
    left: display.left + (x - shape.hotx) * scale,
    top: display.top + (y - shape.hoty) * scale,
    width: shape.width * scale,
    height: shape.height * scale,
  }
}
