<template>
  <div class="server-config">
    <page-header
        :title="T('ServerConfig')"
        :subtitle="T('ProductSettingsHelp')"
    >
      <template #actions>
        <el-button ref="refreshButton" :icon="Refresh" :loading="loading || refreshing" :disabled="loading || refreshing" @click="refreshAll">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>
    <product-settings-editor ref="editor">
      <template #public-key>
        <page-section :title="T('ConfigPublicKey')" :subtitle="T('ProductPublicKeyHelp')">
          <div v-if="loading" role="status" class="visually-hidden">{{ T('DashboardLoading') }}</div>
          <el-alert v-if="error" :title="T('FailedToLoad')" type="error" :closable="false" show-icon />
          <div v-else-if="cfg.key" class="public-key">
            <code>{{ cfg.key }}</code>
            <el-button size="small" :disabled="loading" @click="copyPublicKey">{{ T('ConfigCopyKey') }}</el-button>
          </div>
          <span v-else>—</span>
        </page-section>
      </template>
    </product-settings-editor>
  </div>
</template>

<script>
import { defineComponent, nextTick, ref, onMounted } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import { all as fetchAllConfig } from '@/api/config'
import { T } from '@/utils/i18n'
import { handleClipboard } from '@/utils/clipboard'
import { keepFocusIn, restoreFocusWhenLost, triggeredWithFocus } from '@/utils/focus.mjs'
import ProductSettingsEditor from './ProductSettingsEditor.vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'

export default defineComponent({
  name: 'ServerConfig',
  components: { PageHeader, PageSection, ProductSettingsEditor },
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

    const editor = ref(null)
    const refreshButton = ref(null)
    const refreshing = ref(false)
    const refreshAll = async event => {
      if (refreshing.value) return
      const initiatedWithFocus = triggeredWithFocus(event)
      const focused = document.activeElement
      const scope = refreshButton.value?.$el?.closest('.server-config') || null
      const run = (async () => {
        refreshing.value = true
        try {
          await Promise.all([loadData(), editor.value?.refresh()])
        } finally {
          refreshing.value = false
        }
      })()
      if (!initiatedWithFocus) return run
      await nextTick()
      if (refreshing.value) keepFocusIn(scope)
      await run
      await nextTick()
      restoreFocusWhenLost(scope, [focused, refreshButton.value])
    }

    return { cfg, loading, error, loadData, refreshAll, refreshing, refreshButton, editor, copyPublicKey, Refresh, T }
  },
})
</script>

<style scoped lang="scss">
.server-config {
  display: flex; flex-direction: column; gap: 16px;
  width: 100%; max-width: 1120px; margin-inline: auto; min-width: 0;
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
