export function parseRelayConfig (response) {
  if (response?.code !== 0 || typeof response.data !== 'string') return null
  try {
    const cfg = JSON.parse(response.data)
    if (!Array.isArray(cfg?.servers) || !cfg.servers.every(s => typeof s === 'string') || typeof cfg?.locked !== 'boolean') return null
    return cfg
  } catch (_) {
    return null
  }
}

export function relayOption (input) {
  const value = typeof input === 'string' ? input : ''
  const option = value.split(',').map(s => s.trim()).join(',')
  return option.split(',').some(s => !s) ? '' : option
}
