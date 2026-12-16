<template>
  <section class="command-panel">
    <div class="command-panel-actions">
      <div class="card-header">
        <h3 class="card-title">{{ T('CommandBlocklist') }}</h3>
        <details class="command-details"><summary :aria-label="T('CommandBlocklist') + ': ' + T('ProductFieldDetails')">{{ T('ProductFieldDetails') }}</summary><span class="card-tech">BLOCK_LIST</span></details>
      </div>
      <el-button :loading="loading" :disabled="!canSend || busy || loading" @click="getList">{{ T('Refresh') }}</el-button>
    </div>
    <p>{{ T('CommandBlocklistHelp') }}</p>
    <el-form :disabled="!canSend || busy || loading" @submit.prevent>
      <el-form-item>
        <div class="command-ip-list" :aria-busy="loading">
          <p v-if="loading && !loaded" role="status">{{ T('DashboardLoading') }}</p>
          <p v-else-if="!canSend" role="status">{{ T('DashboardUnknown') }}</p>
          <p v-else-if="failed" role="alert">{{ T(loaded ? 'CommandStaleList' : 'FailedToLoad') }}</p>
          <p v-else-if="loaded && !form.list.length" role="status">{{ T('CommandEmptyList') }}</p>
          <ul v-if="canSend && form.list.length">
            <li v-for="(ip, index) in form.list" :key="index">
              <code>{{ ip }}</code>
              <el-button type="danger" text size="small" :disabled="failed || !loaded || busy || loading"
                         :aria-label="T('Delete') + ': ' + ip" @click="showForm('delete', ip)">{{ T('Delete') }}</el-button>
            </li>
          </ul>
        </div>
      </el-form-item>
      <el-form-item>
        <el-button :disabled="!loaded || failed" @click="showForm('add')" type="primary">{{ T('Add') }}</el-button>
        <el-button :disabled="!loaded || failed || !form.list.length" @click="showForm('delete')" type="danger">{{ T('Delete') }}</el-button>
        <el-button :disabled="!loaded || failed || !form.list.length" type="danger" plain @click="clearList">{{ T('CommandClearList') }}</el-button>
      </el-form-item>
    </el-form>
    <app-dialog
        v-model="form.form_visible"
        :title="T(form.form_type === 'add' ? 'Add' : 'Delete') + ': ' + T('CommandBlocklist')"
        :loading="busy"
        @confirm="form.form_type === 'add' ? add() : remove()"
    >
      <el-form label-width="100px" :disabled="busy || !canSend" @submit.prevent>
        <el-form-item label="IP">
          <el-input v-model="form.form_input" aria-label="IP"></el-input>
          <div>{{ T('CommandIpSeparator') }}</div>
        </el-form-item>
      </el-form>
    </app-dialog>
  </section>
</template>
<script setup>

  import { T } from '@/utils/i18n'
  import { reactive, ref, watch } from 'vue'
  import { sendCmd } from '@/api/rustdesk'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { RELAY_TARGET } from '@/views/rustdesk/options'
  import AppDialog from '@/components/ui/AppDialog.vue'

  const props = defineProps({
    canSend: Boolean,
  })

  const busy = ref(false)
  const loading = ref(false)
  const loaded = ref(false)
  const failed = ref(false)
  let generation = 0
  const form = reactive({
    get_cmd: 'blocklist',
    add_cmd: 'blocklist-add',
    remove_cmd: 'blocklist-remove',
    list: [],
    target: RELAY_TARGET,
    form_visible: false,
    form_input: '',
    form_type: '',
  })
  const getList = async () => {
    if (!props.canSend || loading.value) return
    const current = generation
    loading.value = true
    failed.value = false
    try {
      const res = await sendCmd({ cmd: form.get_cmd, target: RELAY_TARGET }).catch(_ => false)
      if (current !== generation || !props.canSend) return
      if (res?.code === 0 && typeof res.data === 'string') {
        form.list = res.data.split(/\r?\n/).filter(i => i)
        loaded.value = true
        return true
      } else {
        failed.value = true
        return false
      }
    } finally {
      loading.value = false
      if (current !== generation && props.canSend && !busy.value) getList()
    }
  }
  const showForm = (type, ip = '') => {
    form.form_visible = true
    form.form_input = ip
    form.form_type = type
  }
  const mutate = async (cmd, option) => {
    if (!props.canSend || busy.value || loading.value || !loaded.value || failed.value || !option) return
    busy.value = true
    const current = generation
    try {
      const res = await sendCmd({ cmd, option, target: RELAY_TARGET }).catch(() => false)
      if (res?.code === 0) {
        form.form_visible = false
        form.form_input = ''
        const confirmed = current === generation && await getList()
        if (confirmed) ElMessage.success(T('CommandCompleted'))
        else ElMessage.warning(T('CommandListUnconfirmed'))
      } else {
        ElMessage.error(T('OperationFailed'))
      }
    } finally {
      busy.value = false
      if (current !== generation && props.canSend) getList()
    }
  }
  const submit = cmd => {
    const option = form.form_input.trim()
    if (!option || option === 'all') {
      ElMessage.warning(T('CommandIpRequired'))
      return
    }
    return mutate(cmd, option)
  }
  const add = () => submit(form.add_cmd)
  const remove = () => submit(form.remove_cmd)
  const clearList = async () => {
    if (!props.canSend || busy.value || loading.value) return
    const confirmed = await ElMessageBox.confirm(T('CommandClearListConfirm', { list: T('CommandBlocklist') }), {
      type: 'warning', confirmButtonText: T('CommandClearList'), cancelButtonText: T('Cancel'),
    }).catch(() => false)
    if (confirmed) await mutate(form.remove_cmd, 'all')
  }
  watch(() => props.canSend, (v) => {
    generation++
    if (v && !busy.value) getList()
    else {
      loaded.value = false
      failed.value = false
      form.list = []
    }
  }, { immediate: true })


</script>
<style scoped lang="scss">

</style>
