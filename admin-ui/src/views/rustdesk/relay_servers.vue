<template>
  <el-card class="simple-card" shadow="never">
    <template #header>
      <div class="card-header">
        <span>{{ T('CommandRelayServers') }}</span>
      </div>
    </template>
    <p>{{ T('CommandRelayServersHelp') }}</p>
    <el-form :disabled="!canSend" @submit.prevent>
      <el-form-item>
        <el-input v-model="form.option"></el-input>
      </el-form-item>
      <el-form-item>
        <el-button @click="get">{{ T('Refresh') }}</el-button>
        <el-button @click="save" type="primary">{{ T('Save') }}</el-button>
      </el-form-item>
    </el-form>
  </el-card>
</template>
<script setup>

  import { T } from '@/utils/i18n'
  import { reactive, watch } from 'vue'
  import { sendCmd } from '@/api/rustdesk'
  import { ElMessage } from 'element-plus'
  import { ID_TARGET } from '@/views/rustdesk/options'

  const props = defineProps({
    canSend: Boolean,
  })


  const form = reactive({
    cmd: 'rs',
    option: '',
    target: ID_TARGET,
  })
  const get = async () => {
    const res = await sendCmd({ cmd: 'rs', target: ID_TARGET }).catch(_ => false)
    if (res) {
      const data = res.data.split('\n').filter(i => i)
      form.option = data.join(',')
    }
  }
  const save = async () => {
    const res = await sendCmd(form).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
    }
  }
  watch(() => props.canSend, (v) => {
    if (v) {
      get()
    }
  })
</script>
<style scoped lang="scss">

</style>
