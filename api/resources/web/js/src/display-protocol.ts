// RustDesk 1.2.4 introduced the display-scoped request.
export function supportsDisplayResolution(version: string | undefined): boolean {
  const match = /^(\d+)\.(\d+)\.(\d+)(?:$|[-+])/.exec(version || '')
  if (!match) return false
  const [, major, minor, patch] = match.map(Number)
  return major > 1 || (major === 1 && (minor > 2 || (minor === 2 && patch >= 4)))
}

// Since 1.2.4 VideoFrame.display identifies the producing monitor, even
// for single-display clients. Older peers may omit it (proto3 default 0).
export function acceptsDisplayFrame(version: string | undefined, active: number | undefined, incoming: number): boolean {
  return active === undefined || !supportsDisplayResolution(version) || active === incoming
}
