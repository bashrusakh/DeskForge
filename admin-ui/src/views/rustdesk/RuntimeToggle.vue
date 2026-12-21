<template>
  <section class="command-panel">
    <div class="card-header">
      <h2 class="card-title">{{ T(name === 'MUST_LOGIN' ? 'CommandMustLogin' : 'CommandAlwaysRelay') }}</h2>
      <info-hint :label="T(name === 'MUST_LOGIN' ? 'CommandMustLogin' : 'CommandAlwaysRelay') + ': ' + T('ProductFieldDetails')"><code>{{ name }}</code></info-hint>
    </div>
    <p>{{ T(name === 'MUST_LOGIN' ? 'CommandMustLoginHelp' : 'CommandAlwaysRelayHelp') }}</p>
    <el-form class="command-toggle-form" :aria-busy="state.loading || state.saving" @submit.prevent="save">
      <el-form-item>
        <span v-if="state.loading && state.option === null" role="status">{{ T('DashboardLoading') }}</span>
        <span v-else-if="state.option === null" role="status">{{ T('DashboardUnknown') }}</span>
        <span v-else class="setting-state">{{ T(state.option === 'Y' ? 'ProductEnabled' : 'ProductDisabled') }}</span>
        <el-switch v-if="state.option !== null" v-model="state.option" :aria-label="T(name === 'MUST_LOGIN' ? 'CommandMustLogin' : 'CommandAlwaysRelay')"
                   active-value="Y" inactive-value="N" :disabled="!canSend || state.loading || state.saving"/>
      </el-form-item>
      <el-form-item v-if="state.option !== null && state.confirmed !== null && state.option !== state.confirmed">
        <span role="status">{{ T('ProductDraftField') }} · {{ T('ProductCurrentValue', { value: T(state.confirmed === 'Y' ? 'ProductEnabled' : 'ProductDisabled') }) }}</span>
      </el-form-item>
      <el-form-item v-if="state.error">
        <span role="alert">{{ T('OperationFailed') }}</span>
      </el-form-item>
      <el-form-item>
        <el-button ref="refreshButton" icon="ElIconRefresh" :loading="state.loading" :disabled="!canSend || state.saving" @click="refresh">{{ T('Refresh') }}</el-button>
        <el-button ref="saveButton" icon="ElIconCheck" :loading="state.saving" :disabled="!canSend || state.loading || state.option === null || state.option === state.confirmed"
                   type="primary" @click="save">{{ T('Save') }}</el-button>
      </el-form-item>
    </el-form>
  </section>
</template>

<script setup lang="ts">
  import { nextTick, reactive, ref, watch } from 'vue'
  import { ElMessage, type ButtonInstance } from 'element-plus'
  import { T } from '@/utils/i18n'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import { rustdeskSendCmd as sendCmd } from '@/api/client'
  import { ID_TARGET } from './options'
  import { createRuntimeToggle, runtimeToggleState } from './runtimeToggle.ts'
  import { keepFocusIn, restoreFocusWhenLost, triggeredWithFocus } from '@/utils/focus.ts'

  const props = defineProps({
    canSend: Boolean,
    command: { type: String, required: true },
    name: { type: String, required: true },
  })
  const state = reactive(runtimeToggleState())
  const controller = createRuntimeToggle(state, payload => sendCmd(payload, { skipErrorMessage: true }), props.command, props.name, ID_TARGET)
  const refreshButton = ref<ButtonInstance | null>(null)
  const saveButton = ref<ButtonInstance | null>(null)
  const panel = () => refreshButton.value?.$el?.closest('.command-panel') || saveButton.value?.$el?.closest('.command-panel') || null
  const switchInput = () => panel()?.querySelector('.el-switch__input') || null
  watch(() => props.canSend, controller.setAvailable, { immediate: true })
  const refresh = async (event: Event) => {
    const initiatedWithFocus = triggeredWithFocus(event)
    const focused = document.activeElement
    const run = controller.refresh()
    if (!initiatedWithFocus) return run
    await nextTick()
    if (state.loading) keepFocusIn(panel())
    await run
    await nextTick()
    restoreFocusWhenLost(panel(), [focused, refreshButton.value, switchInput()])
  }
  const save = async (event: Event) => {
    const initiatedWithFocus = triggeredWithFocus(event)
    const focused = document.activeElement
    const run = controller.save()
    if (initiatedWithFocus) {
      await nextTick()
      if (state.saving) keepFocusIn(panel())
    }
    const saved = await run
    if (saved) ElMessage.success(T('OperationSuccess'))
    if (initiatedWithFocus) {
      await nextTick()
      restoreFocusWhenLost(panel(), [focused, switchInput(), refreshButton.value, saveButton.value])
    }
  }
</script>
