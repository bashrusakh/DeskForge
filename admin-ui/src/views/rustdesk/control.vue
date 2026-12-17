<template>
  <div class="server-control-page">
    <page-header
        :title="T('ServerCommands')"
        :subtitle="T('CommandPageHelp')"
    />
    <div class="mb-15" role="status">
      <el-space wrap>
        <el-tag :type="capabilityType(checkingCapabilities ? 'DashboardLoading' : idStatus)">{{ targetLabel(ID_TARGET) }}: {{ T(checkingCapabilities ? 'DashboardLoading' : idStatus) }}</el-tag>
        <el-tag :type="capabilityType(checkingCapabilities ? 'DashboardLoading' : relayStatus)">{{ targetLabel(RELAY_TARGET) }}: {{ T(checkingCapabilities ? 'DashboardLoading' : relayStatus) }}</el-tag>
        <el-button :loading="checkingCapabilities" @click="refreshCapabilities">{{ T('CommandCheckAvailability') }}</el-button>
      </el-space>
      <p v-if="canSendIdServerCmd && !canControlMustLogin">{{ T('CommandMustLoginUnsupported') }}</p>
    </div>
    <el-tabs
        v-model="activeName"
        class="server-command-tabs"
    >
      <el-tab-pane :label="T('Simple')" name="Simple">
        <el-alert type="warning" :closable="false" show-icon class="mb-15 command-runtime-alert" :title="T('CommandRuntimeHelp')" />
        <div class="command-groups" :aria-busy="checkingCapabilities">
          <page-section :title="T('CommandConnectionPolicies')">
            <div class="command-policies">
              <RelayServers :can-send="canSendIdServerCmd"/>
              <alwaysUseRelay :can-send="canSendIdServerCmd"/>
              <mustLogin :can-send="canControlMustLogin&&canSendIdServerCmd"/>
            </div>
          </page-section>
          <div class="command-list-grid" role="group" :aria-label="T('CommandIPPolicies')">
            <page-section><blocklist :can-send="canSendRelayServerCmd"/></page-section>
            <page-section><blacklist :can-send="canSendRelayServerCmd"/></page-section>
          </div>
          <page-section>
            <usage :can-send="canSendRelayServerCmd"/>
          </page-section>
        </div>
      </el-tab-pane>
      <el-tab-pane :label="T('Advanced')" name="Advanced">
        <danger-zone :title="T('CommandAdvancedTitle')" :subtitle="T('CommandAdvancedHelp')">
        <page-section class="list-body" :title="T('CommandCatalog')" :subtitle="String(listRes.list.length)">
          <template #actions>
            <el-button :loading="listRes.loading" @click="refreshList">{{ T('Refresh') }}</el-button>
            <el-button :disabled="!canSendIdServerCmd" @click="showCmd({cmd:'',option:'',target:ID_TARGET})">{{ T('CommandSendId') }}</el-button>
            <el-button :disabled="!canSendRelayServerCmd" @click="showCmd({cmd:'',option:'',target:RELAY_TARGET})">{{ T('CommandSendRelay') }}</el-button>
            <el-button type="primary" @click="toAdd">{{ T('CommandCreate') }}</el-button>
          </template>
          <div v-if="listRes.error" role="alert">{{ T('FailedToLoad') }}</div>
          <data-table
              :data="listRes.list"
              :loading="listRes.loading"
              row-key="commandKey"
              :columns="[
                { prop: 'cmd', label: T('CommandName'), type: 'text' },
                { prop: 'alias', label: T('Alias'), type: 'text' },
                { prop: 'option', label: T('CommandArguments'), type: 'text' },
                { label: T('CommandTarget'), type: 'text', slot: 'target' },
                { prop: 'explain', label: T('CommandDescription'), type: 'text' },
                { label: T('Actions'), type: 'actions', slot: 'actions' }
              ]"
          >
            <template #target="{ row }">
              {{ targetLabel(row.target) }}
            </template>
            <template #actions="{ row }">
              <row-actions :actions="[
                { id: 'send', label: T('Send'), run: () => showCmd(row), disabled: !canSendCmd(row.target) },
                { id: 'edit', label: T('Edit'), run: () => toUpdate(row), visible: !!row.id },
                { id: 'delete', label: T('Delete'), run: () => del(row), visible: !!row.id, danger: true }
              ]" />
            </template>
          </data-table>

          <app-dialog
              v-model="formVisible"
              :title="T(formData.id ? 'CommandEdit' : 'CommandCreate')"
              :confirm-text="T(formData.id ? 'Save' : 'Create')"
              :loading="saving"
              @confirm="submit"
          >
            <el-form label-position="top" :disabled="saving">
              <el-form-item :label="T('CommandName')">
                <el-input v-model="formData.cmd"></el-input>
              </el-form-item>
              <el-form-item :label="T('Alias')">
                <el-input v-model="formData.alias"></el-input>
              </el-form-item>
              <el-form-item :label="T('CommandArguments')">
                <el-input v-model="formData.option"></el-input>
              </el-form-item>
              <el-form-item :label="T('CommandTarget')">
                <el-radio-group v-model="formData.target">
                  <el-radio :value="ID_TARGET">{{ targetLabel(ID_TARGET) }}</el-radio>
                  <el-radio :value="RELAY_TARGET">{{ targetLabel(RELAY_TARGET) }}</el-radio>
                </el-radio-group>
              </el-form-item>
              <el-form-item :label="T('CommandDescription')">
                <el-input v-model="formData.explain"></el-input>
              </el-form-item>
            </el-form>
          </app-dialog>

          <app-dialog
              v-model="showCmdForm"
              :title="T('SendCmd')"
              :show-confirm="false"
              :hide-footer="true"
              :loading="sending"
              :close-on-press-escape="!sending"
              :show-close="!sending"
          >
            <el-form label-position="top" :disabled="sending || !canSendCmd(customCmd.target)">
              <el-alert
                  class="command-target-alert"
                  :closable="false"
                  type="warning"
                  show-icon
              >
                <template #title>
                  {{ T('CommandTarget') }}: {{ targetLabel(customCmd.target) }}
                </template>
              </el-alert>
              <el-form-item :label="T('CommandName')">
                <el-input v-model="customCmd.cmd"></el-input>
              </el-form-item>
              <el-form-item :label="T('CommandArguments')">
                <el-input v-model="customCmd.option"></el-input>
                <el-text v-if="customCmd.example.trim()" style="margin-top: 5px">{{ T('CommandExample') }}:
                  <el-text type="primary">{{ customCmd.example }}</el-text>
                </el-text>
              </el-form-item>
              <el-form-item>
                <el-button type="primary" :loading="sending" @click="submitCmd">{{ T('Send') }}</el-button>
              </el-form-item>
              <el-form-item :label="T('Result')">
                <div class="command-result-wrap">
                  <div class="command-result-toolbar">
                    <span>{{ sending ? T('DashboardLoading') : commandError ? T('FailedToLoad') : commandCompleted ? T('CommandCompleted') : T('CommandWaiting') }}</span>
                    <div>
                      <el-button size="small" :disabled="!customCmd.res" @click="copyCmdResult">{{ T('CommandCopy') }}</el-button>
                      <el-button size="small" :disabled="!customCmd.res" @click="clearCmdResult">{{ T('CommandClear') }}</el-button>
                    </div>
                  </div>
                  <el-input class="command-result" type="textarea" readonly v-model="customCmd.res" rows="15" :placeholder="T('CommandWaiting')"></el-input>
                </div>
              </el-form-item>
            </el-form>
          </app-dialog>
        </page-section>
        </danger-zone>
      </el-tab-pane>
    </el-tabs>

  </div>
