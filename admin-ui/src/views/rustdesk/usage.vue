<template>
  <section ref="panel" class="command-panel">
    <div class="command-panel-actions">
      <div class="card-header">
        <h2 class="card-title">{{ T('CommandUsage') }}</h2>
        <info-hint :label="T('CommandUsage') + ': ' + T('ProductFieldDetails')"><code>USAGE</code></info-hint>
      </div>
      <el-button ref="refreshButton" icon="ElIconRefresh" :loading="loading" :disabled="!canSend || loading" @click="refresh">{{ T('Refresh') }}</el-button>
    </div>
    <p v-if="!canSend" role="status">{{ T('DashboardUnknown') }}</p>
    <p v-else-if="failed" role="alert">{{ T(loaded ? 'CommandStaleList' : 'FailedToLoad') }}</p>
    <el-form v-if="canSend && (loaded || !failed)" :disabled="!canSend || loading">
      <el-form-item>
        <div class="usage-views">
          <div v-if="narrow === false" class="usage-table-view">
            <data-table
                table-id="server.commands.relay-usage"
                :data="form.list"
                :loading="loading"
                :empty-title="T('TableNoRecords')"
                row-key="0"
                :columns="tableColumns"
            >
              <template #usageIp="{ row }"><cell-text :text="row['0']" /></template>
              <template #usageTime="{ row }"><cell-text :text="row['1']" /></template>
              <template #usageTotal="{ row }"><cell-text :text="row['2']" /></template>
              <template #usageHighest="{ row }"><cell-text :text="row['3']" /></template>
              <template #usageAverage="{ row }"><cell-text :text="row['4']" /></template>
              <template #usageSpeed="{ row }"><cell-text :text="row['5']" /></template>
            </data-table>
          </div>
          <div v-else-if="narrow === true" class="usage-record-view" :aria-busy="loading">
            <p v-if="loading && !form.list.length" class="usage-record-status" role="status">{{ T('TableLoading') }}</p>
            <span v-else-if="loading" class="visually-hidden" role="status">{{ T('TableLoading') }}</span>
            <dl v-if="form.list.length" class="usage-records">
              <div v-for="(record, index) in form.list" :key="index" class="usage-record">
                <template v-for="column in columns" :key="column.prop">
                  <dt>{{ column.label }}</dt>
                  <dd>{{ record[column.prop] }}</dd>
                </template>
              </div>
            </dl>
            <empty-state v-else-if="!loading && loaded" :title="T('TableNoRecords')" />
          </div>
        </div>
      </el-form-item>
    </el-form>
  </section>
</template>
<script setup lang="ts">

  import { T } from '@/utils/i18n'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
  import { rustdeskSendCmd as sendCmd } from '@/api/client'
  import { RELAY_TARGET } from '@/views/rustdesk/options'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import { getColumnProps } from '@/components/ui/dataTableColumns.ts'
  import EmptyState from '@/components/ui/EmptyState.vue'
  import { parseUsage, usageColumns } from './usage.ts'
  import type { ButtonInstance } from 'element-plus'

  const props = defineProps({
    canSend: Boolean,
  })

  const loading = ref(false)
  const failed = ref(false)
  const loaded = ref(false)
  const refreshButton = ref<ButtonInstance | null>(null)
  const panel = ref<HTMLElement | null>(null)
  const narrow = ref<boolean | null>(null)
  let observer: ResizeObserver | undefined
  let generation = 0
  const form = reactive({
    get_cmd: 'u',
    list: [] as Record<string, unknown>[],
    target: RELAY_TARGET,
  })
  const columns = computed(() => usageColumns(T).map(column => ({ ...column })))
  const tableColumns = computed(() => columns.value.map(({ prop: _prop, ...column }) => column))
  const tableMinWidth = computed(() => columns.value.reduce((sum, column) => {
    const { width, minWidth } = getColumnProps(column)
    return sum + Number(width ?? minWidth)
  }, 0))
  onMounted(() => {
    observer = new ResizeObserver(([entry]) => {
      const width = entry.contentRect.width
      // Hidden tabs have zero width; retain their last valid presentation.
      if (width > 0) narrow.value = width < tableMinWidth.value
    })
    observer.observe(panel.value!)
  })
  onBeforeUnmount(() => observer?.disconnect())
  const getList = async () => {
    if (!props.canSend || loading.value) return
    const current = generation
    loading.value = true
    failed.value = false
    try {
      const res = await sendCmd({ cmd: form.get_cmd, target: RELAY_TARGET }, { skipErrorMessage: true }).catch((): false => false)
      if (current !== generation || !props.canSend) return
      if (res && res.code === 0 && typeof res.data === 'string') {
        form.list = parseUsage(res.data).map(row => ({ ...row }))
        loaded.value = true
      } else failed.value = true
    } finally {
      loading.value = false
      if (current !== generation && props.canSend) getList()
    }
  }
  const refresh = async (event: Event) => {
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
<style scoped lang="scss">
.command-panel {
  container-type: inline-size;
  min-width: 0;
}

.usage-views,
.usage-table-view,
.usage-record-view {
  width: 100%;
  min-width: 0;
}

.usage-record-status {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
}

.usage-records {
  display: grid;
  gap: var(--space-3);
  margin: 0;
  padding: 0;
  min-width: 0;
}

.usage-record {
  display: grid;
  grid-template-columns: minmax(0, max-content) minmax(0, 1fr);
  gap: var(--space-1) var(--space-3);
  align-items: baseline;
  min-width: 0;
  padding: var(--space-3) 0;
  border-top: 1px solid var(--color-border);
}

.usage-record:first-child {
  padding-top: 0;
  border-top: 0;
}

.usage-record dt {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.usage-record dd {
  margin: 0;
  min-width: 0;
  color: var(--color-text);
  overflow-wrap: anywhere;
}

</style>
