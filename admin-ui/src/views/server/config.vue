<template>
  <div class="server-config">
    <page-header
        :title="T('ServerConfig')"
        subtitle="Read-only server endpoints and feature flags used by the admin UI, API, and web client."
        eyebrow="Server"
    >
      <template #actions>
        <el-button :loading="loading" @click="loadData">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>
    <div v-if="loading" role="status">{{ T('DashboardLoading') }}</div>
    <el-alert v-else-if="error" :title="T('FailedToLoad')" type="error" :closable="false" show-icon />
    <el-row v-else :gutter="20">
      <el-col :xs="24" :lg="12">
        <page-section :title="T('ServerConfig')" subtitle="Connection endpoints and public key material.">
          <el-descriptions :column="1" border v-loading="loading">
            <el-descriptions-item :label="T('Host')">
              <code>{{ cfg.id_server || '-' }}</code>
            </el-descriptions-item>
            <el-descriptions-item label="Key">
              <code>{{ cfg.key ? cfg.key.substring(0, 20) + '...' : '-' }}</code>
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
        <page-section :title="T('System')" subtitle="Runtime features exposed by the server.">
          <el-descriptions :column="1" border v-loading="loading">
            <el-descriptions-item label="Title">
              <span>{{ cfg.title || '-' }}</span>
            </el-descriptions-item>
            <el-descriptions-item label="Web Client">
              <el-tag :type="featureState(cfg.web_client) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.web_client)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item :label="T('Register')">
              <el-tag :type="featureState(cfg.register) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.register)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="Swagger">
              <el-tag :type="featureState(cfg.show_swagger) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.show_swagger)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="Personal API">
              <el-tag :type="featureState(cfg.personal) === 'Available' ? 'success' : 'info'" size="small">{{ T(featureState(cfg.personal)) }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="Language">
              <span>{{ cfg.lang || '—' }}</span>
            </el-descriptions-item>
            <el-descriptions-item label="Token Expiry">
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
import { all as fetchAllConfig } from '@/api/config'
import { T } from '@/utils/i18n'
import { featureState } from '@/utils/dashboardState'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'

export default defineComponent({
  name: 'ServerConfig',
  components: { PageHeader, PageSection },
  setup () {
    const cfg = ref({})
    const loading = ref(true)
    const error = ref(false)

    const loadData = async () => {
      loading.value = true
      error.value = false
      cfg.value = {}
      try {
        const res = await fetchAllConfig()
        if (!res?.data || typeof res.data !== 'object' || Array.isArray(res.data)) throw new Error('Invalid configuration response')
        cfg.value = res.data
      } catch (e) {
        // Bounded diagnostic: the raw AxiosError carries config.headers['api-token'].
        console.error('Failed to load server config:', e?.message || String(e))
        error.value = true
      } finally {
        loading.value = false
      }
    }

    onMounted(loadData)

    return { cfg, loading, error, loadData, featureState, T }
  },
})
</script>

<style scoped lang="scss">
.server-config {
  code {
    padding: 3px 6px;
    border-radius: 8px;
    background: var(--color-code-bg);
    color: var(--color-text);
    font-family: var(--font-mono);
    font-size: 12px;
  }
}
</style>