</template>


<script setup>
  import { create, list, remove, sendCmd, update } from '@/api/rustdesk'
  import { computed, nextTick, onMounted, reactive, ref } from 'vue'
  import { T } from '@/utils/i18n'
  import { keepFocusIn, restoreFocusWhenLost, triggeredWithFocus } from '@/utils/focus.mjs'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { ID_TARGET, RELAY_TARGET } from '@/views/rustdesk/options'
  import blocklist from '@/views/rustdesk/blocklist.vue'
  import blacklist from '@/views/rustdesk/blacklist.vue'
  import alwaysUseRelay from '@/views/rustdesk/always_use_relay.vue'
  import RelayServers from '@/views/rustdesk/relay_servers.vue'
  import mustLogin from '@/views/rustdesk/must_login.vue'
  import usage from '@/views/rustdesk/usage.vue'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import DangerZone from '@/components/ui/DangerZone.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'

  const activeName = ref('Simple')

  const idStatus = ref('DashboardLoading')
  const relayStatus = ref('DashboardLoading')
  const checkingCapabilities = ref(false)
  const canSendIdServerCmd = computed(() => idStatus.value === 'CommandAvailable')
  const canSendRelayServerCmd = computed(() => relayStatus.value === 'CommandAvailable')
  const canControlMustLogin = ref(false)
  const capabilityType = status => status === 'CommandAvailable' ? 'success' :
    status === 'DashboardLoading' ? 'info' : 'warning'
  const probe = async (target, status) => {
    const res = await sendCmd({ cmd: 'h', target }, { skipErrorMessage: true }).catch(() => false)
    const available = res?.code === 0 && typeof res.data === 'string' && res.data.trim().length > 0
    status.value = available ? 'CommandAvailable' :
      res?.code === 0 ? 'CommandHelpMissing' : 'CommandProbeFailed'
    if (target === ID_TARGET) {
      canControlMustLogin.value = available && res.data.split('\n').some(line => line.includes('must-login'))
    }
  }
  const refreshCapabilities = async (event) => {
    if (checkingCapabilities.value) return
    const initiatedWithFocus = triggeredWithFocus(event)
    const focused = document.activeElement
    const scope = event?.currentTarget?.closest('.server-control-page') || null
    checkingCapabilities.value = true
    if (initiatedWithFocus) nextTick(() => { if (checkingCapabilities.value) keepFocusIn(scope) })
    try {
      await Promise.all([probe(ID_TARGET, idStatus), probe(RELAY_TARGET, relayStatus)])
    } finally {
      checkingCapabilities.value = false
      if (initiatedWithFocus) {
        await nextTick()
        restoreFocusWhenLost(scope, [focused])
      }
    }
  }
  onMounted(refreshCapabilities)

  const canSendCmd = (target) => {
    if (checkingCapabilities.value) return false
    if (target === ID_TARGET) {
      return canSendIdServerCmd.value
    }
    if (target === RELAY_TARGET) {
      return canSendRelayServerCmd.value
    }
    return false
  }

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
  })
  const getList = async () => {
    if (listRes.loading) return
    listRes.loading = true
    listRes.error = false
    try {
      const res = await list(listQuery, { skipErrorMessage: true }).catch(() => false)
      if (!Array.isArray(res?.data?.list)) {
        listRes.error = true
        listRes.list = []
        listRes.total = 0
        return
      }
      listRes.list = res.data.list.map(row => ({ ...row, commandKey: row.id ? 'saved-' + row.id : row.target + '-' + row.cmd }))
      listRes.total = res.data.total
    } finally {
      listRes.loading = false
    }
  }
  const refreshList = async (event) => {
    if (listRes.loading) return
    const initiatedWithFocus = triggeredWithFocus(event)
    const focused = document.activeElement
    const scope = event?.currentTarget?.closest('.list-body') || null
    const run = getList()
    if (!initiatedWithFocus) return run
    await nextTick()
    if (listRes.loading) keepFocusIn(scope)
    await run
    await nextTick()
    restoreFocusWhenLost(scope, [focused])
  }
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }
  onMounted(getList)
  const del = async (row) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await remove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }
  const targetLabel = target => T(target === ID_TARGET ? 'CommandIdServer' : target === RELAY_TARGET ? 'RelayServer' : 'DashboardUnknown')
  const saving = ref(false)
  const formData = reactive({
    id: 0,
    cmd: '',
    alias: '',
    option: '',
    target: '',
    explain: '',
  })
  const formVisible = ref(false)
  const toAdd = () => {
    formVisible.value = true
    Object.assign(formData, { id: 0, cmd: '', alias: '', option: '', target: '', explain: '' })
  }
  const toUpdate = (row) => {
    formVisible.value = true
    formData.id = row.id
    formData.cmd = row.cmd
    formData.alias = row.alias
    formData.option = row.option
    formData.target = row.target
    formData.explain = row.explain
  }
  const submit = async () => {
    if (saving.value) return
    if (!formData.cmd.trim() || ![ID_TARGET, RELAY_TARGET].includes(formData.target)) {
      ElMessage.warning(T('CommandRequired'))
      return
    }
    saving.value = true
    try {
      const api = formData.id ? update : create
      const res = await api({ ...formData }).catch(() => false)
      if (res?.code === 0) {
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      saving.value = false
    }
  }
  const cancel = () => {
    formVisible.value = false
  }

  const showCmdForm = ref(false)
  const sending = ref(false)
  const commandError = ref(false)
  const commandCompleted = ref(false)
  const customCmd = reactive({
    cmd: '',
    option: '',
    target: '',
    res: '',
    example: '',
  })
  const showCmd = (row) => {
    if (sending.value) return
    commandError.value = false
    commandCompleted.value = false
    showCmdForm.value = true
    customCmd.cmd = row.cmd
    customCmd.option = row.id ? (row.option ?? '') : ''
    customCmd.res = ''
    customCmd.target = row.target
    customCmd.example = !row.id && row.option ? `${row.cmd} ${row.option}` : ''
  }
  const submitCmd = async () => {
    if (sending.value || !canSendCmd(customCmd.target) || !customCmd.cmd.trim()) return
    sending.value = true
    const payload = { cmd: customCmd.cmd, option: customCmd.option, target: customCmd.target }
    try {
      const cf = await ElMessageBox.confirm(T('CommandConfirmSend', { target: targetLabel(payload.target) }) + '\n' +
        payload.cmd + (payload.option ? ' ' + payload.option : ''), {
        confirmButtonText: T('Send'), cancelButtonText: T('Cancel'), type: 'warning',
      }).catch(() => false)
      if (!cf || !canSendCmd(payload.target)) return
      customCmd.res = ''
      commandError.value = false
      commandCompleted.value = false
      const res = await sendCmd(payload, { skipErrorMessage: true }).catch(() => false)
      if (res?.code === 0) {
        customCmd.res = typeof res.data === 'string' ? res.data : ''
        commandCompleted.value = true
        ElMessage.success(T('OperationSuccess'))
      } else {
        commandError.value = true
      }
    } finally {
      sending.value = false
    }
  }
  const clearCmdResult = () => {
    customCmd.res = ''
  }
  const copyCmdResult = async () => {
    if (!customCmd.res) return
    try {
      await navigator.clipboard.writeText(customCmd.res)
      ElMessage.success(T('CopySuccess'))
    } catch (_) {
      ElMessage.error(T('CopyFailed'))
    }
  }

</script>

<style scoped lang="scss">
.server-control-page {
  min-width: 0;
}

.command-groups {
  display: grid;
  grid-template-columns: 1fr;
  gap: 12px;
  align-items: start;
  min-width: 0;
}

.command-policies {
  display: flex;
  flex-direction: column;
  max-width: 1080px;
  min-width: 0;
}
.command-list-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 320px), 1fr));
  gap: 16px;
  align-items: start;
  min-width: 0;
}
.command-list-grid :deep(.command-panel) {
  max-width: 560px;
}
.command-policies :deep(.command-panel) {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.15fr);
  align-items: center;
  gap: 4px 16px;
  padding: 12px 0;
  border-top: 1px solid var(--color-border);
}
.command-policies :deep(.command-panel:first-child) { border-top: 0; padding-top: 0; }
.command-policies :deep(.command-panel:last-child) { padding-bottom: 0; }
.command-policies :deep(.command-panel .card-header) { grid-column: 1; margin: 0; }
.command-policies :deep(.command-panel > p) { grid-column: 1; margin: 0; }
.command-policies :deep(.command-panel > .el-form) { grid-column: 2; grid-row: 1 / span 3; min-width: 0; justify-self: end; width: 100%; max-width: 560px; }
.command-policies :deep(.command-toggle-form) { justify-content: flex-end; }
.command-policies :deep(.command-panel .el-form-item__content) { justify-content: flex-end; }
@media (max-width: 1000px) {
  .command-policies :deep(.command-panel) { grid-template-columns: minmax(0, 1fr); gap: 8px; }
  .command-policies :deep(.command-panel > .el-form) { grid-column: 1; grid-row: auto; justify-self: start; }
  .command-policies :deep(.command-toggle-form), .command-policies :deep(.command-panel .el-form-item__content) { justify-content: flex-start; }
}

