<template>
  <div class="server-health">
    <div class="section-label">{{ T('DashboardServerHealth') }}</div>

    <div class="health-row">
      <div class="health-chip status-card">
        <connection-pulse :status="probeStatus(idOnline)" />
        <span class="status-title">{{ T('CommandIdServer') }}:</span>
        <span class="status-addr" :title="T('LocalControlPort') + ': ' + (idPort ?? '—')" :aria-label="T('LocalControlPort') + ': ' + (idPort ?? '—')">{{ idPort ?? '—' }}</span>
        <span class="status-badge" :class="probeStatus(idOnline)">{{ T(probeLabel(idOnline)) }}</span>
      </div>
      <div class="health-chip status-card">
        <connection-pulse :status="probeStatus(relayOnline)" />
        <span class="status-title">{{ T('RelayServer') }}:</span>
        <span class="status-addr" :title="T('LocalControlPort') + ': ' + (relayPort ?? '—')" :aria-label="T('LocalControlPort') + ': ' + (relayPort ?? '—')">{{ relayPort ?? '—' }}</span>
        <span class="status-badge" :class="probeStatus(relayOnline)">{{ T(probeLabel(relayOnline)) }}</span>
      </div>
    </div>

    <div class="health-columns">
      <el-card shadow="never" class="health-card">
        <template #header>
          <div class="card-header">
            <span class="card-title">{{ T('DashboardRelayActivity') }}</span>
            <span class="pulse-label error" v-if="error">
              <span class="pulse-dot-sm error"></span>
              {{ T('FailedToLoad') }}
            </span>
            <span class="pulse-label" v-else-if="!hasSettled">{{ T('DashboardLoading') }}</span>
            <span class="pulse-label" v-else>
              <span class="pulse-dot-sm"></span>
              {{ T('DashboardRefreshCadence', { seconds: 15 }) }}
            </span>
          </div>
        </template>
        <div class="sessions-bw-row">
          <div>
            <div class="stat-label-sm">{{ T('DashboardActiveSessions') }}</div>
            <div class="big-number">{{ activeConnections ?? '—' }}</div>
          </div>
          <div>
            <div class="stat-label-sm">{{ T('DashboardBandwidth') }}</div>
            <div class="bw-list">
              <div class="bw-row">
                <div class="bw-label">
                  <span>{{ T('DashboardBandwidthTotal') }}</span>
                  <span>{{ fmtKbps(currentTotalKbps) }} / {{ fmtMbps(totalBW) }}</span>
                </div>
                <div v-if="totalBW > 0 && currentTotalKbps !== null" class="bw-track">
                  <div class="bw-fill bw-total" :style="{ width: bwPct(currentTotalKbps, totalBW) + '%' }"></div>
                </div>
              </div>
              <div class="bw-row">
                <div class="bw-label">
                  <span>{{ T('DashboardBandwidthPeak') }}</span>
                  <span>{{ fmtKbps(currentPeakKbps) }} / {{ fmtMbps(singleBW) }}</span>
                </div>
                <div v-if="singleBW > 0 && currentPeakKbps !== null" class="bw-track">
                  <div class="bw-fill bw-single" :style="{ width: bwPct(currentPeakKbps, singleBW) + '%' }"></div>
                </div>
              </div>
              <div class="bw-footnote">
                {{ T('DashboardDowngrade') }}: {{ fmtMbps(limitSpeed) }}
              </div>
            </div>
          </div>
        </div>

        <div v-if="usage === null" class="top-connections-empty" role="status">
          {{ T(hasSettled ? 'DashboardTelemetryUnavailable' : 'DashboardLoading') }}
        </div>
        <div v-else-if="usage.length" class="top-connections">
          <div class="top-connections-header">
            <span class="stat-label-sm">{{ T('DashboardTopConnections') }}</span>
            <span class="top-by-label">{{ T('DashboardByTraffic') }}</span>
          </div>
          <table class="top-table">
            <thead>
              <tr><th>{{ T('DashboardEndpoint') }}</th><th>{{ T('DashboardDuration') }}</th><th>{{ T('DashboardTraffic') }}</th><th>{{ T('DashboardSpeed') }}</th></tr>
            </thead>
            <tbody>
              <tr v-for="row in usage" :key="row.ip">
                <td class="top-ip">{{ row.ip }}</td>
                <td>{{ fmtDuration(row.time) }}</td>
                <td class="top-total">{{ fmtTotal(row.total) }}</td>
                <td class="top-speed">{{ fmtSpeed(row.speed) }}</td>
              </tr>
            </tbody>
          </table>
          <span v-if="extraCount > 0" class="top-more">{{ T('DashboardMoreConnections', { count: extraCount }) }}</span>
        </div>
        <div v-else class="top-connections-empty">
          {{ T('DashboardNoConnections') }}
        </div>
        <template #footer>
          <div class="card-footer">
            <div class="timer">
              <svg width="13" height="13" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.5"><circle cx="10" cy="10" r="8"/><path d="M10 5v5l3 3"/></svg>
              <span>{{ T('DashboardSeconds', { seconds: countdown }) }}</span>
            </div>
            <div class="footer-actions">
              <router-link to="/admin/server/cmd" class="btn-link">{{ T('DashboardRelayControls') }}</router-link>
              <button class="btn" :disabled="loading" @click="refreshNow">
                <svg width="12" height="12" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="2"><path d="M1 4v6h6M19 16v-6h-6"/><path d="M17.2 6.8a8 8 0 00-14.4 0M2.8 13.2a8 8 0 0014.4 0"/></svg>
                {{ T('Refresh') }}
              </button>
            </div>
          </div>
        </template>
      </el-card>
      <slot name="aside" />
    </div>
  </div>
