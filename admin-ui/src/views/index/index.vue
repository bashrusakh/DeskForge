<template>
  <div class="dashboard">
    <server-health :health="health" @refresh="refreshHealth" />

    <el-card shadow="never" class="quick-connect-card">
      <div class="quick-connect-main">
        <div class="quick-connect-copy">
          <h1>{{ T('DashboardConnectTitle') }}</h1>
          <p>{{ T('DashboardConnectHelp') }}</p>
        </div>
        <div class="quick-connect-form">
          <el-input v-model="quickId" clearable :placeholder="T('DashboardDeviceId')" class="quick-id-input" @keyup.enter="connectNative">
            <template #prefix>
              <el-icon><Connection /></el-icon>
            </template>
          </el-input>
          <el-button type="primary" @click="connectNative" :disabled="!quickId">{{ T('DashboardConnect') }}</el-button>
          <el-button @click="openWebClient" :disabled="!quickId || !webClientEnabled">{{ T('ConfigWebClient') }}</el-button>
        </div>
      </div>
      <div class="quick-actions">
        <span class="quick-actions-label">{{ T('QuickActions') }}</span>
        <el-button text size="small" @click="$router.push('/admin/devices')">{{ T('AllDevices') }}</el-button>
        <el-button text size="small" @click="$router.push('/admin/users')">{{ T('Users') }}</el-button>
        <el-button text size="small" @click="$router.push('/admin/monitoring/login-logs')">{{ T('LoginHistory') }}</el-button>
        <el-button text size="small" @click="$router.push('/admin/server/config')">{{ T('ServerConfig') }}</el-button>
      </div>
    </el-card>

    <section class="kpi-panel" :aria-label="T('DashboardOverview')" :aria-busy="statsSnapshot.loading">
      <div class="dashboard-snapshot-controls kpi-panel__header">
        <strong class="kpi-panel__title">{{ T('DashboardOverview') }}</strong>
        <div class="kpi-panel__meta">
          <el-button size="small" :icon="Refresh" :loading="statsSnapshot.loading" :disabled="statsSnapshot.loading"
                     :aria-label="T('Refresh') + ' — ' + T('DashboardOverview')" @click="loadStats">{{ T('Refresh') }}</el-button>
          <span class="dashboard-snapshot-time">
            <template v-if="statsSnapshot.receivedAt">
              <template v-if="statsReceivedShort && statsReceivedFull">
                <cell-text
                    :text="T('DashboardReceivedAt', { time: statsReceivedShort })"
                    :detail="T('DashboardReceivedAt', { time: statsReceivedFull })"
                    always-hint
                />
              </template>
              <template v-else>{{ T('DashboardReceivedAt', { time: serverTimeStateLabel() }) }}</template>
            </template>
            <template v-else>{{ T('DashboardReceivedAt', { time: '—' }) }}</template>
          </span>
          <span class="dashboard-snapshot-time">
            <template v-if="presenceSnapshotAt">
              <template v-if="presenceSnapshotShort && presenceSnapshotFull">
                <cell-text
                    :text="T('DashboardPresenceSnapshotAt', { time: presenceSnapshotShort })"
                    :detail="T('DashboardPresenceSnapshotAt', { time: presenceSnapshotFull })"
                    always-hint
                />
              </template>
              <template v-else>{{ T('DashboardPresenceSnapshotAt', { time: serverTimeStateLabel() }) }}</template>
            </template>
            <template v-else>{{ T('DashboardPresenceSnapshotUnavailable') }}</template>
          </span>
        </div>
      </div>
      <div v-if="statsSnapshot.error" role="alert" class="dashboard-load-state">
        {{ T(statsSnapshot.receivedAt ? 'DashboardRefreshFailedPrevious' : 'FailedToLoad') }}
      </div>
      <div v-else-if="statsSnapshot.loading" role="status" :class="statsSnapshot.receivedAt ? 'visually-hidden' : 'dashboard-load-state'">{{ T('DashboardLoading') }}</div>
      <div class="kpi-grid">
        <div class="kpi-tile">
          <strong class="kpi-value">{{ stats.online_peers ?? '—' }} / {{ stats.total_peers ?? '—' }}</strong>
          <span class="kpi-label">{{ T('DeviceOnline') }} / {{ T('DashboardTotalDevices') }}</span>
        </div>
        <div class="kpi-tile">
          <strong class="kpi-value">{{ stats.offline_peers ?? '—' }} / {{ stats.unknown_peers ?? '—' }}</strong>
          <span class="kpi-label">{{ T('DeviceOffline') }} / {{ T('DashboardUnknown') }}</span>
        </div>
        <div class="kpi-tile">
          <strong class="kpi-value">{{ stats.total_users ?? '—' }}</strong>
          <span class="kpi-label">{{ T('TotalUsers') }}</span>
        </div>
        <div class="kpi-tile">
          <strong class="kpi-value">{{ stats.total_groups ?? '—' }}</strong>
          <span class="kpi-label">{{ T('TotalGroups') }}</span>
        </div>
        <div class="kpi-tile">
          <strong class="kpi-value">{{ stats.recent_logins ?? '—' }}</strong>
          <span class="kpi-label">{{ T('RecentLogins') }}</span>
        </div>
        <div class="kpi-tile">
          <strong class="kpi-value">{{ stats.total_logins ?? '—' }}</strong>
          <span class="kpi-label">{{ T('TotalLogins') }}</span>
        </div>
      </div>
    </section>

    <div class="dashboard-activity">
      <relay-activity :health="health" />
      <el-card shadow="never" class="login-card">
        <template #header>
          <div class="activity-header">
            <span class="card-title">{{ T('LoginHistory') }}</span>
            <router-link :to="{ name: 'LoginLog' }">{{ T('DashboardViewHistory') }}</router-link>
          </div>
        </template>
        <div class="dashboard-snapshot-controls">
          <el-button size="small" :icon="Refresh" :loading="logsSnapshot.loading" :disabled="logsSnapshot.loading"
                     :aria-label="T('Refresh') + ' — ' + T('LoginHistory')" @click="loadLogs">{{ T('Refresh') }}</el-button>
          <span class="dashboard-snapshot-time">
            <template v-if="logsSnapshot.receivedAt">
              <template v-if="logsReceivedShort && logsReceivedFull">
                <cell-text
                    :text="T('DashboardReceivedAt', { time: logsReceivedShort })"
                    :detail="T('DashboardReceivedAt', { time: logsReceivedFull })"
                    always-hint
                />
              </template>
              <template v-else>{{ T('DashboardReceivedAt', { time: serverTimeStateLabel() }) }}</template>
            </template>
            <template v-else>{{ T('DashboardReceivedAt', { time: '—' }) }}</template>
          </span>
        </div>
        <div v-if="logsSnapshot.error" role="alert" class="dashboard-load-state">
          {{ T(logsSnapshot.receivedAt ? 'DashboardRefreshFailedPrevious' : 'FailedToLoad') }}
        </div>
        <div v-else-if="logsSnapshot.loading" role="status" :class="logsSnapshot.receivedAt ? 'visually-hidden' : 'dashboard-load-state'">{{ T('DashboardLoading') }}</div>
        <div v-if="recentLogs.length" class="activity-list" :aria-busy="logsSnapshot.loading">
          <div v-for="log in recentLogs" :key="log.id" class="activity-item">
            <div class="activity-user">
              <strong>{{ accountLabel(log) }}</strong>
              <span>{{ loginMethod(log) }} · {{ loginClient(log) }}<template v-if="log.device_id"> · {{ log.device_id }}</template></span>
            </div>
            <span class="activity-time"><server-date v-bind="activityDateProps(log)" /></span>
          </div>
        </div>
        <el-empty v-else-if="logsSnapshot.receivedAt" :description="T('DashboardNoActivity')" />
      </el-card>
    </div>
  </div>
