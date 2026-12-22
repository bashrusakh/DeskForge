export interface ApiResponse {
  code?: number
  data?: unknown
}

export interface RelayConfig {
  servers: string[]
  locked: boolean
}

export function parseRelayConfig (response: ApiResponse | null | undefined): RelayConfig | null {
  if (response?.code !== 0 || typeof response.data !== 'string') return null
  try {
    const cfg = JSON.parse(response.data)
    if (!Array.isArray(cfg?.servers) || !cfg.servers.every((s: unknown) => typeof s === 'string') || typeof cfg?.locked !== 'boolean') return null
    return cfg as RelayConfig
  } catch {
    return null
  }
}

export function relayOption (input: unknown): string {
  const value = typeof input === 'string' ? input : ''
  const option = value.split(',').map(s => s.trim()).join(',')
  return option.split(',').some(s => !s) ? '' : option
}