</template>

<script>
import { defineComponent, ref, onMounted, onUnmounted } from 'vue'
import { health as fetchHealth } from '@/api/dashboard'
import { T } from '@/utils/i18n'
import ConnectionPulse from '@/components/ui/ConnectionPulse.vue'
import { probeStatus, probeLabel, knownNumber } from '@/utils/dashboardState'

export default defineComponent({
  name: 'ServerHealth',
  components: { ConnectionPulse },
  setup () {
    const REFRESH_SECONDS = 15
    const idOnline = ref(null)
    const relayOnline = ref(null)
    const activeConnections = ref(null)
    const totalBW = ref(null)
    const singleBW = ref(null)
    const limitSpeed = ref(null)
    const currentTotalKbps = ref(null)
    const currentPeakKbps = ref(null)
    const usage = ref(null)
    const extraCount = ref(0)
    const loading = ref(false)
    const hasSettled = ref(false)
    const error = ref(false)
    const idPort = ref(null)
    const relayPort = ref(null)
    const countdown = ref(REFRESH_SECONDS)

    let tickInterval = null

    const clearSnapshot = () => {
      idOnline.value = relayOnline.value = null
      idPort.value = relayPort.value = null
      activeConnections.value = totalBW.value = singleBW.value = limitSpeed.value = null
      currentTotalKbps.value = currentPeakKbps.value = null
      usage.value = null
      extraCount.value = 0
    }

    const load = async () => {
      if (loading.value) return
      loading.value = true
      try {
        const res = await fetchHealth()
        const d = res?.data
        if (!d || typeof d !== 'object' || Array.isArray(d)) throw new Error('Invalid health response')
        idOnline.value = typeof d.id_server?.online === 'boolean' ? d.id_server.online : null
        relayOnline.value = typeof d.relay_server?.online === 'boolean' ? d.relay_server.online : null
        idPort.value = knownNumber(d.id_server?.port)
        relayPort.value = knownNumber(d.relay_server?.port)
        activeConnections.value = knownNumber(d.active_connections)
        totalBW.value = knownNumber(d.total_bandwidth)
        singleBW.value = knownNumber(d.single_bandwidth)
        limitSpeed.value = knownNumber(d.limit_speed)
        currentTotalKbps.value = knownNumber(d.current_total_kbps)
        currentPeakKbps.value = knownNumber(d.current_peak_kbps)
        usage.value = activeConnections.value !== null && Array.isArray(d.usage) ? d.usage : null
        extraCount.value = usage.value === null ? 0 : Math.max(0, activeConnections.value - usage.value.length)
        error.value = false
      } catch (e) {
        console.error('Failed to load server health:', e?.message || String(e))
        clearSnapshot()
        error.value = true
      } finally {
        hasSettled.value = true
        loading.value = false
        countdown.value = REFRESH_SECONDS
      }
    }

    const refreshNow = () => {
      countdown.value = REFRESH_SECONDS
      load()
    }

    const fmtDuration = (seconds) => {
      if (knownNumber(seconds) === null) return '—'
      if (seconds < 60) return T('DashboardSeconds', { seconds })
      const h = Math.floor(seconds / 3600)
      const m = Math.floor((seconds % 3600) / 60)
      if (h > 0) return T('DashboardHoursMinutes', { hours: h, minutes: m })
      return T('DashboardMinutes', { minutes: m })
    }

    const fmtTotal = (mb) => {
      if (knownNumber(mb) === null) return '—'
      if (mb >= 1024) return (mb / 1024).toFixed(1) + ' GB'
      return Number(mb.toFixed(2)) + ' MB'
    }

    const fmtSpeed = (kbps) => {
      if (knownNumber(kbps) === null) return '—'
      if (kbps === 0) return '0 kb/s'
      if (kbps >= 1024) return (kbps / 1024).toFixed(1) + ' Mb/s'
      return kbps.toFixed(1) + ' kb/s'
    }

    const fmtMbps = (v) => {
      if (v === null) return '—'
      if (v === 0) return '0 Mb/s'
      return v.toFixed(v < 10 ? 1 : 0) + ' Mb/s'
    }

    const fmtKbps = (kbps) => {
      if (kbps === null) return '—'
      if (!kbps) return '0 kb/s'
      if (kbps >= 1024) return (kbps / 1024).toFixed(1) + ' Mb/s'
      return Math.round(kbps) + ' kb/s'
    }

    const bwPct = (kbps, limitMbps) => {
      if (!limitMbps) return 0
      return Math.min(100, Math.round((kbps / (limitMbps * 1024)) * 100))
    }

    onMounted(() => {
      load()
      tickInterval = setInterval(() => {
        if (loading.value) return
        if (countdown.value > 1) {
          countdown.value--
        } else {
          load()
        }
      }, 1000)
    })

    onUnmounted(() => {
      if (tickInterval) clearInterval(tickInterval)
    })

    return {
      idOnline, relayOnline, activeConnections,
      totalBW, singleBW, limitSpeed,
      usage, extraCount, loading, hasSettled, error,
      currentTotalKbps, currentPeakKbps,
      idPort, relayPort,
      countdown, refreshNow,
      fmtDuration, fmtTotal, fmtSpeed, fmtMbps, fmtKbps, bwPct, probeStatus, probeLabel, T,
    }
  },
})
</script>