</template>

<script>
import { computed, defineComponent, onMounted, reactive, ref } from 'vue'
import { stats as fetchStats } from '@/api/dashboard'
import { list as fetchLoginLogs } from '@/api/login_log'
import { Connection, Refresh } from '@element-plus/icons-vue'
import { loadAllUsers } from '@/global'
import { T } from '@/utils/i18n'
import { useAppStore } from '@/store/app'
import { connectByClient } from '@/utils/peer'
import { normalizeDeviceId } from '@/utils/deviceConnection.mjs'
import { useServerTime } from '@/composables/useServerTime'
import { serverTimeStateKey } from '@/utils/serverTime.mjs'
import { dateCellProps } from '@/components/ui/dataTableColumns.mjs'
import CellText from '@/components/ui/CellText.vue'
import ServerDate from '@/components/ui/ServerDate.vue'
import ServerHealth from '@/components/dashboard/ServerHealth.vue'
import RelayActivity from '@/components/dashboard/RelayActivity.vue'
import { useServerHealth } from '@/components/dashboard/useServerHealth'
import { createSnapshotLoader, readDashboardStats, readDashboardLogs } from '@/utils/dashboardSnapshots.mjs'

export default defineComponent({
  name: 'Home',
  components: { Connection, ServerHealth, RelayActivity, CellText, ServerDate },
  setup () {
    const appStore = useAppStore()
    const serverTime = useServerTime()
    const serverTimeStateLabel = () => T(serverTimeStateKey(serverTime.state.value))
    const { state: health, refreshNow: refreshHealth } = useServerHealth()
    const { allUsers, getAllUsers } = loadAllUsers()
    const accountLabel = log => allUsers.value?.find(user => user.id === log.user_id)?.username || (log.user_id ? T('DashboardAccountId', { id: log.user_id }) : T('DashboardUnknown'))
    const loginMethod = log => T(({ account: 'DashboardLoginPassword', oauth: 'DashboardLoginFederated' })[log.type] || 'DashboardUnknown')
    const loginClient = log => T(({ webadmin: 'DashboardClientAdmin', webclient: 'ConfigWebClient', app: 'DashboardClientNative', client: 'DashboardClientNative' })[log.client] || 'DashboardUnknown')
    const statsSnapshot = reactive({ data: {}, loading: false, error: false, receivedAt: null })
    const logsSnapshot = reactive({ data: [], loading: false, error: false, receivedAt: null })
    const stats = computed(() => statsSnapshot.data)
    const presenceSnapshotAt = computed(() => {
      const value = stats.value.snapshot_at
      return Number.isSafeInteger(value) && value > 0 ? value : null
    })
    const receivedShort = value => value && serverTime.ready.value
      ? serverTime.formatShort(value, { unit: 'milliseconds' })
      : null
    const receivedFull = value => value && serverTime.ready.value
      ? serverTime.formatFull(value, { unit: 'milliseconds' })
      : null
    const statsReceivedShort = computed(() => receivedShort(statsSnapshot.receivedAt))
    const statsReceivedFull = computed(() => receivedFull(statsSnapshot.receivedAt))
    const logsReceivedShort = computed(() => receivedShort(logsSnapshot.receivedAt))
    const logsReceivedFull = computed(() => receivedFull(logsSnapshot.receivedAt))
    const presenceSnapshotShort = computed(() => presenceSnapshotAt.value && serverTime.ready.value
      ? serverTime.formatShort(presenceSnapshotAt.value)
      : null)
    const presenceSnapshotFull = computed(() => presenceSnapshotAt.value && serverTime.ready.value
      ? serverTime.formatFull(presenceSnapshotAt.value)
      : null)
    const activityDateProps = log => dateCellProps(log, { prop: 'created_at' })
    const recentLogs = computed(() => logsSnapshot.data)
    const quickId = ref('')
    const webClientEnabled = computed(() => Number(appStore.setting.appConfig.web_client) === 1)

    const loadStats = createSnapshotLoader(statsSnapshot, fetchStats, readDashboardStats)
    const loadLogs = createSnapshotLoader(logsSnapshot,
      () => fetchLoginLogs({ page: 1, page_size: 10, sort_by: 'created_at', sort_order: 'desc' }),
      readDashboardLogs)

    const connectNative = () => {
      const id = normalizeDeviceId(quickId.value)
      if (id) {
        connectByClient(id)
      }
    }

    const openWebClient = () => {
      const id = normalizeDeviceId(quickId.value)
      if (id && webClientEnabled.value) {
        // web client is served by this same Go API → use the origin the user is on,
        // not the configured api-server (which may be loopback). See ConfigJs.
        window.open(`${window.location.origin}/webclient/#/${id}`)
      }
    }

    onMounted(() => { loadStats(); loadLogs(); getAllUsers() })

    return {
      Refresh,
      health, refreshHealth,
      stats,
      presenceSnapshotAt, presenceSnapshotShort, presenceSnapshotFull,
      statsReceivedShort, statsReceivedFull, logsReceivedShort, logsReceivedFull,
      serverTimeStateLabel, activityDateProps,
      recentLogs,
      accountLabel, loginMethod, loginClient,
      statsSnapshot, logsSnapshot, loadStats, loadLogs,
      quickId,
      webClientEnabled,
      connectNative,
      openWebClient,
      T,
    }
  },
})
</script>

