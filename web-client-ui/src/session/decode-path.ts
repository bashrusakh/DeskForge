// Display parsing for the core DecodePath. The core now preserves the codecs
// WebCodecs actually decodes ("webcodecs:av1+vp9") instead of collapsing
// everything to VP9, so the UI must show the full list rather than a single
// boolean-ish label.
import type { DecodePath } from '@core/session-sink'

export interface DecodePathInfo {
  kind: 'webcodecs' | 'ogv'
  codecs: string[]
}

export function parseDecodePath(path: DecodePath | '' | null | undefined): DecodePathInfo | null {
  if (!path) return null
  if (path === 'ogv-vp9') return { kind: 'ogv', codecs: ['vp9'] }
  const raw = String(path)
  if (raw.startsWith('webcodecs:')) {
    const codecs = raw.slice('webcodecs:'.length).split('+').filter(Boolean)
    return codecs.length ? { kind: 'webcodecs', codecs } : null
  }
  return null
}
