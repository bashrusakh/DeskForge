<template>
  <div class="metrics-page" :aria-busy="loading">
    <page-header :title="T('Metrics')" :subtitle="T('MetricsPageHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="loading" :disabled="loading" @click="load">{{ T('Refresh') }}</el-button>
        <el-button :aria-pressed="paused" @click="togglePause">
          {{ paused ? T('MetricsResume') : T('MetricsPause') }}
        </el-button>
      </template>
    </page-header>

    <div class="metrics-toolbar">
      <el-tag v-if="paused" type="info" size="small" role="status">{{ T('MetricsPaused') }}</el-tag>
      <span v-else class="metrics-muted">{{ T('MetricsAutoRefresh', { seconds: refreshSeconds }) }}</span>
      <span class="metrics-muted metrics-updated">
        {{ lastUpdated ? T('MetricsUpdatedAt', { time: lastUpdatedText }) : '—' }}
      </span>
    </div>

    <div v-if="loading && !snapshot" role="status" aria-live="polite">
      <loading-state :title="T('DashboardLoading')" />
    </div>
    <el-alert
        v-else-if="error && !snapshot"
        type="error"
        :closable="false"
        show-icon
        :title="T('FailedToLoad')"
        :description="error"
    />
    <el-alert
        v-else-if="error"
        type="warning"
        :closable="false"
        show-icon
        :title="T('DashboardRefreshFailedPrevious')"
        :description="error"
    />

    <template v-if="snapshot">
      <page-section :title="T('MetricsAPITitle')" :subtitle="T('MetricsAPIHelp')">
        <el-descriptions :column="1" border size="small" label-width="40%">
          <el-descriptions-item v-if="api.version" :label="T('Version')">{{ api.version }}</el-descriptions-item>
          <el-descriptions-item v-if="api.uptime_seconds !== null" :label="T('MetricsUptime')">
            {{ formatUptime(api.uptime_seconds) }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('MetricsBodyLimitRejections')">
            {{ formatValue(api.body_limit_rejections) }}
          </el-descriptions-item>
          <el-descriptions-item v-if="api.banned_sources !== null" :label="T('MetricsBannedSources')">
            {{ formatValue(api.banned_sources) }}
          </el-descriptions-item>
        </el-descriptions>

        <div class="metrics-block">
          <div class="metrics-subtitle">{{ T('MetricsRateLimitDenials') }}</div>
          <data-table
              table-id="server.metrics.rate-limit-denials"
              v-if="api.rate_limit_denials.length"
              :data="api.rate_limit_denials"
              :columns="denialColumns"
              density="compact"
              border
          />
          <div v-else class="metrics-muted">{{ T('MetricsNoDenials') }}</div>
        </div>

        <div v-if="api.database" class="metrics-block">
          <div class="metrics-subtitle">{{ T('MetricsDatabasePool') }}</div>
          <el-descriptions :column="1" border size="small" label-width="40%">
            <el-descriptions-item v-for="field in DB_FIELDS" :key="field.key" :label="T(field.label)">
              {{ formatValue(api.database?.[field.key]) }}
            </el-descriptions-item>
          </el-descriptions>
        </div>
      </page-section>

      <page-section
          v-for="server in servers"
          :key="server.key"
          :title="T(server.label)"
      >
        <div class="metrics-server-head">
          <el-tag :type="server.data.available ? 'success' : 'warning'" size="small">
            {{ server.data.available ? T('Available') : T('NotAvailable') }}
          </el-tag>
          <span v-if="server.data.port" class="metrics-muted">{{ T('MetricsPort') }}: {{ server.data.port }}</span>
        </div>

        <el-alert
            v-if="!server.data.available"
            type="warning"
            :closable="false"
            show-icon
            :title="T('MetricsServerUnavailable')"
            :description="server.data.error || T('MetricsServerError')"
        />
        <div v-else-if="!server.data.groups.length" class="metrics-muted">{{ T('MetricsNoMetrics') }}</div>
        <div v-else class="metrics-groups">
          <div v-for="group in server.data.groups" :key="group.key" class="metrics-group">
            <div class="metrics-subtitle">{{ T(group.label) }}</div>
            <el-descriptions :column="1" border size="small" label-width="40%">
              <el-descriptions-item
                  v-for="entry in group.entries"
                  :key="entry.name"
                  :label="entry.name"
                  label-class-name="metrics-metric-name"
              >
                <span class="metrics-value">{{ entry.value }}</span>
              </el-descriptions-item>
            </el-descriptions>
          </div>
        </div>
      </page-section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { serverMetrics as fetchMetrics } from '@/api/client'
import type { Schema } from '@/types/api'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import LoadingState from '@/components/ui/LoadingState.vue'
import DataTable from '@/components/ui/DataTable.vue'

type MetricsSnapshot = Schema<'service.MetricsSnapshot'>
type DatabasePoolMetrics = Schema<'service.DatabasePoolMetrics'>

interface RateLimitDenialRow {
  class: string
  scope: string
  count: string
  [key: string]: unknown
}

interface ApiMetricsView {
  version: string
  uptime_seconds: number | null
  rate_limit_denials: RateLimitDenialRow[]
  body_limit_rejections: number | null
  banned_sources: number | null
  database: DatabasePoolMetrics | null
}

interface MetricEntry {
  name: string
  value: string
}

interface MetricGroup {
  key: string
  label: string
  entries: MetricEntry[]
}

interface ServerMetricsView {
  available: boolean
  port: number | null
  error: string
  groups: MetricGroup[]
}

interface DbField {
  key: keyof DatabasePoolMetrics
  label: string
}

interface MetricGroupRule {
  key: string
  label: string
  match: RegExp | null
}

const REFRESH_MS = 10 * 1000
const refreshSeconds = REFRESH_MS / 1000
// Same bound the API applies to a server metrics error text.
const MAX_ERROR_TEXT = 200
// Dates and numbers follow the interface language, not the browser locale.
const appLocale = (): string | undefined => document.documentElement.lang || undefined

const DB_FIELDS: DbField[] = [
  { key: 'max_open_connections', label: 'MetricsDBMaxOpen' },
  { key: 'open_connections', label: 'MetricsDBOpen' },
  { key: 'in_use', label: 'MetricsDBInUse' },
  { key: 'idle', label: 'MetricsDBIdle' },
  { key: 'wait_count', label: 'MetricsDBWaitCount' },
  { key: 'wait_duration_ms', label: 'MetricsDBWaitDuration' },
  { key: 'max_idle_closed', label: 'MetricsDBMaxIdleClosed' },
  { key: 'max_idle_time_closed', label: 'MetricsDBMaxIdleTimeClosed' },
  { key: 'max_lifetime_closed', label: 'MetricsDBMaxLifetimeClosed' },
]

// Presentation-only grouping of the flat server metric map. Unknown fields
// from a newer server fall into "Other" instead of being hidden.
const METRIC_GROUPS: MetricGroupRule[] = [
  { key: 'admission', label: 'MetricsGroupAdmission', match: /admission|reject|drop/ },
  { key: 'bandwidth', label: 'MetricsGroupBandwidth', match: /bandwidth|fair_share/ },
  { key: 'accounting', label: 'MetricsGroupAccounting', match: /_total$|sessions|bytes/ },
  { key: 'capacity', label: 'MetricsGroupCapacity', match: /connection|peer|pending|active|limit|memory|online|registered/ },
  { key: 'other', label: 'MetricsGroupOther', match: null },
]

const display = useDisplayTime()
const snapshot = ref<MetricsSnapshot | null>(null)
const loading = ref(false)
const error = ref('')
const lastUpdated = ref<Date | null>(null)
const paused = ref(false)
const denialColumns = computed(() => [
  { prop: 'class', label: T('MetricsClass'), type: 'text' },
  { prop: 'scope', label: T('MetricsScope'), type: 'text' },
  { prop: 'count', label: T('MetricsCount'), type: 'number' },
])

let timer: ReturnType<typeof setInterval> | null = null
let inFlight = false

const bounded = (text: unknown): string => {
  const value = String(text || '').trim()
  return value.length > MAX_ERROR_TEXT ? value.slice(0, MAX_ERROR_TEXT) : value
}

const errorText = (error: unknown): string => {
  const source = error && typeof error === 'object'
    ? error as { response?: { data?: { message?: unknown } }, data?: { message?: unknown }, message?: unknown }
    : {}
  const message = source.response?.data?.message || source.data?.message || source.message || ''
  return bounded(message) || T('FailedToLoad')
}

const formatValue = (value: unknown): string => {
  if (value === null || value === undefined || value === '') return '—'
  if (typeof value === 'boolean') return value ? T('MetricsTrue') : T('MetricsFalse')
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) ? value.toLocaleString(appLocale()) : String(value)
  }
  return String(value)
}

