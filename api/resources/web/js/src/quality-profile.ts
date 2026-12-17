// Reuse the peer's existing image-quality preference and native QoS.
// RustDesk's normal FPS target is 30. A peer can adapt below the requested
// rate or ignore unsupported fields; these are requests, never measurements.
export type QualityProfile = 'low' | 'balanced' | 'smooth' | 'best'

const profiles = {
  low: { quality: 'low', fps: 15 },
  balanced: { quality: 'balanced', fps: 30 },
  smooth: { quality: 'low', fps: 30 },
  best: { quality: 'best', fps: 30 },
} as const

export function qualityProfile(value: unknown) {
  return typeof value === 'string' && Object.prototype.hasOwnProperty.call(profiles, value)
    ? profiles[value as QualityProfile] : undefined
}
