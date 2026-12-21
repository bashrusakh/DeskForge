<template>
  <section class="server-health" :aria-label="T('DashboardServerHealth')" :aria-busy="health.loading">
    <strong class="section-label">{{ T('DashboardServerHealth') }}</strong>
    <div class="health-row" aria-live="polite">
      <span v-for="probe in probes" :key="probe.name" class="health-chip" :title="probe.detail">
        <connection-pulse :status="probe.online === false ? 'danger' : probeStatus(probe.online)" :animated="false" />
        <span class="status-title">{{ probe.name }}</span>
        <span class="status-badge" :class="probeStatus(probe.online)">{{ T(healthLabel(probe.online)) }}</span>
      </span>
      <span v-if="health.error" class="health-error">{{ T('FailedToLoad') }}</span>
      <span v-else-if="!health.hasSettled" class="health-pending">{{ T('DashboardLoading') }}</span>
    </div>
    <el-button size="small" :icon="Refresh" :loading="health.loading" :disabled="health.loading"
               :title="T('DashboardRefreshCadence', { seconds: 15 })"
               :aria-label="T('Refresh') + ' — ' + T('DashboardServerHealth')" @click="$emit('refresh')" />
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import ConnectionPulse from '@/components/ui/ConnectionPulse.vue'
import { probeStatus, probeLabel, healthLabel } from '@/utils/dashboardState'

interface ServerHealthState {
  idOnline: boolean | null
  relayOnline: boolean | null
  apiOnline: boolean | null
  databaseOnline: boolean | null
  idPort: number | null
  relayPort: number | null
  loading: boolean
  hasSettled: boolean
  error: boolean
}

interface HealthProbe {
  name: string
  online: boolean | null
  detail: string
}

const props = defineProps<{ health: ServerHealthState }>()
defineEmits<{ refresh: [] }>()

const controlDetail = (label: string, online: boolean | null, port: number | null): string =>
  T(label) + ' — ' + T(probeLabel(online)) + ' · ' + T('LocalControlPort') + ': ' + (port ?? '—')
const probes = computed<HealthProbe[]>(() => {
  const h = props.health
  return [
    { name: 'HBBS', online: h.idOnline, detail: controlDetail('CommandIdServer', h.idOnline, h.idPort) },
    { name: 'HBBR', online: h.relayOnline, detail: controlDetail('RelayServer', h.relayOnline, h.relayPort) },
    { name: 'API', online: h.apiOnline, detail: T('DashboardHealthApiHelp') },
    { name: T('DashboardHealthDatabase'), online: h.databaseOnline, detail: T('DashboardHealthDatabaseHelp') },
  ]
})
</script>

<style scoped lang="scss">
.server-health {
  position: sticky;
  top: var(--app-header-height);
  z-index: 10;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 12px;
  width: fit-content;
  max-width: 100%;
  margin-bottom: 12px;
  padding: 6px 10px;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface);
  font-size: var(--font-size-secondary);
}

.section-label {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
  line-height: var(--line-height-secondary);
}

.health-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
  min-width: 0;
}

.health-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  white-space: nowrap;
}

.status-title {
  color: var(--color-text);
  font-weight: 600;
}

.status-badge {
  color: var(--color-muted);
  font-size: 12px;
}

.status-badge.online {
  color: var(--color-success);
}

.status-badge.offline,
.health-error {
  color: var(--color-danger);
}

.health-pending {
  color: var(--color-muted);
}
</style>
