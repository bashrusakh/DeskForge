<template>
  <section class="command-panel">
    <div class="command-panel-actions">
      <div class="card-header">
        <h2 class="card-title">{{ T('CommandUsage') }}</h2>
        <details class="command-details"><summary :aria-label="T('CommandUsage') + ': ' + T('ProductFieldDetails')">{{ T('ProductFieldDetails') }}</summary><span class="card-tech">USAGE</span></details>
      </div>
      <el-button ref="refreshButton" icon="ElIconRefresh" :loading="loading" :disabled="!canSend || loading" @click="refresh">{{ T('Refresh') }}</el-button>
    </div>
    <p v-if="!canSend" role="status">{{ T('DashboardUnknown') }}</p>
    <p v-else-if="failed" role="alert">{{ T(loaded ? 'CommandStaleList' : 'FailedToLoad') }}</p>
    <el-form v-if="canSend && (loaded || !failed)" :disabled="!canSend || loading">
      <el-form-item>
          <data-table
              :data="form.list"
              :loading="loading"
              :empty-title="T('TableNoRecords')"
              row-key="0"
              :columns="[
                { prop: '0', label: T('CommandUsageIp'), type: 'text' },
                { prop: '1', label: T('CommandUsageTime'), type: 'date' },
                { prop: '2', label: T('CommandUsageTotal'), type: 'number' },
                { prop: '3', label: T('CommandUsageHighest'), type: 'number' },
                { prop: '4', label: T('CommandUsageAvg'), type: 'number' },
                { prop: '5', label: T('CommandUsageSpeed'), type: 'number' }
              ]"
              size="small"
          />
      </el-form-item>
    </el-form>
  </section>
</template>
<script setup>

  import { T } from '@/utils/i18n'
  import { nextTick, reactive, ref, watch } from 'vue'
  import { sendCmd } from '@/api/rustdesk'
  import { RELAY_TARGET } from '@/views/rustdesk/options'
  import DataTable from '@/components/ui/DataTable.vue'

  const props = defineProps({
    canSend: Boolean,
  })

  const loading = ref(false)
  const failed = ref(false)
  const loaded = ref(false)
  const refreshButton = ref(null)
  let generation = 0
  const form = reactive({
    get_cmd: 'u',
    list: [],
    target: RELAY_TARGET,
  })
  // устойчивый парсинг ответа usage. Раньше res.data.split('\n')...
  // split(" ") падал, если data не строка, и ломался на CRLF / повторных пробелах.
  const parseUsage = (raw) => {
    if (typeof raw !== 'string') {
      return []
    }
    return raw
      .split(/\r?\n/)
      .map(line => line.trim())
      .filter(line => line.length > 0)
      .map(line => line.split(/\s+/))
  }
  const getList = async () => {
    if (!props.canSend || loading.value) return
    const current = generation
    loading.value = true
    failed.value = false
    try {
      const res = await sendCmd({ cmd: form.get_cmd, target: RELAY_TARGET }, { skipErrorMessage: true }).catch(_ => false)
      if (current !== generation || !props.canSend) return
      if (res?.code === 0 && typeof res.data === 'string') {
        form.list = parseUsage(res.data)
        loaded.value = true
      } else failed.value = true
    } finally {
      loading.value = false
      if (current !== generation && props.canSend) getList()
    }
  }
  const refresh = async (event) => {
    if (!props.canSend || loading.value) return
    const initiatedWithFocus = event?.currentTarget === document.activeElement
    await getList()
    if (!initiatedWithFocus) return
    await nextTick()
    const el = refreshButton.value?.$el || refreshButton.value
    if (document.activeElement === document.body && el && !el.disabled) el.focus()
  }
  watch(() => props.canSend, (v) => {
    generation++
    if (v) getList()
    else {
      failed.value = false
      loaded.value = false
      form.list = []
    }
  }, { immediate: true })


</script>
