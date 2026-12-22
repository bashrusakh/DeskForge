export type ProbeStatus = 'online' | 'offline' | 'unknown'

// A missing measurement is distinct from a measured zero or a failed probe.
export const knownNumber = (value: unknown): number | null =>
  typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : null
export const probeStatus = (value: unknown): ProbeStatus => value === true ? 'online' : value === false ? 'offline' : 'unknown'
export const probeLabel = (value: unknown): string => value === true ? 'DashboardProbeReachable' : value === false ? 'DashboardProbeUnreachable' : 'DashboardUnknown'
export const featureState = (value: unknown): string => value === true || value === 1 ? 'Available' : value === false || value === 0 ? 'NotAvailable' : 'DashboardUnknown'

export const healthLabel = (value: unknown): string => value === true ? 'DashboardHealthReachable' : value === false ? 'DashboardHealthUnreachable' : 'DashboardUnknown'
