import { reactive, onMounted, onUnmounted, onActivated, onDeactivated } from 'vue'
import { dashboardHealth as fetchHealth, isAdminApiError } from '@/api/client'
import { knownNumber } from '@/utils/dashboardState'

const REFRESH_SECONDS = 15

export interface RelayUsage {
  ip: string
  time: number
  total: number
  speed: number
}

export interface ServerHealthState {
  idOnline: boolean | null
  relayOnline: boolean | null
  apiOnline: boolean | null
  databaseOnline: boolean | null
  idPort: number | null
  relayPort: number | null
  activeConnections: number | null
  totalBW: number | null
  singleBW: number | null
  limitSpeed: number | null
  currentTotalKbps: number | null
  currentPeakKbps: number | null
  usage: RelayUsage[] | null
  extraCount: number
  loading: boolean
  hasSettled: boolean
  error: boolean
  countdown: number
}

// The generated health endpoint declares only the generic response envelope.
interface HealthPayload {
  database?: { online?: unknown }
  id_server?: { online?: unknown; port?: unknown }
  relay_server?: { online?: unknown; port?: unknown }
  active_connections?: unknown
  total_bandwidth?: unknown
  single_bandwidth?: unknown
  limit_speed?: unknown
  current_total_kbps?: unknown
  current_peak_kbps?: unknown
  usage?: unknown
}

const isHealthPayload = (value: unknown): value is HealthPayload =>
  typeof value === 'object' && value !== null && !Array.isArray(value)

export interface ServerHealth {
  state: ServerHealthState
  refreshNow: () => void
}

export function useServerHealth (): ServerHealth {
  const state = reactive<ServerHealthState>({
    idOnline: null, relayOnline: null, apiOnline: null, databaseOnline: null,
    idPort: null, relayPort: null,
    activeConnections: null, totalBW: null, singleBW: null, limitSpeed: null,
    currentTotalKbps: null, currentPeakKbps: null, usage: null, extraCount: 0,
    loading: false, hasSettled: false, error: false, countdown: REFRESH_SECONDS,
  })
  let tickInterval: ReturnType<typeof setInterval> | null = null

  const clearSnapshot = () => {
    state.idOnline = state.relayOnline = state.apiOnline = state.databaseOnline = null
    state.idPort = state.relayPort = null
    state.activeConnections = state.totalBW = state.singleBW = state.limitSpeed = null
    state.currentTotalKbps = state.currentPeakKbps = null
    state.usage = null
    state.extraCount = 0
  }

  const load = async () => {
    if (state.loading) return
    state.loading = true
    try {
      const res = await fetchHealth()
      const d = res?.data
      if (res?.code !== 0 || !isHealthPayload(d)) throw new Error('Invalid health response')
      state.apiOnline = true
      state.databaseOnline = typeof d.database?.online === 'boolean' ? d.database.online : null
      state.idOnline = typeof d.id_server?.online === 'boolean' ? d.id_server.online : null
      state.relayOnline = typeof d.relay_server?.online === 'boolean' ? d.relay_server.online : null
      state.idPort = knownNumber(d.id_server?.port)
      state.relayPort = knownNumber(d.relay_server?.port)
      state.activeConnections = knownNumber(d.active_connections)
      state.totalBW = knownNumber(d.total_bandwidth)
      state.singleBW = knownNumber(d.single_bandwidth)
      state.limitSpeed = knownNumber(d.limit_speed)
      state.currentTotalKbps = knownNumber(d.current_total_kbps)
      state.currentPeakKbps = knownNumber(d.current_peak_kbps)
      const activeConnections = state.activeConnections
      state.usage = activeConnections !== null && Array.isArray(d.usage) ? d.usage as RelayUsage[] : null
      state.extraCount = activeConnections === null || state.usage === null ? 0 : Math.max(0, activeConnections - state.usage.length)
      state.error = false
    } catch (error) {
      const failure = error as { message?: string; response?: { status?: number; data?: unknown } } | null | undefined
      console.error('Failed to load server health:', failure?.message || String(error))
      clearSnapshot()
      const status = failure?.response?.status
      const body = failure?.response?.data as { code?: number; message?: string } | null | undefined
      if (status === 503 && body?.code === 503 && body?.message === 'AuthDatabaseUnavailable') {
        // The API answered, but its authentication database lookup failed.
        // No authenticated metrics were returned; other probes remain unknown.
        state.apiOnline = true
        state.databaseOnline = false
      } else if ((status !== undefined && [502, 503, 504].includes(status)) ||
        (isAdminApiError(error) && !error.response && error.code !== 'ERR_CANCELED')) {
        // Browser transport or upstream gateway unavailable; not proof of process death.
        state.apiOnline = false
      }
      state.error = true
    } finally {
      state.hasSettled = true
      state.loading = false
      state.countdown = REFRESH_SECONDS
    }
  }

  const refreshNow = () => {
    state.countdown = REFRESH_SECONDS
    load()
  }

  const start = () => {
    if (tickInterval !== null) return
    load()
    tickInterval = setInterval(() => {
      if (state.loading) return
      if (state.countdown > 1) state.countdown--
      else load()
    }, 1000)
  }

  const stop = () => {
    if (tickInterval !== null) clearInterval(tickInterval)
    tickInterval = null
  }

  onMounted(start)
  onActivated(start)
  onDeactivated(stop)
  onUnmounted(stop)

  return { state, refreshNow }
}