<style scoped lang="scss">
.server-health {
  margin-bottom: 20px;
  min-width: 0;
}

.section-label {
  margin-bottom: 8px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
  line-height: var(--line-height-secondary);
}

.health-row {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
  margin-bottom: 12px;
}

.health-chip {
  display: flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  padding: 6px 10px;
  border: 1px solid var(--color-border);
  border-radius: 999px;
  background: var(--color-surface);
  font-size: 12px;
}

.status-title {
  flex: 0 0 auto;
  color: var(--color-text);
  font-size: 12px;
  font-weight: 600;
  white-space: nowrap;
}

.status-addr {
  flex: 1 1 auto;
  min-width: 0;
  color: var(--color-text);
  font-size: 12px;
  font-weight: 500;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.status-badge {
  flex-shrink: 0;
  margin-left: auto;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
}

.status-badge.unknown {
  background: var(--color-surface-2);
  color: var(--color-muted);
}

.status-badge.online {
  background: var(--color-success-soft);
  color: var(--color-success);
}

.status-badge.offline {
  background: var(--color-danger-soft);
  color: var(--color-danger);
}

.health-columns {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 16px;
  align-items: stretch;
  min-width: 0;
}

.health-card {
  --el-card-padding: 14px 16px;
  display: flex;
  flex-direction: column;
  height: 100%;
  min-width: 0;

  :deep(.el-card__header) {
    padding: 12px 16px;
    border-bottom: 1px solid var(--color-border);
  }

  :deep(.el-card__body) {
    display: flex;
    flex: 1 1 auto;
    flex-direction: column;
    min-width: 0;
    padding: 14px 16px;
  }

  :deep(.el-card__footer) {
    padding: 10px 16px;
    border-top: 1px solid var(--color-border);
    background: var(--color-bg);
  }
}

.card-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 10px;
  min-width: 0;
  font-size: 13px;
  font-weight: 600;
}

