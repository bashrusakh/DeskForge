<template>
  <section class="command-panel">
    <div class="card-header">
      <h2 class="card-title">{{ T(name === 'MUST_LOGIN' ? 'CommandMustLogin' : 'CommandAlwaysRelay') }}</h2>
      <details class="command-details"><summary :aria-label="T(name === 'MUST_LOGIN' ? 'CommandMustLogin' : 'CommandAlwaysRelay') + ': ' + T('ProductFieldDetails')">{{ T('ProductFieldDetails') }}</summary><span class="card-tech">{{ name }}</span></details>
    </div>
    <p>{{ T(name === 'MUST_LOGIN' ? 'CommandMustLoginHelp' : 'CommandAlwaysRelayHelp') }}</p>
    <el-form class="command-toggle-form" @submit.prevent="save">
      <el-form-item>
        <span v-if="state.loading" role="status">{{ T('DashboardLoading') }}</span>
        <span v-else-if="state.option === null" role="status">{{ T('DashboardUnknown') }}</span>
        <span v-else class="setting-state">{{ T(state.option === 'Y' ? 'ProductEnabled' : 'ProductDisabled') }}</span>
        <el-switch v-if="!state.loading && state.option !== null" v-model="state.option" :aria-label="T(name === 'MUST_LOGIN' ? 'CommandMustLogin' : 'CommandAlwaysRelay')"
                   active-value="Y" inactive-value="N" :disabled="!canSend || state.saving"/>
      </el-form-item>
      <el-form-item v-if="state.option !== null && state.confirmed !== null && state.option !== state.confirmed">
        <span role="status">{{ T('ProductDraftField') }} · {{ T('ProductCurrentValue', { value: T(state.confirmed === 'Y' ? 'ProductEnabled' : 'ProductDisabled') }) }}</span>
      </el-form-item>
      <el-form-item v-if="state.error">
        <span role="alert">{{ T('OperationFailed') }}</span>
      </el-form-item>
      <el-form-item>
        <el-button :loading="state.loading" :disabled="!canSend || state.saving" @click="controller.refresh">{{ T('Refresh') }}</el-button>
        <el-button :loading="state.saving" :disabled="!canSend || state.loading || state.option === null || state.option === state.confirmed"
                   type="primary" @click="save">{{ T('Save') }}</el-button>
      </el-form-item>
    </el-form>
  </section>
</template>

<script setup>
  import { reactive, watch } from 'vue'
  import { ElMessage } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { sendCmd } from '@/api/rustdesk'
  import { ID_TARGET } from './options'
  import { createRuntimeToggle, runtimeToggleState } from './runtimeToggle.mjs'

  const props = defineProps({
    canSend: Boolean,
    command: { type: String, required: true },
    name: { type: String, required: true },
  })
  const state = reactive(runtimeToggleState())
  const controller = createRuntimeToggle(state, sendCmd, props.command, props.name, ID_TARGET)
  watch(() => props.canSend, controller.setAvailable, { immediate: true })
  const save = async () => {
    if (await controller.save()) ElMessage.success(T('OperationSuccess'))
  }
</script>
