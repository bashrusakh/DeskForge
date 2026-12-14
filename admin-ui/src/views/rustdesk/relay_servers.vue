<template>
  <el-card class="simple-card" shadow="never">
    <template #header>
      <div class="card-header">
        <span>RELAY_SERVERS</span>
      </div>
    </template>
    <el-form :disabled="!canSend || saving || loading" @submit.prevent="save">
      <el-form-item>
        <el-input v-model="form.option"></el-input>
      </el-form-item>
      <el-form-item>
        <el-button :loading="loading" @click="get">{{ T('Refresh') }}</el-button>
        <el-button native-type="submit" type="primary" :loading="saving" :disabled="!ready || !form.option.trim()">{{ T('Save') }}</el-button>
      </el-form-item>
    </el-form>
  </el-card>
</template>
<script setup>

  import { T } from '@/utils/i18n'
  import { reactive, ref, watch } from 'vue'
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
  const loading = ref(false)
  const saving = ref(false)
  const ready = ref(false)
  let generation = 0
  const get = async () => {
    if (!props.canSend || saving.value) return
    const current = ++generation
    loading.value = true
    ready.value = false
    try {
      const res = await sendCmd({ cmd: 'rs', target: ID_TARGET }).catch(() => false)
      if (current === generation && props.canSend && res?.code === 0 && typeof res.data === 'string') {
        form.option = res.data.split('\n').filter(Boolean).join(',')
        ready.value = true
      }
    } finally {
      if (current === generation) loading.value = false
    }
  }
  const save = async () => {
    if (!props.canSend || !ready.value || loading.value || saving.value || !form.option.trim()) return
    saving.value = true
    try {
      const res = await sendCmd({ ...form }).catch(() => false)
      if (res?.code === 0) ElMessage.success(T('OperationSuccess'))
    } finally {
      saving.value = false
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
  //为了在设置always_use_relay之后自动重新保存，防止被重置
  defineExpose({
    save,
  });
</script>
<style scoped lang="scss">

</style>
