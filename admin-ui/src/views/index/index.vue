<template>
  <div class="dashboard">
    <section class="quick-connect-panel">
      <div class="quick-connect-copy">
        <div class="panel-kicker">
          {{ T('RemoteAccessConsole') }}
        </div>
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
        <el-button text @click="$router.push('/admin/devices')">{{ T('AllDevices') }}</el-button>
      </div>
    </section>

    <server-health />

    <div class="dashboard-snapshot-controls">
      <strong>{{ T('DashboardOverview') }}</strong>
      <el-button :loading="statsSnapshot.loading" :disabled="statsSnapshot.loading"
                 :aria-label="T('Refresh') + ' — ' + T('DashboardOverview')" @click="loadStats">{{ T('Refresh') }}</el-button>
      <span class="dashboard-snapshot-time">{{ T('DashboardReceivedAt', { time: statsSnapshot.receivedAt || '—' }) }}</span>
    </div>
    <div v-if="statsSnapshot.error" role="alert" class="dashboard-load-state">
      {{ T(statsSnapshot.receivedAt ? 'DashboardRefreshFailedPrevious' : 'FailedToLoad') }}
    </div>
    <div v-else-if="statsSnapshot.loading" role="status" class="dashboard-load-state">{{ T('DashboardLoading') }}</div>
    <section class="overview-grid" :aria-label="T('DashboardOverview')" :aria-busy="statsSnapshot.loading">
      <el-card shadow="never" class="overview-card">
        <h2>{{ T('DashboardPresence') }}</h2>
        <p>{{ T('DashboardPresenceHelp') }}</p>
        <div class="metric-grid">
          <div class="metric metric-primary">
            <strong>{{ stats.total_peers ?? '—' }}</strong><span>{{ T('DashboardTotalDevices') }}</span>
          </div>
          <div class="metric">
            <strong>{{ stats.online_peers ?? '—' }}</strong><span>{{ T('DeviceOnline') }}</span>
          </div>
          <div class="metric">
            <strong>{{ stats.offline_peers ?? '—' }}</strong><span>{{ T('DeviceOffline') }}</span>
          </div>
          <div class="metric">
            <strong>{{ stats.unknown_peers ?? '—' }}</strong><span>{{ T('DashboardUnknown') }}</span>
          </div>
        </div>
        <p class="overview-snapshot">
          {{ presenceSnapshotAt ? T('DashboardPresenceSnapshotAt', { time: presenceSnapshotAt }) : T('DashboardPresenceSnapshotUnavailable') }}
        </p>
      </el-card>
      <el-card shadow="never" class="overview-card">
        <h2>{{ T('DashboardAccountActivity') }}</h2>
        <div class="metric-grid metric-grid-secondary">
          <div class="metric"><strong>{{ stats.total_users ?? '—' }}</strong><span>{{ T('TotalUsers') }}</span></div>
          <div class="metric"><strong>{{ stats.total_groups ?? '—' }}</strong><span>{{ T('TotalGroups') }}</span></div>
          <div class="metric"><strong>{{ stats.recent_logins ?? '—' }}</strong><span>{{ T('RecentLogins') }}</span></div>
          <div class="metric"><strong>{{ stats.total_logins ?? '—' }}</strong><span>{{ T('TotalLogins') }}</span></div>
        </div>
      </el-card>
    </section>

    <el-row :gutter="20" class="dashboard-grid">
      <el-col :xs="24" :lg="12">
        <el-card shadow="hover">
          <template #header>
            <span class="card-title">{{ T('QuickActions') }}</span>
          </template>
          <div class="quick-actions">
            <el-button @click="$router.push('/admin/devices')">{{ T('AllDevices') }}</el-button>
            <el-button @click="$router.push('/admin/users')">{{ T('Users') }}</el-button>
            <el-button @click="$router.push('/admin/monitoring/login-logs')">{{ T('LoginHistory') }}</el-button>
            <el-button @click="$router.push('/admin/server/config')">{{ T('ServerConfig') }}</el-button>
          </div>
        </el-card>
      </el-col>
      <el-col :xs="24" :lg="12">
        <el-card shadow="hover">
          <template #header>
            <div class="activity-header">
              <span class="card-title">{{ T('LoginHistory') }}</span>
              <router-link :to="{ name: 'LoginLog' }">{{ T('DashboardViewHistory') }}</router-link>
            </div>
          </template>
          <div class="dashboard-snapshot-controls">
            <el-button :loading="logsSnapshot.loading" :disabled="logsSnapshot.loading"
                       :aria-label="T('Refresh') + ' — ' + T('LoginHistory')" @click="loadLogs">{{ T('Refresh') }}</el-button>
            <span class="dashboard-snapshot-time">{{ T('DashboardReceivedAt', { time: logsSnapshot.receivedAt || '—' }) }}</span>
          </div>
          <div v-if="logsSnapshot.error" role="alert" class="dashboard-load-state">
            {{ T(logsSnapshot.receivedAt ? 'DashboardRefreshFailedPrevious' : 'FailedToLoad') }}
          </div>
          <div v-else-if="logsSnapshot.loading" role="status" class="dashboard-load-state">{{ T('DashboardLoading') }}</div>
          <div v-if="recentLogs.length" class="activity-list" :aria-busy="logsSnapshot.loading">
            <div v-for="log in recentLogs" :key="log.id" class="activity-item">
              <div class="activity-user">
                <strong>{{ accountLabel(log) }}</strong>
                <span>{{ loginMethod(log) }} · {{ loginClient(log) }}<template v-if="log.device_id"> · {{ log.device_id }}</template></span>
              </div>
              <span class="activity-time">{{ log.created_at || '—' }}</span>
            </div>
          </div>
          <el-empty v-else-if="logsSnapshot.receivedAt" :description="T('DashboardNoActivity')" />
        </el-card>
      </el-col>
    </el-row>
  </div>
