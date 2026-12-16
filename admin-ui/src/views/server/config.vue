<template>
  <div class="server-config">
    <page-header
        :title="T('ServerConfig')"
        :subtitle="T('ConfigReadOnlyHelp')"
    >
      <template #actions>
        <el-button :icon="Refresh" :loading="loading" :disabled="loading" @click="loadData">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>
    <div v-if="loading" role="status" class="visually-hidden">{{ T('DashboardLoading') }}</div>
    <el-alert v-if="error" :title="T('FailedToLoad')" type="error" :closable="false" show-icon />
    <el-row v-else :gutter="20" :aria-busy="loading">
      <el-col :xs="24" :lg="12">
        <page-section :title="T('ConfigEndpointsTitle')" :subtitle="T('ConfigEndpointsHelp')">
          <el-descriptions :column="1" border>
            <el-descriptions-item :label="T('Host')">
              <code>{{ cfg.id_server || '-' }}</code>
            </el-descriptions-item>
            <el-descriptions-item :label="T('ConfigPublicKey')">
              <div v-if="cfg.key" class="public-key">
                <code>{{ cfg.key }}</code>
                <el-button size="small" :disabled="loading" @click="copyPublicKey">{{ T('ConfigCopyKey') }}</el-button>
              </div>
              <span v-else>—</span>
            </el-descriptions-item>
            <el-descriptions-item :label="T('RelayServer')">
              <code>{{ cfg.relay_server || '-' }}</code>
            </el-descriptions-item>
            <el-descriptions-item :label="T('ApiServer')">
              <code>{{ cfg.api_server || '-' }}</code>
            </el-descriptions-item>
            <el-descriptions-item label="WebSocket">
              <code>{{ cfg.ws_host || '-' }}</code>
            </el-descriptions-item>
          </el-descriptions>
        </page-section>
      </el-col>
      <el-col :xs="24" :lg="12">
        <page-section :title="T('System')" :subtitle="T('ConfigFeaturesHelp')">
          <el-descriptions :column="1" border>
            <el-descriptions-item :label="T('ConfigTitle')">
              <span>{{ cfg.title || '-' }}</span>
            </el-descriptions-item>
            <el-descriptions-item :label="T('ConfigWebClient')">
              <el-tag :type="featureState(cfg.web_client) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.web_client)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item :label="T('Register')">
              <el-tag :type="featureState(cfg.register) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.register)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="Swagger">
              <el-tag :type="featureState(cfg.show_swagger) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.show_swagger)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item :label="T('ConfigPersonalApi')">
              <el-tag :type="featureState(cfg.personal) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.personal)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item :label="T('ConfigLanguage')">
              <span>{{ cfg.lang || '—' }}</span>
            </el-descriptions-item>
            <el-descriptions-item :label="T('ConfigTokenExpiry')">
              <span>{{ cfg.token_expire ?? '—' }}</span>
            </el-descriptions-item>
          </el-descriptions>
        </page-section>
      </el-col>
    </el-row>
  </div>
</template>

<script>
import { defineComponent, ref, onMounted } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import { all as fetchAllConfig } from '@/api/config'
import { T } from '@/utils/i18n'
import { handleClipboard } from '@/utils/clipboard'
import { featureState } from '@/utils/dashboardState'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'

export default defineComponent({
  name: 'ServerConfig',
  components: { PageHeader, PageSection },
  setup () {
    const cfg = ref({})
    const loading = ref(false)
    const error = ref(false)

    const loadData = async () => {
      if (loading.value) return
      loading.value = true
      error.value = false
      try {
        const res = await fetchAllConfig()
        if (!res?.data || typeof res.data !== 'object' || Array.isArray(res.data)) throw new Error('Invalid configuration response')
        cfg.value = res.data
      } catch (e) {
        // Bounded diagnostic: the raw AxiosError carries config.headers['api-token'].
        console.error('Failed to load server config:', e?.message || String(e))
        cfg.value = {}
        error.value = true
      } finally {
        loading.value = false
      }
    }

    const copyPublicKey = event => {
      if (!loading.value && cfg.value.key) handleClipboard(cfg.value.key, event)
    }

    onMounted(loadData)

    return { cfg, loading, error, loadData, featureState, copyPublicKey, Refresh, T }
  },
})
</script>

<style scoped lang="scss">
.server-config {
  .public-key { display: flex; flex-direction: column; align-items: flex-start; gap: 8px; min-width: 0; }
  code { overflow-wrap: anywhere; white-space: normal;
    padding: 3px 6px;
    border-radius: 8px;
    background: var(--color-code-bg);
    color: var(--color-text);
    font-family: var(--font-mono);
    font-size: 12px;
  }
}
</style>
