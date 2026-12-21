import { reactive, onMounted, onUnmounted, onActivated, onDeactivated } from 'vue'
import { dashboardHealth as fetchHealth, isAdminApiError } from '@/api/client'
import { knownNumber } from '@/utils/dashboardState'

const REFRESH_SECONDS = 15

export function useServerHealth () {
  const state = reactive({
    idOnline: null, relayOnline: null, apiOnline: null, databaseOnline: null,
    idPort: null, relayPort: null,
    activeConnections: null, totalBW: null, singleBW: null, limitSpeed: null,
    currentTotalKbps: null, currentPeakKbps: null, usage: null, extraCount: 0,
    loading: false, hasSettled: false, error: false, countdown: REFRESH_SECONDS,
  })
  let tickInterval = null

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
      if (res?.code !== 0 || !d || typeof d !== 'object' || Array.isArray(d)) throw new Error('Invalid health response')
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
      state.usage = state.activeConnections !== null && Array.isArray(d.usage) ? d.usage : null
      state.extraCount = state.usage === null ? 0 : Math.max(0, state.activeConnections - state.usage.length)
      state.error = false
    } catch (e) {
      console.error('Failed to load server health:', e?.message || String(e))
      clearSnapshot()
      const status = e?.response?.status
      const body = e?.response?.data
      if (status === 503 && body?.code === 503 && body?.message === 'AuthDatabaseUnavailable') {
        // The API answered, but its authentication database lookup failed.
        // No authenticated metrics were returned; other probes remain unknown.
        state.apiOnline = true
        state.databaseOnline = false
      } else if ([502, 503, 504].includes(status) ||
        (isAdminApiError(e) && !e.response && e.code !== 'ERR_CANCELED')) {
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