</template>

<script>
import { computed, defineComponent, onMounted, reactive, ref } from 'vue'
import { stats as fetchStats } from '@/api/dashboard'
import { list as fetchLoginLogs } from '@/api/login_log'
import { Connection } from '@element-plus/icons-vue'
import { loadAllUsers } from '@/global'
import { T } from '@/utils/i18n'
import { useAppStore } from '@/store/app'
import { connectByClient } from '@/utils/peer'
import { normalizeDeviceId } from '@/utils/deviceConnection.mjs'
import { peerInstant } from '@/utils/peerPresence.mjs'
import ServerHealth from '@/components/dashboard/ServerHealth.vue'
import { createSnapshotLoader, readDashboardStats, readDashboardLogs } from '@/utils/dashboardSnapshots.mjs'

export default defineComponent({
  name: 'Home',
  components: { Connection, ServerHealth },
  setup () {
    const appStore = useAppStore()
    const { allUsers, getAllUsers } = loadAllUsers()
    const accountLabel = log => allUsers.value?.find(user => user.id === log.user_id)?.username || (log.user_id ? T('DashboardAccountId', { id: log.user_id }) : T('DashboardUnknown'))
    const loginMethod = log => T(({ account: 'DashboardLoginPassword', oauth: 'DashboardLoginFederated' })[log.type] || 'DashboardUnknown')
    const loginClient = log => T(({ webadmin: 'DashboardClientAdmin', webclient: 'ConfigWebClient', app: 'DashboardClientNative', client: 'DashboardClientNative' })[log.client] || 'DashboardUnknown')
    const statsSnapshot = reactive({ data: {}, loading: false, error: false, receivedAt: null })
    const logsSnapshot = reactive({ data: [], loading: false, error: false, receivedAt: null })
    const stats = computed(() => statsSnapshot.data)
    const presenceSnapshotAt = computed(() => peerInstant(stats.value.snapshot_at))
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
      stats,
      presenceSnapshotAt,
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
  .quick-connect-panel {
    position: relative;
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(360px, 0.9fr);
    gap: 24px;
    align-items: end;
    margin-bottom: 20px;
    padding: 28px;
    overflow: hidden;
    border: 1px solid var(--color-border);
    border-radius: 24px;
    background:
      linear-gradient(135deg, color-mix(in srgb, var(--color-primary) 12%, transparent), transparent 46%),
      var(--color-surface);
    box-shadow: var(--shadow-card);

    &::after {
      content: '';
      position: absolute;
      right: -90px;
      top: -120px;
      width: 260px;
      height: 260px;
      border: 1px solid color-mix(in srgb, var(--color-primary) 28%, transparent);
      border-radius: 999px;
      box-shadow: 0 0 0 34px color-mix(in srgb, var(--color-primary) 7%, transparent);
      pointer-events: none;
    }
  }

  .quick-connect-copy,
  .quick-connect-form {
    position: relative;
    z-index: 1;
  }

  .panel-kicker {
    display: flex;
    align-items: center;
    gap: 8px;
    margin-bottom: 10px;
    color: var(--color-muted);
    font-family: var(--font-mono);
    font-size: 12px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
  }

  h1 {
    margin: 0;
    color: var(--color-text);
    font-size: clamp(28px, 4vw, 42px);
    line-height: 1;
    letter-spacing: -0.04em;
  }

  p {
    max-width: 560px;
    margin: 12px 0 0;
    color: var(--color-muted);
    font-size: 15px;
    line-height: 1.6;
  }

  .quick-connect-form {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
    justify-content: flex-end;

    .quick-id-input {
      flex: 1 1 190px;
      min-width: 190px;

      :deep(.el-input__wrapper) {
        min-height: 42px;
        background: var(--color-bg);
        font-family: var(--font-mono);
      }
    }
  }

  .dashboard-load-state { margin: 0 0 12px; color: var(--color-muted); }
  .dashboard-snapshot-controls { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 12px; }
  .dashboard-snapshot-time { color: var(--color-muted); font-size: 13px; overflow-wrap: anywhere; min-width: 0; }

  .overview-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 16px;
    margin-bottom: 20px;
  }
  .overview-card h2 { margin: 0; font-size: 16px; font-weight: 600; color: var(--color-text); }
  .overview-card p { margin: 4px 0 16px; font-size: 13px; }
  .overview-card .overview-snapshot { margin: 16px 0 0; color: var(--color-muted); overflow-wrap: anywhere; }
  .metric-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
  .metric-grid-secondary { grid-template-columns: repeat(2, minmax(0, 1fr)); margin-top: 16px; }
  .metric { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
  .metric strong { font-size: 24px; color: var(--color-text); font-variant-numeric: tabular-nums; }
  .metric-primary strong { font-size: 32px; }
  .metric span { font-size: 13px; color: var(--color-muted); }
  .activity-header { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; }
  .activity-header a { color: var(--color-primary); font-size: 13px; }
  .activity-user { display: flex; flex-direction: column; gap: 3px; min-width: 0; overflow-wrap: anywhere; }
  .activity-user span { color: var(--color-muted); font-size: 12px; }

  .dashboard-grid {
    row-gap: 20px;
  }

  .quick-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
  }

  .activity-list {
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
        color: var(--color-muted);
        font-size: 12px;
      }
    }
  }

  .card-title {
    font-weight: 600;
  }
}

@media (max-width: 1024px) {
  .dashboard .quick-connect-panel {
    grid-template-columns: 1fr;
  }

  .dashboard .quick-connect-form {
    justify-content: flex-start;
  }
}

@media (max-width: 640px) {
  .dashboard .overview-grid { grid-template-columns: minmax(0, 1fr); }
  .dashboard .metric-grid-secondary { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .dashboard .activity-item { flex-wrap: wrap; }
  .dashboard .quick-connect-panel {
    padding: 20px;
  }

  .dashboard .quick-connect-form .el-button,
  .dashboard .quick-connect-form .quick-id-input {
    width: 100%;
  }
}
</style>