.card-title {
  font-weight: 600;
}

.card-footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  color: var(--color-muted);
  font-size: 12px;
}

.footer-actions {
  display: flex;
  gap: 8px;
  align-items: center;
}

.timer {
  display: flex;
  align-items: center;
  gap: 5px;
}

.sessions-bw-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 16px;
}

.stat-label-sm {
  font-size: 12px;
  color: var(--color-muted);
  font-weight: 500;
  letter-spacing: .02em;
}

.big-number {
  margin-top: 4px;
  color: var(--color-primary);
  font-size: 32px;
  font-weight: 700;
  line-height: 1;
  letter-spacing: -.04em;
}

.bw-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
  margin-top: 4px;
}

.bw-label {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 4px;
  font-size: 12px;
}

.bw-label span:first-child {
  color: var(--color-muted);
  font-size: 11px;
  font-weight: 600;
}

.bw-label span:last-child {
  color: var(--color-text);
  font-variant-numeric: tabular-nums;
}

.bw-track {
  height: 6px;
  border-radius: 999px;
  background: var(--color-surface-2);
  overflow: hidden;
}

.bw-fill {
  height: 100%;
  border-radius: 999px;
  transition: width .6s ease;
}

.bw-total { background: var(--color-primary); }
.bw-single { background: var(--color-warning); }

.bw-footnote {
  margin-top: 2px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.top-connections {
  margin-top: 14px;
  padding-top: 12px;
  border-top: 1px solid var(--color-border);
}

.top-connections-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 4px;
}

.top-by-label {
  font-size: 11px;
  color: var(--color-muted);
}

.top-connections-empty {
  margin-top: 14px;
  padding-top: 12px;
  border-top: 1px solid var(--color-border);
  text-align: center;
  color: var(--color-muted);
  font-size: 13px;
}

.top-table {
  width: 100%;
  border-collapse: collapse;
  margin-top: 4px;
}

.top-table th {
  text-align: left;
  font-size: 11px;
  font-weight: 600;
  color: var(--color-muted);
  padding: 0 10px 7px 0;
  border-bottom: 1px solid var(--color-border);
}

.top-table th:last-child {
  text-align: right;
  padding-right: 0;
}

.top-table td {
  padding: 6px 10px 6px 0;
  border-bottom: 1px solid var(--color-border);
  font-size: 13px;
  vertical-align: middle;
}

.top-table td:last-child {
  text-align: right;
  padding-right: 0;
}

.top-table tr:last-child td {
  border-bottom: none;
}

.top-ip {
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 500;
}

.top-total {
  font-weight: 600;
}

.top-speed {
  color: var(--color-muted);
  font-size: 12px;
}

.top-more {
  display: block;
  font-size: 12px;
  color: var(--color-muted);
  padding: 8px 0 0;
  text-align: center;
  border-top: 1px solid var(--color-border);
  margin-top: 6px;
}

.pulse-label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 11px;
  color: var(--color-muted);
}

.pulse-dot-sm {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--color-success);
  box-shadow: 0 0 0 2px var(--color-success-soft);
}

.pulse-dot-sm.error {
  background: var(--color-danger);
  box-shadow: 0 0 0 2px var(--color-danger-soft);
}

.pulse-label.error {
  color: var(--color-danger);
}

.btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 5px 12px;
  border: 1px solid var(--color-border);
  border-radius: 999px;
  background: var(--color-surface);
  color: var(--color-text);
  font-size: 12px;
  font-weight: 500;
  cursor: pointer;
  transition: .15s;
}

.btn:hover {
  border-color: var(--color-primary);
  color: var(--color-primary);
}

.btn-link {
  color: var(--color-primary);
  font-weight: 500;
  text-decoration: none;
  font-size: 12px;
}

.btn-link:hover {
  text-decoration: underline;
}

@media (max-width: 1024px) {
  .health-columns {
    grid-template-columns: minmax(0, 1fr);
  }

  .sessions-bw-row {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 720px) {
  .health-row {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
