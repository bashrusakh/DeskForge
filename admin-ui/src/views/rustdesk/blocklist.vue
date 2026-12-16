<template>
  <el-card class="simple-card" shadow="never">
    <template #header>
      <div class="card-header">
        <span class="card-title">{{ T('CommandBlocklist') }}</span>
        <span class="card-tech">BLOCK_LIST</span>
      </div>
    </template>
    <p>{{ T('CommandBlocklistHelp') }}</p>
    <el-form :disabled="!canSend || busy" @submit.prevent>
      <el-form-item>
        <el-input type="textarea" :model-value="form.list.join('|')" :rows="5" readonly></el-input>
      </el-form-item>
      <el-form-item>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
        <el-button @click="showForm('add')" type="primary">{{ T('Add') }}</el-button>
        <el-button @click="showForm('delete')" type="danger">{{ T('Delete') }}</el-button>
        <el-button type="danger" plain @click="clearList">{{ T('CommandClearList') }}</el-button>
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
          <el-input v-model="form.form_input"></el-input>
          <div>{{ T('CommandIpSeparator') }}</div>
        </el-form-item>
      </el-form>
    </app-dialog>
  </el-card>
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
    const res = await sendCmd({ cmd: form.get_cmd, target: RELAY_TARGET }).catch(_ => false)
    if (res?.code === 0 && typeof res.data === 'string') {
      form.list = res.data.split('\n').filter(i => i)
    }
  }
  const showForm = (type) => {
    form.form_visible = true
    form.form_input = ''
    form.form_type = type
  }
  const mutate = async (cmd, option) => {
    if (!props.canSend || busy.value || !option) return
    busy.value = true
    try {
      const res = await sendCmd({ cmd, option, target: RELAY_TARGET }).catch(() => false)
      if (res?.code === 0) {
        form.form_visible = false
        form.form_input = ''
        ElMessage.success(T('OperationSuccess'))
        await getList()
      }
    } finally {
      busy.value = false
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
    if (!props.canSend || busy.value) return
    const confirmed = await ElMessageBox.confirm(T('CommandClearListConfirm', { list: T('CommandBlocklist') }), {
      type: 'warning', confirmButtonText: T('CommandClearList'), cancelButtonText: T('Cancel'),
    }).catch(() => false)
    if (confirmed) await mutate(form.remove_cmd, 'all')
  }
  watch(() => props.canSend, (v) => {
    if (v) {
      getList()
    }
  })


</script>
<style scoped lang="scss">

</style>