const formatUptime = (seconds: number | null): string => {
  if (seconds === null || !Number.isFinite(seconds) || seconds < 0) return '—'
  let rest = Math.floor(seconds)
  const parts: string[] = []
  for (const [key, size] of [
    ['MetricsDurationDay', 86400],
    ['MetricsDurationHour', 3600],
    ['MetricsDurationMinute', 60],
  ] as const) {
    const count = Math.floor(rest / size)
    rest %= size
    if (count > 0) parts.push(T(key, { count }))
  }
  parts.push(T('MetricsDurationSecond', { count: rest }))
  return parts.join(' ')
}

const groupMetrics = (metrics: Record<string, unknown>): MetricGroup[] => {
  const buckets = new Map<string, MetricGroup>()
  Object.entries(metrics).forEach(([name, value]) => {
    const rule = METRIC_GROUPS.find(group => !group.match || group.match.test(name)) ?? METRIC_GROUPS[METRIC_GROUPS.length - 1]
    let bucket = buckets.get(rule.key)
    if (!bucket) {
      bucket = { key: rule.key, label: rule.label, entries: [] }
      buckets.set(rule.key, bucket)
    }
    bucket.entries.push({ name, value: formatValue(value) })
  })
  return METRIC_GROUPS
    .filter(group => buckets.has(group.key))
    .map(group => {
      const bucket = buckets.get(group.key) as MetricGroup
      bucket.entries.sort((a, b) => a.name.localeCompare(b.name))
      return bucket
    })
}

