// A missing measurement is distinct from a measured zero or a failed probe.
export const knownNumber = value => typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : null
export const probeStatus = value => value === true ? 'online' : value === false ? 'offline' : 'unknown'
export const probeLabel = value => value === true ? 'DashboardProbeReachable' : value === false ? 'DashboardProbeUnreachable' : 'DashboardUnknown'
export const featureState = value => value === true || value === 1 ? 'Available' : value === false || value === 0 ? 'NotAvailable' : 'DashboardUnknown'

export const healthLabel = value => value === true ? 'DashboardHealthReachable' : value === false ? 'DashboardHealthUnreachable' : 'DashboardUnknown'
