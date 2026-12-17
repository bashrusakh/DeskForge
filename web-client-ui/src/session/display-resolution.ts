import type { Size } from './pointer.ts'

export function resolutionKey(size: Size): string {
  return `${size.width}×${size.height}`
}

// RustDesk 1.2.4 introduced the display-scoped request.
export function supportsDisplayResolution(version: string | undefined): boolean {
  const match = /^(\d+)\.(\d+)\.(\d+)(?:$|[-+])/.exec(version || '')
  if (!match) return false
  const [, major, minor, patch] = match.map(Number)
  return major > 1 || (major === 1 && (minor > 2 || (minor === 2 && patch >= 4)))
}

export function advertisedResolutions(modes: readonly Size[] | undefined): Size[] {
  const unique = new Map<string, Size>()
  for (const mode of modes || []) {
    if (Number.isSafeInteger(mode.width) && Number.isSafeInteger(mode.height) &&
        mode.width > 0 && mode.height > 0) unique.set(resolutionKey(mode), mode)
  }
  return [...unique.values()].sort((a, b) => b.width - a.width || b.height - a.height)
}

// RustDesk's macOS resolution API uses logical modes while DisplayInfo
// reports capture pixels and the scale. Other platforms use capture pixels.
export function reportedResolution(size: Size, platform: string | undefined, scale: number | undefined): Size | undefined {
  if (!(size.width > 0 && size.height > 0)) return undefined
  if (platform !== 'Mac OS') return size
  if (!scale || !Number.isFinite(scale) || scale <= 0) return undefined
  return { width: Math.round(size.width / scale), height: Math.round(size.height / scale) }
}

// Match physical viewer pixels to advertised mode units. On macOS the
// current peer-reported scale is an estimate; the selected mode may change it.
export function matchViewerResolution(
  modes: readonly Size[], viewer: Size, platform?: string, scale?: number
): Size | undefined {
  const target = reportedResolution(viewer, platform, scale)
  if (!target || !(target.width > 0 && target.height > 0)) return undefined
  const score = (mode: Size) => Math.log(mode.width / target.width) ** 2 + Math.log(mode.height / target.height) ** 2
  return [...modes].sort((a, b) => score(a) - score(b))[0]
}
