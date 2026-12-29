<template>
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
            <div v-if="(totalBW ?? 0) > 0 && currentTotalKbps !== null" class="bw-track">
              <div class="bw-fill bw-total" :style="{ width: bwPct(currentTotalKbps, totalBW) + '%' }"></div>
            </div>
          </div>
          <div class="bw-row">
            <div class="bw-label">
              <span>{{ T('DashboardBandwidthPeak') }}</span>
              <span>{{ fmtKbps(currentPeakKbps) }} / {{ fmtMbps(singleBW) }}</span>
            </div>
            <div v-if="(singleBW ?? 0) > 0 && currentPeakKbps !== null" class="bw-track">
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
      <div class="top-table-scroll" role="region" :aria-label="T('DashboardTopConnections')" tabindex="0">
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
      </div>
      <span v-if="extraCount > 0" class="top-more">{{ T('DashboardMoreConnections', { count: extraCount }) }}</span>
    </div>
    <div v-else class="top-connections-empty">
      {{ T('DashboardNoConnections') }}
    </div>
    <template #footer v-if="canAccess('ServerCmd')">
      <div class="card-footer">
        <router-link to="/admin/server/cmd" class="btn-link">{{ T('DashboardRelayControls') }}</router-link>
      </div>
    </template>
  </el-card>
</template>

<script lang="ts">
import { defineComponent, toRefs, type PropType } from 'vue'
import { T } from '@/utils/i18n'
import { knownNumber } from '@/utils/dashboardState'
import { useUserStore } from '@/store/user'
import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes.ts'

interface RelayUsage {
  ip: string
  time: number
  total: number
  speed: number
}

interface RelayHealth {
  activeConnections: number | null
  totalBW: number | null
  singleBW: number | null
  limitSpeed: number | null
  currentTotalKbps: number | null
  currentPeakKbps: number | null
  usage: RelayUsage[] | null
  extraCount: number
  hasSettled: boolean
  error: boolean
}

export default defineComponent({
  name: 'RelayActivity',
  props: { health: { type: Object as PropType<RelayHealth>, required: true } },
  setup (props) {
    const userStore = useUserStore()
    // Server-projected route grants, not a second role matrix.
    const canAccess = (name: string) => canAccessRoute(userStore.route_names, name)
    const fmtDuration = (seconds: number) => {
      if (knownNumber(seconds) === null) return '—'
      if (seconds < 60) return T('DashboardSeconds', { seconds })
      const h = Math.floor(seconds / 3600)
      const m = Math.floor((seconds % 3600) / 60)
      if (h > 0) return T('DashboardHoursMinutes', { hours: h, minutes: m })
      return T('DashboardMinutes', { minutes: m })
    }

    const fmtTotal = (mb: number) => {
      if (knownNumber(mb) === null) return '—'
      if (mb >= 1024) return (mb / 1024).toFixed(1) + ' GB'
      return Number(mb.toFixed(2)) + ' MB'
    }

    const fmtSpeed = (kbps: number) => {
      if (knownNumber(kbps) === null) return '—'
      if (kbps === 0) return '0 kb/s'
      if (kbps >= 1024) return (kbps / 1024).toFixed(1) + ' Mb/s'
      return kbps.toFixed(1) + ' kb/s'
    }

    const fmtMbps = (v: number | null) => {
      if (v === null) return '—'
      if (v === 0) return '0 Mb/s'
      return v.toFixed(v < 10 ? 1 : 0) + ' Mb/s'
    }

    const fmtKbps = (kbps: number | null) => {
      if (kbps === null) return '—'
      if (!kbps) return '0 kb/s'
      if (kbps >= 1024) return (kbps / 1024).toFixed(1) + ' Mb/s'
      return Math.round(kbps) + ' kb/s'
    }

    const bwPct = (kbps: number | null, limitMbps: number | null) => {
      if (!limitMbps) return 0
      return Math.min(100, Math.round(((kbps ?? 0) / (limitMbps * 1024)) * 100))
    }

    return {
      ...toRefs(props.health),
      fmtDuration, fmtTotal, fmtSpeed, fmtMbps, fmtKbps, bwPct, canAccess, T,
    }
  },
})
</script>

<style scoped lang="scss">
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

.top-table-scroll {
  min-width: 0;
  max-width: 100%;
  overflow-x: auto;
}

.top-table-scroll:focus-visible {
  outline: 2px solid var(--focus-ring-color);
  outline-offset: 2px;
}

.top-table {
  width: 100%;
  min-width: max-content;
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
  white-space: nowrap;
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

.pulse-dot-sm.error {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--color-danger);
  box-shadow: 0 0 0 2px var(--color-danger-soft);
}

.pulse-label.error {
  color: var(--color-danger);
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
  .sessions-bw-row {
    grid-template-columns: 1fr;
  }
}
</style>
