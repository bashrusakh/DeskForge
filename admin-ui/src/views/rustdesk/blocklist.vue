<template>
  <section class="command-panel">
    <div class="command-panel-actions">
      <div class="card-header">
        <h2 class="card-title">{{ T('CommandBlocklist') }}</h2>
        <info-hint :label="T('CommandBlocklist') + ': ' + T('ProductFieldDetails')"><code>BLOCK_LIST</code></info-hint>
      </div>
      <el-button ref="refreshButton" icon="ElIconRefresh" :loading="loading" :disabled="!canSend || busy || loading" @click="refresh">{{ T('Refresh') }}</el-button>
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
              <el-button type="danger" text size="small" :disabled="actionsDisabled"
                         :aria-label="T('Delete') + ': ' + ip" @click="showForm('delete', ip)">{{ T('Delete') }}</el-button>
            </li>
          </ul>
        </div>
      </el-form-item>
      <el-form-item>
        <el-button ref="addButton" :disabled="actionsDisabled" @click="showForm('add')" type="primary">{{ T('Add') }}</el-button>
        <el-button :disabled="actionsDisabled || !form.list.length" @click="showForm('delete')" type="danger">{{ T('Delete') }}</el-button>
        <el-button :disabled="actionsDisabled || !form.list.length" type="danger" plain @click="clearList">{{ T('CommandClearList') }}</el-button>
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
<script setup lang="ts">

  import { T } from '@/utils/i18n'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import { computed, nextTick, reactive, ref, watch } from 'vue'
  import { rustdeskSendCmd as sendCmd } from '@/api/client'
  import { ElMessage, ElMessageBox, type ButtonInstance } from 'element-plus'
  import { RELAY_TARGET } from '@/views/rustdesk/options'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import { parseIpList, listActionsDisabled, ipListOption } from './ipList.ts'

  const props = defineProps({
    canSend: Boolean,
  })

  const busy = ref(false)
  const loading = ref(false)
  const loaded = ref(false)
  const failed = ref(false)
  const refreshButton = ref<ButtonInstance | null>(null)
  const addButton = ref<ButtonInstance | null>(null)
  const actionsDisabled = computed(() => listActionsDisabled({
    canSend: props.canSend,
    loading: loading.value,
    busy: busy.value,
    loaded: loaded.value,
    failed: failed.value,
  }))
  let generation = 0
  const form = reactive({
    get_cmd: 'blocklist',
    add_cmd: 'blocklist-add',
    remove_cmd: 'blocklist-remove',
    list: [] as string[],
    target: RELAY_TARGET,
    form_visible: false,
    form_input: '',
    form_type: '' as 'add' | 'delete' | '',
  })
  const getList = async () => {
    if (!props.canSend || loading.value) return
    const current = generation
    loading.value = true
    failed.value = false
    try {
      const res = await sendCmd({ cmd: form.get_cmd, target: RELAY_TARGET }, { skipErrorMessage: true }).catch((): false => false)
      if (current !== generation || !props.canSend) return
      if (res && res.code === 0 && typeof res.data === 'string') {
        form.list = parseIpList(res.data)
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
  const focusRemainingControl = async () => {
    await nextTick()
    if (document.activeElement !== document.body) return
    for (const target of [refreshButton.value, addButton.value]) {
      const el = target?.$el || target
      if (el && !el.disabled) { el.focus(); return }
    }
  }
  const refresh = async (event: Event) => {
    if (!props.canSend || loading.value || busy.value) return
    const initiatedWithFocus = event?.currentTarget === document.activeElement
    await getList()
    if (initiatedWithFocus) await focusRemainingControl()
  }
  const showForm = (type: 'add' | 'delete', ip = '') => {
    if (actionsDisabled.value) return
    form.form_visible = true
    form.form_input = ip
    form.form_type = type
  }
  const mutate = async (cmd: string, option: string) => {
    if (actionsDisabled.value || !option) return
    busy.value = true
    const current = generation
    try {
      const res = await sendCmd({ cmd, option, target: RELAY_TARGET }, { skipErrorMessage: true }).catch((): false => false)
      if (res && res.code === 0) {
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
    if (!form.form_visible) await focusRemainingControl()
  }
  const submit = (cmd: string) => {
    const option = ipListOption(form.form_input)
    if (!option) {
      ElMessage.warning(T('CommandIpRequired'))
      return
    }
    return mutate(cmd, option)
  }
  const add = () => submit(form.add_cmd)
  const remove = () => submit(form.remove_cmd)
  const clearList = async () => {
    if (actionsDisabled.value) return
    const confirmed = await ElMessageBox.confirm(T('CommandClearListConfirm', { list: T('CommandBlocklist') }), {
      type: 'warning', title: T('CommandClearList'), confirmButtonText: T('CommandClearList'), cancelButtonText: T('Cancel'),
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