// An unavailable server is unknown, never zero: its metrics are dropped even
// if a malformed response carries some.
const normalizeServer = (raw: unknown): ServerMetricsView => {
  const source = raw && typeof raw === 'object' ? raw as Schema<'service.ServerMetrics'> : {}
  const available = source.available === true
  const metrics = available && source.metrics && typeof source.metrics === 'object' && !Array.isArray(source.metrics)
    ? source.metrics
    : {}
  return {
    available,
    port: typeof source.port === 'number' ? source.port : null,
    error: typeof source.error === 'string' ? bounded(source.error) : '',
    groups: available ? groupMetrics(metrics) : [],
  }
}

const api = computed<ApiMetricsView>(() => {
  const source = snapshot.value?.api
  const raw = source && typeof source === 'object' ? source : {}
  const denials = Array.isArray(raw.rate_limit_denials) ? raw.rate_limit_denials : []
  return {
    version: typeof raw.version === 'string' ? raw.version : '',
    uptime_seconds: typeof raw.uptime_seconds === 'number' ? raw.uptime_seconds : null,
    rate_limit_denials: denials
      .filter(denial => denial && typeof denial === 'object')
      .map(denial => ({
        class: typeof denial.class === 'string' ? denial.class : '—',
        scope: typeof denial.scope === 'string' ? denial.scope : '—',
        count: formatValue(denial.count),
      })),
    body_limit_rejections: typeof raw.body_limit_rejections === 'number' ? raw.body_limit_rejections : null,
    banned_sources: typeof raw.banned_sources === 'number' ? raw.banned_sources : null,
    database: raw.database && typeof raw.database === 'object' ? raw.database : null,
  }
})

const servers = computed(() => snapshot.value
  ? [
      { key: 'id', label: 'MetricsIDServer', data: normalizeServer(snapshot.value.id_server) },
      { key: 'relay', label: 'MetricsRelayServer', data: normalizeServer(snapshot.value.relay_server) },
    ]
  : [])

const lastUpdatedText = computed(() => lastUpdated.value
  ? display.formatDateTime(lastUpdated.value, { mode: 'time', fallback: '' })
  : '')

const load = async (): Promise<void> => {
  if (inFlight) return
  inFlight = true
  loading.value = true
  try {
    const res = await fetchMetrics()
    snapshot.value = res?.data && typeof res.data === 'object' ? res.data : {}
    lastUpdated.value = new Date()
    error.value = ''
  } catch (caught) {
    error.value = errorText(caught)
  } finally {
    loading.value = false
    inFlight = false
  }
}

const stopTimer = (): void => {
  if (timer !== null) {
    clearInterval(timer)
    timer = null
  }
}

const startTimer = (): void => {
  stopTimer()
  timer = setInterval(load, REFRESH_MS)
}

const togglePause = (): void => {
  paused.value = !paused.value
  if (paused.value) stopTimer()
  else startTimer()
}

onMounted(() => {
  load()
  startTimer()
})

onUnmounted(stopTimer)
</script>

<style scoped lang="scss">
.metrics-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.metrics-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.metrics-muted {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  overflow-wrap: anywhere;
}

.metrics-updated {
  display: inline-block;
  min-width: 0;
  max-width: 100%;
}

.metrics-block {
  margin-top: var(--space-4);
}

.metrics-subtitle {
  margin-bottom: var(--space-2);
  color: var(--color-text);
  font-size: var(--font-size-secondary);
  font-weight: 700;
}

.metrics-server-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
}

.metrics-groups {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}

.metrics-page :deep(.el-descriptions__content) {
  overflow-wrap: anywhere;
}

.metrics-page :deep(.metrics-metric-name) {
  font-family: var(--font-mono);
  overflow-wrap: anywhere;
}

.metrics-value {
  font-variant-numeric: tabular-nums;
}
</style>
