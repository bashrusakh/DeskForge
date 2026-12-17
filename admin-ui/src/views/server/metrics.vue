<template>
  <div class="metrics-page">
    <page-header :title="T('Metrics')" :subtitle="T('MetricsPageHelp')" :eyebrow="T('Server')">
      <template #actions>
        <el-button :loading="loading" @click="load">{{ T('Refresh') }}</el-button>
        <el-button :type="paused ? 'warning' : ''" :aria-pressed="paused" @click="togglePause">
          {{ paused ? T('MetricsResume') : T('MetricsPause') }}
        </el-button>
      </template>
    </page-header>

    <div class="metrics-toolbar">
      <el-tag v-if="paused" type="info" size="small">{{ T('MetricsPaused') }}</el-tag>
      <span v-else class="metrics-muted">{{ T('MetricsAutoRefresh', { seconds: refreshSeconds }) }}</span>
      <span class="metrics-muted" aria-live="polite">
        {{ lastUpdated ? T('MetricsUpdatedAt', { time: lastUpdatedText }) : '—' }}
      </span>
    </div>

    <div v-if="loading && !snapshot" class="metrics-muted" role="status">{{ T('DashboardLoading') }}</div>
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
        <el-descriptions :column="1" border size="small">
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
          <el-table :data="api.rate_limit_denials" size="small" border :empty-text="T('MetricsNoDenials')">
            <el-table-column prop="class" :label="T('MetricsClass')" />
            <el-table-column prop="scope" :label="T('MetricsScope')" />
            <el-table-column prop="count" :label="T('MetricsCount')" align="right" width="120" />
          </el-table>
        </div>

        <div v-if="api.database" class="metrics-block">
          <div class="metrics-subtitle">{{ T('MetricsDatabasePool') }}</div>
          <el-descriptions :column="1" border size="small">
            <el-descriptions-item v-for="field in DB_FIELDS" :key="field.key" :label="T(field.label)">
              {{ formatValue(api.database[field.key]) }}
            </el-descriptions-item>
          </el-descriptions>
        </div>
      </page-section>

      <page-section
          v-for="server in servers"
          :key="server.key"
          :title="T(server.label)"
          :subtitle="T('MetricsServerHelp')"
      >
        <div class="metrics-server-head">
          <el-tag :type="server.data.available ? 'success' : 'danger'" size="small">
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
            <div class="metrics-kv">
              <template v-for="entry in group.entries" :key="entry.name">
                <code class="metrics-kv__name">{{ entry.name }}</code>
                <span class="metrics-kv__value">{{ entry.value }}</span>
              </template>
            </div>
          </div>
        </div>
      </page-section>
    </template>
  </div>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { T } from '@/utils/i18n'
import { metrics as fetchMetrics } from '@/api/metrics'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'

const REFRESH_MS = 10 * 1000
const refreshSeconds = REFRESH_MS / 1000
// Same bound the API applies to a server metrics error text.
const MAX_ERROR_TEXT = 200

const DB_FIELDS = [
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
const METRIC_GROUPS = [
  { key: 'admission', label: 'MetricsGroupAdmission', match: /admission|reject|drop/ },
  { key: 'bandwidth', label: 'MetricsGroupBandwidth', match: /bandwidth|fair_share/ },
  { key: 'accounting', label: 'MetricsGroupAccounting', match: /_total$|sessions|bytes/ },
  { key: 'capacity', label: 'MetricsGroupCapacity', match: /connection|peer|pending|active|limit|memory|online|registered/ },
  { key: 'other', label: 'MetricsGroupOther', match: null },
]

const snapshot = ref(null)
const loading = ref(false)
const error = ref('')
const lastUpdated = ref(null)
const paused = ref(false)

let timer = null
let inFlight = false

const bounded = text => {
  const value = String(text || '').trim()
  return value.length > MAX_ERROR_TEXT ? value.slice(0, MAX_ERROR_TEXT) : value
}

const errorText = e => {
  const message = e?.response?.data?.message || e?.data?.message || e?.message || ''
  return bounded(message) || T('FailedToLoad')
}

const formatValue = value => {
  if (value === null || value === undefined || value === '') return '—'
  if (typeof value === 'boolean') return value ? T('MetricsTrue') : T('MetricsFalse')
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) ? value.toLocaleString() : String(value)
  }
  return String(value)
}

const formatUptime = seconds => {
  if (!Number.isFinite(seconds) || seconds < 0) return '—'
  let rest = Math.floor(seconds)
  const parts = []
  for (const [key, size] of [
    ['MetricsDurationDay', 86400],
    ['MetricsDurationHour', 3600],
    ['MetricsDurationMinute', 60],
  ]) {
    const count = Math.floor(rest / size)
    rest %= size
    if (count > 0) parts.push(T(key, { count }))
  }
  parts.push(T('MetricsDurationSecond', { count: rest }))
  return parts.join(' ')
}

const groupMetrics = metrics => {
  const buckets = new Map()
  Object.entries(metrics).forEach(([name, value]) => {
    const rule = METRIC_GROUPS.find(group => !group.match || group.match.test(name))
    if (!buckets.has(rule.key)) buckets.set(rule.key, { key: rule.key, label: rule.label, entries: [] })
    buckets.get(rule.key).entries.push({ name, value: formatValue(value) })
  })
  return METRIC_GROUPS
    .filter(group => buckets.has(group.key))
    .map(group => {
      const bucket = buckets.get(group.key)
      bucket.entries.sort((a, b) => a.name.localeCompare(b.name))
      return bucket
    })
}

// An unavailable server is unknown, never zero: its metrics are dropped even
// if a malformed response carries some.
const normalizeServer = raw => {
  const source = raw && typeof raw === 'object' ? raw : {}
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

const api = computed(() => {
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

const lastUpdatedText = computed(() => lastUpdated.value ? lastUpdated.value.toLocaleTimeString() : '')

const load = async () => {
  if (inFlight) return
  inFlight = true
  loading.value = true
  error.value = ''
  try {
    const res = await fetchMetrics()
    snapshot.value = res?.data && typeof res.data === 'object' ? res.data : {}
    lastUpdated.value = new Date()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
    inFlight = false
  }
}

const stopTimer = () => {
  if (timer !== null) {
    clearInterval(timer)
    timer = null
  }
}

const startTimer = () => {
  stopTimer()
  timer = setInterval(load, REFRESH_MS)
}

const togglePause = () => {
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
  gap: 16px;
}

.metrics-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  margin-top: -6px;
}

.metrics-muted {
  color: var(--color-muted);
  font-size: 13px;
  overflow-wrap: anywhere;
}

.metrics-block {
  margin-top: 16px;
}

.metrics-subtitle {
  margin-bottom: 8px;
  color: var(--color-text);
  font-size: 13px;
  font-weight: 700;
}

.metrics-server-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  margin-bottom: 12px;
}

.metrics-groups {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.metrics-kv {
  display: grid;
  grid-template-columns: minmax(0, 1.1fr) minmax(0, 1fr);
  overflow: hidden;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
}

.metrics-kv__name,
.metrics-kv__value {
  padding: 6px 10px;
  border-bottom: 1px solid var(--color-border);
  font-size: 12px;
  overflow-wrap: anywhere;
}

.metrics-kv__name {
  background: var(--color-surface-2);
  color: var(--color-muted);
  font-family: var(--font-mono);
}

.metrics-kv__value {
  font-variant-numeric: tabular-nums;
}

.metrics-kv > :nth-last-child(-n + 2) {
  border-bottom: none;
}
</style>