<style scoped lang="scss">
.dashboard {
  .quick-connect-card {
    --el-card-padding: 14px 16px;
    margin-bottom: 16px;
    min-width: 0;
  }

  .quick-connect-main {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 10px 20px;
    align-items: center;
  }

  .quick-connect-copy {
    min-width: 0;
  }

  h1 {
    margin: 0;
    color: var(--color-text);
    font-size: var(--font-size-h1);
    line-height: var(--line-height-h1);
    letter-spacing: -0.02em;
    overflow-wrap: break-word;
  }

  .quick-connect-copy p {
    margin: 4px 0 0;
    color: var(--color-muted);
    font-size: var(--font-size-secondary);
    line-height: var(--line-height-secondary);
  }

  .quick-connect-form {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 8px;
    min-width: 0;

    .quick-id-input {
      flex: 1 1 190px;
      min-width: 160px;
      max-width: 240px;

      :deep(.el-input__wrapper) {
        background: var(--color-input-bg);
        font-family: var(--font-mono);
      }
    }

    .el-button {
      margin-left: 0;
    }
  }

  .quick-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 2px 6px;
    min-width: 0;
    margin-top: 10px;
    padding-top: 8px;
    border-top: 1px solid var(--color-border);

    .quick-actions-label {
      margin-right: 4px;
      color: var(--color-muted);
      font-size: 12px;
      font-weight: 600;
    }

    .el-button {
      height: auto;
      min-height: 24px;
      margin-left: 0;
      padding: 4px 6px;
    }
  }

  .dashboard-snapshot-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px 10px;
    min-width: 0;
  }

  .dashboard-snapshot-time {
    display: inline-block;
    min-width: 0;
    max-width: 100%;
    color: var(--color-muted);
    font-size: 12px;
    overflow-wrap: break-word;
  }

  .dashboard-load-state {
    margin: 6px 0 0;
    color: var(--color-muted);
    font-size: 13px;
  }

  .kpi-panel {
    min-width: 0;
    margin-bottom: 16px;
    padding: 12px 16px;
    border: 1px solid var(--color-border);
    border-radius: var(--radius-lg);
    background: var(--color-surface);
    box-shadow: var(--shadow-card);
  }

  .kpi-panel__header {
    justify-content: space-between;
    margin-bottom: 10px;
  }

  .kpi-panel__title {
    color: var(--color-text);
    font-size: var(--font-size-section);
    font-weight: 700;
    line-height: var(--line-height-section);
  }

  .kpi-panel__meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: flex-end;
    gap: 6px 10px;
    min-width: 0;
  }

  .kpi-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
    gap: 10px;
    align-items: stretch;
    min-width: 0;
  }

  .kpi-tile {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
    padding: 9px 10px;
    border: 1px solid var(--color-border);
    border-radius: var(--radius-md);
    background: var(--color-surface-2);
  }

  .kpi-value {
    color: var(--color-text);
    font-size: 20px;
    font-weight: 700;
    line-height: 1.2;
    font-variant-numeric: tabular-nums;
    overflow-wrap: break-word;
  }

  .kpi-label {
    color: var(--color-muted);
    font-size: 11px;
    line-height: 1.35;
    overflow-wrap: break-word;
  }

  .dashboard-activity {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 16px;
    align-items: stretch;
    min-width: 0;
  }

  .login-card {
    --el-card-padding: 14px 16px;
    display: flex;
    flex-direction: column;
    height: 100%;
    min-width: 0;

    :deep(.el-card__body) {
      display: flex;
      flex: 1 1 auto;
      flex-direction: column;
      min-width: 0;
    }

    :deep(.el-card__header) {
      padding: 12px 16px;
      border-bottom: 1px solid var(--color-border);
    }
  }

  .activity-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .activity-header a {
    color: var(--color-primary);
    font-size: 13px;
  }

  .card-title {
    font-weight: 600;
  }

  .activity-user {
    display: flex;
    flex-direction: column;
    gap: 3px;
    min-width: 0;
    overflow-wrap: break-word;
  }

  .activity-user span {
    color: var(--color-muted);
    font-size: 12px;
  }

  .activity-list {
    margin-top: 8px;

    .activity-item {
      display: flex;
      align-items: center;
      gap: 8px;
      padding: 6px 0;
      border-bottom: 1px solid var(--color-border);

      .activity-user {
        flex: 1;
        font-size: 13px;
      }

      .activity-time {
        min-width: 0;
        max-width: 100%;
        color: var(--color-muted);
        font-size: 12px;
        white-space: nowrap;
      }
    }
  }
}

@media (max-width: 1024px) {
  .dashboard .dashboard-activity {
    grid-template-columns: minmax(0, 1fr);
  }

  .dashboard .quick-connect-main {
    grid-template-columns: minmax(0, 1fr);
  }

  .dashboard .quick-connect-form {
    justify-content: flex-start;
  }
}

@media (max-width: 640px) {
  .dashboard .activity-list .activity-item {
    flex-wrap: wrap;
  }

  .dashboard .quick-connect-form .el-button,
  .dashboard .quick-connect-form .quick-id-input {
    width: 100%;
    max-width: none;
  }
}
</style>
