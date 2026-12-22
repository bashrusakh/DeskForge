<template>
  <section class="command-panel">
    <div class="card-header">
      <h2 class="card-title">{{ T('CommandRelayServers') }}</h2>
      <info-hint :label="T('CommandRelayServers') + ': ' + T('ProductFieldDetails')"><code>RELAY</code></info-hint>
    </div>
    <p>{{ T('CommandRelayServersHelp') }}</p>
    <p v-if="!canSend" role="status">{{ T('DashboardUnknown') }}</p>
    <p v-else-if="locked" role="status">{{ T('CommandRelayConfigLocked') }}</p>
    <p v-else-if="unavailable" role="status">{{ T('CommandRelayConfigUnavailable') }}</p>
    <el-form :disabled="!canSend || saving || loading" @submit.prevent="save">
      <el-form-item>
        <el-input v-model="form.option" :disabled="locked || !ready" :aria-label="T('CommandRelayServers')"></el-input>
      </el-form-item>
      <el-form-item>
        <el-button ref="refreshButton" icon="ElIconRefresh" :loading="loading" @click="refresh">{{ T('Refresh') }}</el-button>
        <el-button ref="saveButton" icon="ElIconCheck" native-type="submit" type="primary" :loading="saving" :disabled="locked || !ready || !form.option.trim()">{{ T('Save') }}</el-button>
      </el-form-item>
    </el-form>
  </section>
</template>
<script setup lang="ts">

  import { T } from '@/utils/i18n'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import { nextTick, reactive, ref, watch } from 'vue'
  import { rustdeskSendCmd as sendCmd } from '@/api/client'
  import { ElMessage, type ButtonInstance } from 'element-plus'
  import { ID_TARGET } from '@/views/rustdesk/options'
  import { parseRelayConfig, relayOption } from './relayConfig.ts'
  import { keepFocusIn, restoreFocusWhenLost, triggeredWithFocus } from '@/utils/focus.ts'

  const props = defineProps({
    canSend: Boolean,
  })


  const form = reactive({
    cmd: 'rs',
    option: '',
    target: ID_TARGET,
  })
  const loading = ref(false)
  const saving = ref(false)
  const ready = ref(false)
  const locked = ref(false)
  const unavailable = ref(false)
  const refreshButton = ref<ButtonInstance | null>(null)
  const saveButton = ref<ButtonInstance | null>(null)
  const panel = () => refreshButton.value?.$el?.closest('.command-panel') || saveButton.value?.$el?.closest('.command-panel') || null
  let generation = 0
  const readConfigured = async () => {
    const res = await sendCmd({ cmd: 'rsc', target: ID_TARGET }, { skipErrorMessage: true }).catch((): false => false)
    return parseRelayConfig(res || undefined)
  }
  const get = async () => {
    if (!props.canSend || saving.value) return
    const current = ++generation
    loading.value = true
    ready.value = false
    try {
      const cfg = await readConfigured()
      if (current === generation && props.canSend) {
        unavailable.value = !cfg
        locked.value = !!cfg?.locked
        form.option = cfg ? cfg.servers.join(',') : ''
        ready.value = !!cfg
      }
    } finally {
      if (current === generation) loading.value = false
    }
  }
  const refresh = async (event: Event) => {
    if (!props.canSend || loading.value || saving.value) return
    const initiatedWithFocus = triggeredWithFocus(event)
    const focused = document.activeElement
    const run = get()
    if (!initiatedWithFocus) return run
    await nextTick()
    if (loading.value) keepFocusIn(panel())
    await run
    await nextTick()
    restoreFocusWhenLost(panel(), [focused, refreshButton.value, saveButton.value])
  }
  const save = async (event: Event) => {
    if (!props.canSend || locked.value || !ready.value || loading.value || saving.value || !form.option.trim()) return
    const option = relayOption(form.option)
    if (!option) return
    const initiatedWithFocus = triggeredWithFocus(event)
    const focused = document.activeElement
    const current = generation
    saving.value = true
    if (initiatedWithFocus) nextTick(() => { if (saving.value) keepFocusIn(panel()) })
    try {
      const res = await sendCmd({ ...form, option }, { skipErrorMessage: true }).catch((): false => false)
      if (!res || res.code !== 0) {
        ElMessage.error(T('OperationFailed'))
        return
      }
      // The native setter enqueues the update. Confirm the configured value,
      // not a health-filtered list or the setter's empty acknowledgement.
      for (let attempt = 0; attempt < 5; attempt++) {
        if (current !== generation || !props.canSend) return
        const cfg = await readConfigured()
        if (current !== generation || !props.canSend) return
        if (cfg?.servers.join(',') === option) {
          form.option = option
          locked.value = cfg.locked
          ElMessage.success(T('OperationSuccess'))
          return
        }
        await new Promise(resolve => setTimeout(resolve, 200))
      }
      ElMessage.warning(T('CommandRelayConfigUnconfirmed'))
    } finally {
      saving.value = false
      if (initiatedWithFocus) {
        await nextTick()
        restoreFocusWhenLost(panel(), [focused, saveButton.value, refreshButton.value])
      }
    }
  }
  watch(() => props.canSend, (v) => {
    if (v) get()
    else {
      generation++
      loading.value = false
      ready.value = false
    }
  }, { immediate: true })
</script>
<style scoped lang="scss">

</style>