:deep(.command-panel) {
  min-width: 0;
  margin: 0;
  .card-header {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 4px 12px;
    min-width: 0;
    margin-bottom: 8px;
  }
  .card-title {
    margin: 0;
    font-size: var(--font-size-section);
    line-height: var(--line-height-section);
    font-weight: 600;
  }
  > p, .command-details, .command-ip-list > p {
    margin: 0 0 8px;
    color: var(--color-muted);
    font-size: var(--font-size-secondary);
    line-height: var(--line-height-secondary);
  }
  .command-details > summary { cursor: pointer; }
  .command-details > p { margin: 4px 0 0; }
  .command-panel-actions { display: flex; align-items: flex-start; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
  .command-panel-actions > .card-header { margin-bottom: 0; }
  .card-tech { font-family: var(--font-mono); overflow-wrap: anywhere; }
  .el-form-item__content { min-width: 0; gap: 8px; flex-wrap: wrap; }
  .el-form-item { margin-bottom: 10px; min-width: 0; }
  .el-form-item:last-child { margin-bottom: 0; }
  .el-button + .el-button { margin-left: 0; }
  .el-button--danger:not(.is-plain):not(.is-text) {
    --el-button-text-color: var(--color-surface);
    --el-button-bg-color: var(--color-danger);
    --el-button-border-color: var(--color-danger);
    --el-button-hover-text-color: var(--color-surface);
    --el-button-hover-bg-color: color-mix(in srgb, var(--color-danger) 85%, var(--color-text));
    --el-button-hover-border-color: color-mix(in srgb, var(--color-danger) 85%, var(--color-text));
    --el-button-active-text-color: var(--color-surface);
    --el-button-active-bg-color: color-mix(in srgb, var(--color-danger) 75%, var(--color-text));
    --el-button-active-border-color: color-mix(in srgb, var(--color-danger) 75%, var(--color-text));
    --el-button-outline-color: var(--color-danger);
  }
  .el-button--danger.is-plain {
    --el-button-text-color: var(--color-danger);
    --el-button-bg-color: var(--color-surface);
    --el-button-border-color: var(--color-danger);
    --el-button-hover-text-color: var(--color-surface);
    --el-button-hover-bg-color: var(--color-danger);
    --el-button-hover-border-color: var(--color-danger);
    --el-button-active-text-color: var(--color-surface);
    --el-button-active-bg-color: color-mix(in srgb, var(--color-danger) 85%, var(--color-text));
    --el-button-active-border-color: color-mix(in srgb, var(--color-danger) 85%, var(--color-text));
    --el-button-outline-color: var(--color-danger);
  }
  .el-button--danger.is-text {
    --el-button-text-color: var(--color-danger);
    --el-button-hover-text-color: color-mix(in srgb, var(--color-danger) 80%, var(--color-text));
    --el-button-active-text-color: color-mix(in srgb, var(--color-danger) 80%, var(--color-text));
    --el-button-outline-color: var(--color-danger);
  }
  .el-button--danger.is-text:not(.is-disabled):hover {
    color: color-mix(in srgb, var(--color-danger) 80%, var(--color-text));
    background-color: color-mix(in srgb, var(--color-danger) 8%, var(--color-surface));
  }
  .el-button--danger.is-text:not(.is-disabled):active {
    color: color-mix(in srgb, var(--color-danger) 80%, var(--color-text));
    background-color: color-mix(in srgb, var(--color-danger) 14%, var(--color-surface));
  }
  .data-table { width: 100%; min-width: 0; }
  .command-toggle-form { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
  .command-toggle-form .el-form-item { margin: 0; }
  .command-ip-list { width: 100%; max-height: 220px; overflow: auto; min-height: 48px; }
  .command-ip-list ul { margin: 0; padding: 0; list-style: none; }
  .command-ip-list li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
    padding: 4px 0;
    border-bottom: 1px solid var(--color-border);
    overflow-wrap: anywhere;
  }
  .command-ip-list code { font-family: var(--font-mono); }
}

.server-command-tabs {
  margin-top: 18px;
  min-height: 520px;
}

// Keep the existing advanced catalog actions reachable at narrow widths.
:deep(.list-body .page-section__actions) {
  flex-wrap: wrap;
  max-width: 100%;
  min-width: 0;
}
:deep(.list-body .page-section__actions .el-button + .el-button) { margin-left: 0; }

:deep(.command-result textarea) {
  min-height: 260px !important;
  border-color: transparent;
  background: var(--color-code-bg);
  color: var(--color-text);
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1.6;
}

.command-target-alert {
  margin-bottom: 16px;
}

.command-runtime-alert.el-alert--warning {
  --el-alert-bg-color: var(--color-warning-soft);
  background-color: var(--color-warning-soft);
  color: var(--color-text);
}
.command-runtime-alert.el-alert--warning :deep(.el-alert__icon),
.command-runtime-alert.el-alert--warning :deep(.el-alert__title) {
  color: var(--color-text);
}

.command-result-wrap {
  width: 100%;
  overflow: hidden;
  border: 1px solid var(--color-border);
  border-radius: 14px;
  background: var(--color-surface);
}

.command-result-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding: 10px 12px;
  border-bottom: 1px solid var(--color-border);
  background: var(--color-surface-2);
  color: var(--color-muted);
  font-size: 12px;
}


</style>
