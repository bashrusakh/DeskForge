<template>
  <div class="devices-page">
    <el-card class="list-query device-filter-card" shadow="hover">
      <el-form inline label-position="top" @submit.prevent="handlerQuery">
        <el-form-item label="ID">
          <el-input v-model="listQuery.id" clearable/>
        </el-form-item>
        <el-form-item :label="T('Hostname')">
          <el-input v-model="listQuery.hostname" clearable/>
        </el-form-item>
        <el-form-item :label="T('Alias')">
          <el-input v-model="listQuery.alias" clearable/>
        </el-form-item>
        <el-form-item :label="T('DeviceGroup')">
          <el-select v-model="listQuery.group_id" filterable clearable :value-on-clear="null"
                     :loading="groupListRes.loading">
            <el-option :value="0" :label="T('UngroupedDevices')"/>
            <el-option v-if="listQuery.group_id > 0 && !groupListRes.list.some(group => group.id === listQuery.group_id)"
                       :value="listQuery.group_id" :label="'#' + listQuery.group_id"/>
            <el-option v-for="group in groupListRes.list" :key="group.id" :value="group.id" :label="group.name"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('DashboardPresence')" label-width="auto">
          <el-select v-model="listQuery.presence" clearable :value-on-clear="null">
            <el-option value="online" :label="T('DeviceOnline')"/>
            <el-option value="offline" :label="T('DeviceOffline')"/>
            <el-option value="unknown" :label="T('DashboardUnknown')"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('DeviceRegistrationState')" label-width="auto">
          <el-select v-model="listQuery.match_state" clearable :value-on-clear="null">
            <el-option v-for="item in matchStateOptions" :key="item.value" :value="item.value" :label="item.label"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('DeviceHttpActivity')">
          <el-select v-model="listQuery.time_ago" clearable>
            <el-option
                v-for="item in timeFilters"
                :key="item.value"
                :label="item.text"
                :value="item.value"
                :disabled="item.value === 0"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('Username')">
          <el-input v-model="listQuery.username" clearable/>
        </el-form-item>
        <el-form-item label="IP">
          <el-input v-model="listQuery.ip" clearable/>
        </el-form-item>
        <el-form-item>
          <el-button native-type="submit" type="primary">{{ T('Filter') }}</el-button>
          <el-button :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
          <el-popover :visible="showImport" placement="bottom" :width="600">
            <el-upload
                class="upload-demo"
                drag
                accept=".csv"
                :before-upload="parseCsv"
                :disabled="importing"
            >
              <el-icon class="el-icon--upload">
                <upload-filled/>
              </el-icon>
              <div class="el-upload__text">
                {{ T('Drop file here or click to upload') }}
              </div>
              <template #tip>
                <div class="el-upload__tip">
                  {{ T('Please upload csv file') }} <br>
                  {{ T('Columns') }}: <span style="font-weight: bold;font-size: 15px">id,cpu,hostname,memory,os,username,uuid,version,group_id</span>
                  <br>
                  <span>{{ T('PeerImportGroupIgnored') }}</span>
                  <br>
                  <span>{{ T('You can reference export file') }}</span>
                </div>
              </template>
            </el-upload>
            <el-button :disabled="importing" @click="showImport=false" type="primary">{{ T('Cancel') }}</el-button>
            <template #reference>
              <el-button :loading="importing" @click="showImport=true">{{ T('Import') }}</el-button>
            </template>
          </el-popover>
        </el-form-item>
      </el-form>
      <div v-if="groupListRes.error" role="alert">
        {{ T('DeviceGroup') }}: {{ T('FailedToLoad') }}
        <el-button text @click="getGroupList">{{ T('Refresh') }}</el-button>
      </div>
    </el-card>
    <el-card class="list-body device-table-card" shadow="hover">
      <div class="device-table-toolbar">
        <div>
          <div class="device-table-title">{{ T('AllDevices') }}</div>
          <div class="device-table-subtitle">{{ T('DeviceListHelp') }}</div>
        </div>
        <div class="device-table-actions">
          <el-button @click="toExport">{{ T('Export') }}</el-button>
          <el-button :icon="Setting" @click="showColumnSetting">{{ T('Columns') }}</el-button>
        </div>
      </div>
      <div v-if="!listRes.loading && !listRes.error" class="peer-snapshot">
        <template v-if="snapshotLabel">
          {{ T('DeviceSnapshotAt', { time: snapshotLabel }) }}
          <span v-if="snapshotStale"> · {{ T('DeviceSnapshotStale') }}</span>
        </template>
        <template v-else>{{ T('DashboardPresenceSnapshotUnavailable') }}</template>
      </div>
      <actions-toolbar :selected="multipleSelection">
        <template #default="{ disabled, selected }">
          <el-button :disabled="disabled" @click="toBatchAddToAB">
            {{ T('BatchAddToAB') }} ({{ selected.length }})
          </el-button>
          <el-button type="danger" :disabled="disabled" @click="toBatchDelete">
            {{ T('DeleteSelected') }} ({{ selected.length }})
          </el-button>
        </template>
      </actions-toolbar>

      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          v-show="!listRes.error"
          @sort-change="changeSort"
          :data="listRes.list"
          :loading="listRes.loading"
          border
          size="small"
          selectable
          @selection-change="handleSelectionChange"
          row-key="row_id"
          :columns="tableColumns"
      >
        <template #status="{ row }">
          <peer-presence :status="presence(row)"/>
        </template>
        <template #hbbsStatus="{ row }">
          <el-tooltip :content="deviceStatusHint(row)" placement="top">
            <el-tag size="small" :type="peerHbbsStatusTagType(peerHbbsStatus(row))">
              {{ T(peerHbbsStatusKey(peerHbbsStatus(row))) }}
            </el-tag>
          </el-tooltip>
        </template>
        <template #id="{ row }">
          <copyable-text v-if="row.id" :text="row.id" />
          <span v-else class="device-muted">—</span>
        </template>
        <template #registration="{ row }">
          <div class="device-registration">
            <el-tag size="small" :type="matchStateTagType(row.match_state)">{{ matchStateLabel(row.match_state) }}</el-tag>
            <span v-if="row.quarantine_reason" class="device-quarantine" :title="row.quarantine_reason">{{ row.quarantine_reason }}</span>
          </div>
        </template>
        <template #guid="{ row }">
          <copyable-text v-if="row.guid" :text="row.guid" />
          <span v-else class="device-muted">—</span>
        </template>
        <template #lastHbbsSeen="{ row }">
          <div class="last_oline_time">
            <span :title="hbbsSeenLabel(row) || undefined">{{ hbbsSeenLabel(row) || '—' }}</span>
          </div>
        </template>
        <template #lastOnlineTime="{ row }">
          <div class="last_oline_time">
            <span :title="lastSeenAbsolute(row) || undefined">{{ lastSeenLabel(row) || '—' }}</span>
          </div>
        </template>
        <template #lastSysinfoAt="{ row }">
          <div class="last_oline_time">
            <span :title="inventoryLabel(row) || undefined">{{ inventoryLabel(row) || '—' }}</span>
          </div>
        </template>
        <template #group="{ row }">
          <span v-if="row.group_id"> <el-tag>{{ groupListRes.list.find(g => g.id === row.group_id)?.name || '#' + row.group_id }} </el-tag> </span>
          <span v-else> - </span>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'connectByClient', label: T('RowConnect'), run: () => connectByClient(row.id) },
            { id: 'enableDevice', label: T('EnableDevice'), run: () => changeStatus(row, 0), visible: peerIsMatched(row), disabled: peerStatusActionDisabled(row, 0) },
            { id: 'disableDevice', label: T('DisableDevice'), run: () => changeStatus(row, 1), visible: peerIsMatched(row), disabled: peerStatusActionDisabled(row, 1) },
            { id: 'toAssign', label: T('Assign'), run: () => toAssign(row), visible: peerIsMatched(row) },
            { id: 'toWebClientLink', label: T('RowWebClient'), run: () => toWebClientLink(row), visible: Number(appStore.setting.appConfig.web_client) === 1 },
            { id: 'toAddressBook', label: T('AddToAddressBook'), run: () => toAddressBook(row) },
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) },
            { id: 'toDelete', label: T('Delete'), danger: true, run: () => deletePeer(row) }
          ]" />
        </template>
      </data-table>
    </el-card>
    <page-section class="list-page">
      <el-pagination background
                     layout="prev, pager, next, sizes, jumper"
                     :page-sizes="[10,20,50,100]"
                     v-model:page-size="listQuery.page_size"
                     v-model:current-page="listQuery.page"
                     :total="listRes.total">
      </el-pagination>
    </page-section>
    <app-dialog
        v-model="formVisible"
        :loading="submitting"
        :title="T('Update')"
        width="800"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" :disabled="submitting" label-width="120px">
        <p class="dialog-hint">{{ T('DeviceIdentityReadOnly') }}</p>
        <el-form-item label="ID" prop="id">
          <el-input :model-value="formData.id || '—'" disabled/>
        </el-form-item>
        <el-form-item :label="T('Uuid')" prop="uuid">
          <el-input :model-value="formData.uuid || '—'" disabled/>
        </el-form-item>
        <el-form-item :label="T('DeviceRegistrationState')">
          <el-input :model-value="matchStateLabel(formData.match_state)" disabled/>
        </el-form-item>
        <el-form-item :label="T('DeviceGuid')">
          <el-input :model-value="formData.guid || '—'" disabled/>
        </el-form-item>
        <el-form-item v-if="formData.quarantine_reason" :label="T('DeviceQuarantineReason')">
          <el-input :model-value="formData.quarantine_reason" disabled/>
        </el-form-item>
        <el-form-item :label="T('DeviceHbbsSeen')">
          <el-input :model-value="hbbsSeenLabel(formData) || '—'" disabled/>
        </el-form-item>
        <el-form-item :label="T('DeviceHttpActivity')">
          <el-input :model-value="lastSeenAbsolute(formData) || '—'" disabled/>
        </el-form-item>
        <el-form-item :label="T('DeviceInventoryUpdated')">
          <el-input :model-value="inventoryLabel(formData) || '—'" disabled/>
        </el-form-item>
        <el-form-item :label="T('Username')" prop="username">
          <el-input v-model="formData.username"></el-input>
        </el-form-item>
        <el-form-item :label="T('Hostname')" prop="hostname">
          <el-input v-model="formData.hostname"></el-input>
        </el-form-item>
        <el-form-item label="CPU" prop="cpu">
          <el-input v-model="formData.cpu"></el-input>
        </el-form-item>
        <el-form-item :label="T('Memory')" prop="memory">
          <el-input v-model="formData.memory"></el-input>
        </el-form-item>
        <el-form-item :label="T('Os')" prop="os">
          <el-input v-model="formData.os"></el-input>
        </el-form-item>
        <el-form-item :label="T('Version')" prop="version">
          <el-input v-model="formData.version"></el-input>
        </el-form-item>
        <el-form-item :label="T('Alias')" prop="alias">
          <el-input v-model="formData.alias"></el-input>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="assignVisible"
        :title="T('PeerAssignTitle')"
        :loading="assignSubmitting"
        width="640"
        @confirm="submitAssign"
    >
      <el-form class="dialog-form" :disabled="assignSubmitting" label-width="140px" @submit.prevent="submitAssign">
        <el-form-item label="ID">
          <el-input :model-value="assignRow?.id || '#' + (assignRow?.row_id ?? '')" disabled/>
        </el-form-item>
        <el-form-item :label="T('PeerAssignState')">
          <el-tag :type="peerAssignmentStateTagType(assignRow?.assignment_state)">
            {{ T(peerAssignmentStateKey(assignRow?.assignment_state)) }}
          </el-tag>
        </el-form-item>
        <p class="dialog-hint">{{ T('PeerAssignmentStateHint') }}</p>
        <el-form-item :label="T('PeerAssignUser')">
          <el-select v-model="assignForm.user_id" filterable>
            <el-option :value="0" :label="T('PeerAssignUnassignUser')"/>
            <el-option v-if="assignRow && assignRow.user_id > 0 && !allUsers.some(user => user.id === assignRow.user_id)"
                       :value="assignRow.user_id" :label="'#' + assignRow.user_id"/>
            <el-option v-for="item in allUsers" :key="item.id" :label="item.username" :value="item.id"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('PeerAssignGroup')">
          <el-select v-model="assignForm.group_id" filterable>
            <el-option :value="0" :label="T('PeerAssignClearGroup')"/>
            <el-option v-if="assignRow && assignRow.group_id > 0 && !groupListRes.list.some(group => group.id === assignRow.group_id)"
                       :value="assignRow.group_id" :label="'#' + assignRow.group_id"/>
            <el-option v-for="item in groupListRes.list" :key="item.id" :label="item.name" :value="item.id"/>
          </el-select>
          <div v-if="groupListRes.error" role="alert">
            {{ T('FailedToLoad') }}
            <el-button text :disabled="assignSubmitting" @click="getGroupList">{{ T('Refresh') }}</el-button>
          </div>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="importResultVisible"
        :title="T('PeerImportResultTitle')"
        width="800"
        :show-confirm="false"
    >
      <p>
        {{ T('PeerImportResultSummary', {
          total: importResult.total, updated: importResult.updated,
          notFound: importResult.notFound, invalid: importResult.invalid, error: importResult.error
        }) }}
      </p>
      <p v-if="importResult.skipped.length" class="dialog-hint">
        {{ T('PeerImportSkipped', { rows: importResult.skipped.map(row => '#' + row.record).join(', ') }) }}
      </p>
      <template v-if="importResult.failures.length">
        <p class="dialog-hint">{{ T('PeerImportErrorsHelp') }}</p>
        <el-table :data="importResult.failures" size="small" border>
          <el-table-column prop="index" :label="T('Index')" width="80"/>
          <el-table-column prop="id" label="ID" min-width="140"/>
          <el-table-column prop="result" :label="T('Result')" width="110"/>
          <el-table-column prop="reason" :label="T('Reason')" min-width="160"/>
        </el-table>
      </template>
    </app-dialog>

    <app-dialog
        v-model="ABFormVisible"
        :title="T('AddToAddressBook')"
        :loading="ABFormBusy"
        width="800"
        destroy-on-close
        :show-confirm="false"
        :hide-footer="true"
    >
      <createABForm :peer="clickRow" @success="ABFormVisible=false" @cancel="ABFormVisible=false" @busy="ABFormBusy=$event"></createABForm>
    </app-dialog>

    <app-dialog
        v-model="batchABFormVisible"
        :title="T('BatchAddToAB')"
        :loading="batchABSubmitting"
        width="800"
        @confirm="submitBatchAddToAB"
    >
      <p>{{ T('ABSelectedDevices', { count: batchABFormData.peer_ids.length }) }}</p>
      <el-form class="dialog-form" ref="batchABForm" :model="batchABFormData" :disabled="batchABSubmitting" label-width="120px" @submit.prevent="submitBatchAddToAB">
        <el-form-item :label="T('Owner')" prop="user_id" required>
          <el-select v-model="batchABFormData.user_id" filterable @change="changeUserForBatchCreateAB">
            <el-option
                v-for="item in allUsers"
                :key="item.id"
                :label="item.username"
                :value="item.id"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('AddressBook')" required prop="collection_id">
          <el-select v-model="batchABFormData.collection_id" filterable clearable :value-on-clear="null"
                     :loading="collectionListResForBatchCreateAB.loading"
                     :disabled="!batchABFormData.user_id || collectionListResForBatchCreateAB.loading || collectionListResForBatchCreateAB.error">
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-for="c in collectionListResForBatchCreateAB.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
          <directory-feedback :state="collectionListResForBatchCreateAB" @retry="retryBatchCollections"/>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="columnSettingVisible"
        :title="T('ColumnSetting')"
        :confirm-text="T('Save')"
        @confirm="saveColumnSetting"
    >
      <div v-for="(row, index) in columnDraft" :key="row.name" class="column-setting-row">
        <el-checkbox v-model="row.visible">{{ T(row.label) }}</el-checkbox>
        <div class="column-setting-actions">
          <el-button :icon="ArrowUp" :disabled="index === 0"
                     :aria-label="T('MoveColumnUp', { param: T(row.label) })"
                     :title="T('MoveColumnUp', { param: T(row.label) })"
                     @click="reorderColumn(index, -1, $event)"/>
          <el-button :icon="ArrowDown" :disabled="index === columnDraft.length - 1"
                     :aria-label="T('MoveColumnDown', { param: T(row.label) })"
                     :title="T('MoveColumnDown', { param: T(row.label) })"
                     @click="reorderColumn(index, 1, $event)"/>
        </div>
      </div>
    </app-dialog>
  </div>
</template>

<script setup>
  import { computed, nextTick, onActivated, onMounted, reactive, ref, watch } from 'vue'
  import { assign, batchRemove, importPeers, list, remove, setStatus, update } from '@/api/peer'
  import { list as groupList } from '@/api/device_group'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { toWebClientLink } from '@/utils/webclient'
  import { T } from '@/utils/i18n'
  import { deviceColumnWidth } from '@/views/peer/deviceColumnWidth.mjs'
  import { peerInstant, peerMatchStateKey } from '@/utils/peerPresence.mjs'
  import { usePeerSnapshot } from '@/composables/usePeerSnapshot'
  import PeerPresence from '@/components/ui/PeerPresence.vue'
  import { parseCsvRows } from '@/utils/file'
  import { downloadCsvRows } from '@/utils/exportCsv'
  import { preparePeerImport, importPeerRows } from './peerCsvImport.mjs'
  import {
    deleteOutcomeLine, deleteOutcomeMessageKey, peerAssignmentStateKey, peerAssignmentStateTagType,
    peerAssignPayload, peerHbbsStatus, peerHbbsStatusKey, peerHbbsStatusTagType, peerIsMatched,
    peerStatusActionDisabled, summarizeDeleteOutcomes, summarizeImportResults,
  } from './peerManagement.mjs'
  import { loadAllUsers } from '@/global'
  import { useAppStore } from '@/store/app'
  import { connectByClient } from '@/utils/peer'
  import { normalizeDeviceId } from '@/utils/deviceConnection.mjs'
  import { ArrowUp, ArrowDown, Setting } from '@element-plus/icons-vue'
  import { batchCreateFromPeers } from '@/api/address_book'
  import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
  import createABForm from '@/views/peer/createABForm.vue'
  import { UploadFilled } from '@element-plus/icons-vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import { ownerId, collectionId, directoryIssue } from '@/views/address_book/contactDirectoryScope.mjs'
  import { loadDirectoryRows } from '@/utils/directoryRows.mjs'
  import { cloneColumnSettings, readColumnSettings, moveColumn, persistColumnSettings } from './columnSettings.mjs'
  import { createPeerForm } from './peerForm.mjs'

  const appStore = useAppStore()

  //group
  const groupListRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const getGroupList = async () => {
    if (groupListRes.loading) return
    groupListRes.loading = true
    groupListRes.error = false
    try {
      const rows = await loadDirectoryRows(groupList)
      groupListRes.list = rows
      groupListRes.total = rows.length
    } catch {
      groupListRes.error = true
      groupListRes.list = []
      groupListRes.total = 0
    } finally {
      groupListRes.loading = false
    }
  }
  onMounted(getGroupList)
  onActivated(getGroupList)
  //

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: "", sort_order: "",
    time_ago: null,
    presence: null,
    match_state: null,
    id: '',
    hostname: '',
    alias: '',
    group_id: null,
    username: '',
    ip: '',
  })

  const sortFields = ["id","hostname","last_online_time","created_at"]
  const { getList, presence, snapshotLabel, snapshotStale, lastSeenLabel, lastSeenAbsolute, hbbsSeenLabel, inventoryLabel } = usePeerSnapshot(listQuery, listRes, list)
  const matchStateOptions = computed(() => [0, 1, 2, 3].map(value => ({ value, label: T(peerMatchStateKey(value)) })))
  const matchStateLabel = value => T(peerMatchStateKey(value))
  const matchStateTagType = value => value === 1 ? 'success' : value === 2 ? 'danger' : value === 3 ? 'warning' : 'info'
  const deviceStatusHint = row => peerHbbsStatus(row) === 'unknown'
    ? T('PeerStatusUnknownHint')
    : T('PeerStatusConfirmedAt', { time: peerInstant(row.hbbs_status_at) || '—' })
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, "")
  const handlerQuery = () => {
    listQuery.id = normalizeDeviceId(listQuery.id)
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  // Status is applied by HBBS and read back by the API: the list is refreshed
  // only after a confirmed answer, and a failure never reports success.
  const changeStatus = async (row, status) => {
    const cf = await ElMessageBox.confirm(
      T(status === 1 ? 'PeerDisableConfirm' : 'PeerEnableConfirm', {
        id: row.id || '#' + row.row_id,
        current: T(peerHbbsStatusKey(peerHbbsStatus(row))),
      }),
      {
        confirmButtonText: T('Confirm'),
        cancelButtonText: T('Cancel'),
        type: 'warning',
      },
    ).catch(_ => false)
    if (!cf) return false
    const res = await setStatus({ row_id: row.row_id, status }).catch(_ => false)
    if (!res) return false
    ElMessage.success(T(status === 1 ? 'PeerDisabled' : 'PeerEnabled'))
    getList()
    return true
  }

  // Delete ends the registration and clears the assignment; the row stays as
  // history. The outcome token is reported instead of a generic success.
  const deletePeer = async (row) => {
    const cf = await ElMessageBox.confirm(
      T('PeerDeleteConfirm', { id: row.id || '#' + row.row_id }),
      {
        confirmButtonText: T('Confirm'),
        cancelButtonText: T('Cancel'),
        type: 'warning',
      },
    ).catch(_ => false)
    if (!cf) return false
    const res = await remove({ row_id: row.row_id }).catch(_ => false)
    if (!res) return false
    const outcome = res.data && typeof res.data === 'object' ? res.data : {}
    ElMessage[outcome.result === 'deleted' ? 'success' : 'warning'](T(deleteOutcomeMessageKey(outcome)))
    getList()
    return true
  }
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const formVisible = ref(false)
  const form = ref(null)
  const submitting = ref(false)
  const formData = reactive(createPeerForm())

  const toEdit = (row) => {
    Object.assign(formData, createPeerForm(row))
    formVisible.value = true
  }
  const submit = async () => {
    if (submitting.value) return
    submitting.value = true
    try {
      if (!await form.value?.validate().catch(() => false)) return
      // Identity fields stay in the payload unchanged: the update endpoint
      // writes id/uuid unconditionally, so omitting them would clear them.
      const res = await update({ ...formData }).catch(() => false)
      if (res?.code === 0) {
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      submitting.value = false
    }
  }

  const timeFilters = computed(() => [
    { text: T('MinutesLess', { param: 1 }, 1), value: -60 },
    { text: T('HoursLess', { param: 1 }, 1), value: -3600 },
    { text: T('DaysLess', { param: 1 }, 1), value: -86400 },
    { text: '---------', value: 0 },
    { text: T('MinutesAgo', { param: 1 }, 1), value: 60 },
    { text: T('HoursAgo', { param: 1 }, 1), value: 3600 },
    { text: T('DaysAgo', { param: 1 }, 1), value: 86400 },
    { text: T('MonthsAgo', { param: 1 }, 1), value: 2592000 },
    // { text: T('YearsAgo', { param: 1 }, 1), value: 31536000 },
  ])

  const toExport = async () => {
    // Paginated export: iterate through pages until the server returns a short
    // page (or none). Previously this asked for page_size=1000000 in a single
    // call which could DoS the API on large deployments and never finished if
    // the dataset exceeded the limit. The MAX_ROWS cap keeps the browser
    // responsive if pagination is misbehaving server-side.
    const PAGE_SIZE = 1000
    const MAX_ROWS = 100000
    const q = { ...listQuery, page_size: PAGE_SIZE, page: 1 }
    const all = []
    let truncated = false
    let pageFailed = false
    while (all.length < MAX_ROWS) {
      const res = await list(q).catch(_ => false)
      if (res?.code === 0 && res.data?.total === 0 && res.data.list == null) break
      if (res?.code !== 0 || !res.data || !Array.isArray(res.data.list)) {
        pageFailed = true
        break
      }
      all.push(...res.data.list)
      if (res.data.list.length < PAGE_SIZE) break
      q.page++
    }
    if (all.length >= MAX_ROWS) {
      truncated = true
    }
    if (pageFailed) {
      ElMessage.error(T('ExportPageFailed'))
      return
    }
    if (all.length) {
      const data = all.slice(0, MAX_ROWS).map(item => {
        item.last_online_time = item.last_online_time ? new Date(item.last_online_time * 1000).toLocaleString() : '-'
        delete item.user_id
        delete item.user
        return item
      })
      downloadCsvRows(data, 'peers.csv')
      if (truncated) {
        ElMessage.warning(T('ExportTruncated', { param: MAX_ROWS }))
      }
    } else {
      ElMessage.info(T('TableNoRecords'))
    }
  }

  const showImport = ref(false)
  const importing = ref(false)
  const importResultVisible = ref(false)
  const importResult = reactive({
    total: 0, updated: 0, notFound: 0, invalid: 0, error: 0, failed: 0,
    rows: [], failures: [], skipped: [],
  })
  const parseCsv = async file => {
    if (importing.value) return false
    importing.value = true
    try {
      const prepared = preparePeerImport(parseCsvRows(await file.text()))
      if (prepared.empty) {
        ElMessage.warning(T('CsvNoData'))
        return false
      }
      if (prepared.missing.length) {
        ElMessage.error(T('ImportMissingColumns', { param: prepared.missing.join(', ') }))
        return false
      }
      const { results, requestFailed } = await importPeerRows(prepared.valid, importPeers)
      if (requestFailed) {
        // Nothing is reported as imported without a per-row result.
        ElMessage.error(T('PeerImportRequestFailed'))
        return false
      }
      const summary = summarizeImportResults(results)
      Object.assign(importResult, summary, { skipped: prepared.skipped })
      importResultVisible.value = true
      showImport.value = false
      if (summary.updated) getList()
    } catch {
      ElMessage.error(T('PeerImportReadFailed'))
    } finally {
      importing.value = false
    }
    // This is a local parser, not an Element Plus network upload.
    return false
  }

  const ABFormVisible = ref(false)
  const ABFormBusy = ref(false)
  const clickRow = ref({})
  const toAddressBook = (row) => {
    clickRow.value = row
    ABFormVisible.value = true
  }

  const multipleSelection = ref([])
  const handleSelectionChange = (val) => {
    multipleSelection.value = val
  }
  // The batch endpoint answers one outcome per row. Report each one instead of
  // a generic success; a kept or unknown row must stay visible.
  const toBatchDelete = async () => {
    const rows = multipleSelection.value
    if (!rows.length) {
      ElMessage.warning(T('PleaseSelectData'))
      return
    }
    const cf = await ElMessageBox.confirm(
      T('PeerBatchDeleteConfirm', { count: rows.length }),
      {
        confirmButtonText: T('Confirm'),
        cancelButtonText: T('Cancel'),
        type: 'warning',
      },
    ).catch(_ => false)
    if (!cf) return
    const res = await batchRemove({ row_ids: rows.map(row => row.row_id) }).catch(_ => false)
    if (!res) return
    multipleSelection.value = []
    getList()
    const summary = summarizeDeleteOutcomes(res.data)
    if (!summary.total) {
      ElMessage.warning(T('PeerBatchDeleteUnknownResult'))
      return
    }
    if (summary.complete) {
      ElMessage.success(T('PeerBatchDeleteAllDeleted', { count: summary.deleted }))
      return
    }
    const lines = [
      T('PeerBatchDeleteSummary', {
        deleted: summary.deleted, unknown: summary.unknown, notFound: summary.notFound,
      }),
      T('PeerBatchDeletePartial'),
      ...summary.rows.map(deleteOutcomeLine),
    ]
    await ElMessageBox.alert(lines.join('\n'), T('PeerBatchDeleteResult'), {
      type: summary.deleted ? 'warning' : 'error',
      confirmButtonText: T('Confirm'),
    }).catch(() => {})
  }

  // 批量添加到地址簿 start
  const { allUsers, getAllUsers } = loadAllUsers()
  onMounted(getAllUsers)

  // Assignment is its own audited action: the edit dialog no longer changes
  // the device group. Only changed fields are sent; an explicit 0 clears.
  const assignVisible = ref(false)
  const assignSubmitting = ref(false)
  const assignRow = ref(null)
  const assignForm = reactive({ user_id: 0, group_id: 0 })
  const toAssign = (row) => {
    assignRow.value = row
    assignForm.user_id = Number(row.user_id) || 0
    assignForm.group_id = Number(row.group_id) || 0
    assignVisible.value = true
  }
  const submitAssign = async () => {
    if (assignSubmitting.value || !assignRow.value) return
    const payload = peerAssignPayload(assignRow.value, assignForm.user_id, assignForm.group_id)
    if (Object.keys(payload).length === 1) {
      ElMessage.info(T('PeerAssignNoChanges'))
      return
    }
    assignSubmitting.value = true
    try {
      const res = await assign(payload).catch(() => false)
      if (!res) return
      ElMessage.success(T('OperationSuccess'))
      assignVisible.value = false
      getList()
    } finally {
      assignSubmitting.value = false
    }
  }

  const {
    listRes: collectionListResForBatchCreateAB,
    listQuery: collectionListQueryForBatchCreateAB,
    getList: getCollectionListForBatchCreateAB,
  } = useCollectionRepositories('admin')
  collectionListQueryForBatchCreateAB.page_size = 9999
  const batchABForm = ref(null)
  const batchABSubmitting = ref(false)
  const batchABFormVisible = ref(false)
  const batchABFormData = ref({ collection_id: null, tags: [], peer_ids: [], user_id: null })
  const changeUserForBatchCreateAB = (val) => {
    batchABFormData.value.collection_id = null
    getCollectionListForBatchCreateAB.reset()
    collectionListQueryForBatchCreateAB.user_id = ownerId(val)
    if (ownerId(val) !== null) {
      batchABFormData.value.collection_id = 0
      return getCollectionListForBatchCreateAB()
    }
  }
  const retryBatchCollections = () => {
    if (ownerId(batchABFormData.value.user_id) !== null) return getCollectionListForBatchCreateAB()
  }
  const toBatchAddToAB = () => {
    const ids = [...new Set(multipleSelection.value.map(i => i.row_id))]
    if (!ids.length || ids.some(id => ownerId(id) === null)) {
      ElMessage.warning(T('PleaseSelectData'))
      return
    }
    getCollectionListForBatchCreateAB.reset()
    collectionListQueryForBatchCreateAB.user_id = null
    batchABFormData.value = { collection_id: null, tags: [], peer_ids: ids, user_id: null }
    batchABFormVisible.value = true
    batchABForm.value?.clearValidate()
  }
  const submitBatchAddToAB = async () => {
    if (batchABSubmitting.value || !batchABFormVisible.value) return
    batchABSubmitting.value = true
    try {
      if (!await batchABForm.value?.validate().catch(() => false)) return
      const { user_id, collection_id, peer_ids } = batchABFormData.value
      const owner = ownerId(user_id)
      const collection = collectionId(collection_id)
      if (owner === null || !allUsers.value.some(u => u.id === owner)) {
        ElMessage.warning(T('ParamRequired', { param: T('Owner') }))
        return
      }
      const issue = directoryIssue(collectionListResForBatchCreateAB)
      if (issue) { ElMessage.warning(T(issue)); return }
      if (collection === null || (collection !== 0 && !collectionListResForBatchCreateAB.list.some(c => c.id === collection))) {
        ElMessage.warning(T('ParamRequired', { param: T('AddressBook') }))
        return
      }
      if (!peer_ids.length) { ElMessage.warning(T('PleaseSelectData')); return }
      const res = await batchCreateFromPeers({ user_id: owner, collection_id: collection, peer_ids: [...peer_ids], tags: [] }).catch(() => false)
      if (res?.code === 0) {
        const { created, skipped, failed } = res.data || {}
        if ([created, skipped, failed].every(Number.isInteger)) {
          ElMessage[failed ? 'warning' : 'success'](T('ABBatchResult', { created, skipped, failed }))
          if (failed) return
        } else {
          ElMessage.warning(T('ABBatchUnknownResult'))
          return
        }
        batchABFormVisible.value = false
      }
    } finally {
      batchABSubmitting.value = false
    }
  }
  // 批量添加到地址簿 end

  const columnSettingVisible = ref(false)
  const allColumns = ref([
    { name: 'id', visible: true, label: 'Id' },
    { name: 'match_state', visible: true, label: 'DeviceRegistrationState' },
    { name: 'hbbs_status', visible: true, label: 'DeviceStatus' },
    { name: 'guid', visible: true, label: 'DeviceGuid' },
    { name: 'cpu', visible: true, label: 'Cpu' },
    { name: 'hostname', visible: true, label: 'Hostname' },
    { name: 'memory', visible: true, label: 'Memory' },
    { name: 'os', visible: true, label: 'Os' },
    { name: 'last_hbbs_seen', visible: true, label: 'DeviceHbbsSeen' },
    { name: 'last_online_time', visible: true, label: 'DeviceHttpActivity' },
    { name: 'last_sysinfo_at', visible: true, label: 'DeviceInventoryUpdated' },
    { name: 'last_online_ip', visible: true, label: 'LastOnlineIp' },
    { name: 'username', visible: true, label: 'Username' },
    { name: 'group_id', visible: true, label: 'Group' },
    { name: 'uuid', visible: true, label: 'Uuid' },
    { name: 'version', visible: true, label: 'Version' },
    { name: 'alias', visible: true, label: 'Alias' },
    { name: 'created_at', visible: true, label: 'CreatedAt' },
    { name: 'updated_at', visible: true, label: 'UpdatedAt' },
  ])
  const visibleColumns = ref(readColumnSettings(() => localStorage.getItem('peer_visible_columns'), allColumns.value))
  const columnDraft = ref([])

  const columnProps = {
    id: { prop: 'id', label: 'ID', align: 'left', width: 160, slot: 'id' },
    match_state: { prop: 'match_state', label: T('DeviceRegistrationState'), align: 'left', minWidth: 140, slot: 'registration' },
    hbbs_status: { prop: 'hbbs_status', label: T('DeviceStatus'), align: 'center', width: 140, slot: 'hbbsStatus' },
    guid: { prop: 'guid', label: T('DeviceGuid'), align: 'left', minWidth: 220, showOverflowTooltip: true, slot: 'guid' },
    cpu: { prop: 'cpu', label: 'CPU', align: 'left', width: 100, showOverflowTooltip: true },
    hostname: { prop: 'hostname', label: T('Hostname'), align: 'left', width: 120 },
    memory: { prop: 'memory', label: T('Memory'), align: 'center', width: 120 },
    os: { prop: 'os', label: T('Os'), align: 'left', width: 120, showOverflowTooltip: true },
    last_hbbs_seen: { prop: 'last_hbbs_seen', label: T('DeviceHbbsSeen'), align: 'center', minWidth: 170, slot: 'lastHbbsSeen' },
    last_online_time: { prop: 'last_online_time', label: T('DeviceHttpActivity'), align: 'center', minWidth: 120, slot: 'lastOnlineTime' },
    last_sysinfo_at: { prop: 'last_sysinfo_at', label: T('DeviceInventoryUpdated'), align: 'center', minWidth: 170, slot: 'lastSysinfoAt' },
    last_online_ip: { prop: 'last_online_ip', label: T('LastOnlineIp'), align: 'left', minWidth: 120 },
    username: { prop: 'username', label: T('Username'), align: 'left', width: 120 },
    group_id: { prop: 'group_id', label: T('Group'), align: 'center', width: 120, slot: 'group' },
    uuid: { prop: 'uuid', label: T('Uuid'), align: 'left', width: 120, showOverflowTooltip: true },
    version: { prop: 'version', label: T('Version'), align: 'left', width: 80 },
    alias: { prop: 'alias', label: T('Alias'), align: 'left', width: 80 },
    created_at: { prop: 'created_at', label: T('CreatedAt'), align: 'center', width: 150 },
    updated_at: { prop: 'updated_at', label: T('UpdatedAt'), align: 'center', width: 150 },
  }

  const tableColumns = computed(() => {
    const statusCol = { label: T('Status'), align: 'left', width: 120, slot: 'status' }
    const dynamicCols = visibleColumns.value
        .filter(c => c.visible)
        .map(c => sortableColumn(columnProps[c.name] || { prop: c.name, label: c.label || c.name }, sortFields))
    return [statusCol, ...dynamicCols, { label: T('Actions'), align: 'left', width: 170, fixed: appStore.setting.isMobile ? false : 'right', slot: 'rowActions' }].map(deviceColumnWidth)
  })
  watch(() => visibleColumns.value.filter(c => c.visible).map(c => c.name).join('|'), () => {
    if (listQuery.sort_by && !visibleColumns.value.some(c => c.visible && c.name === listQuery.sort_by)) changeSort({ order: null })
  })
  const showColumnSetting = () => {
    columnDraft.value = cloneColumnSettings(visibleColumns.value)
    columnSettingVisible.value = true
  }
  const reorderColumn = async (index, direction, event) => {
    const button = event?.currentTarget
    const row = button?.closest('.column-setting-row')
    if (!moveColumn(columnDraft.value, index, direction)) return
    await nextTick()
    if (!row?.isConnected) return
    // Keep focus on the moved record, including at the first/last boundary.
    if (!button.disabled) button.focus()
    else row.querySelector('button:not(:disabled)')?.focus()
  }
  const saveColumnSetting = () => {
    try {
      visibleColumns.value = persistColumnSettings(columnDraft.value, value => localStorage.setItem('peer_visible_columns', value))
    } catch {
      ElMessage.error(T('OperationFailed'))
      return
    }
    ElMessage.success(T('OperationSuccess'))
    columnSettingVisible.value = false
  }
</script>

<style scoped lang="scss">
.column-setting-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 12px; margin-bottom: 10px; }
.column-setting-row :deep(.el-checkbox) { min-width: 0; height: auto; margin-right: 0; }
.column-setting-row :deep(.el-checkbox__label) { white-space: normal; overflow-wrap: anywhere; }
.column-setting-actions { display: flex; gap: 8px; }
.column-setting-actions :deep(.el-button + .el-button) { margin-left: 0; }
.peer-snapshot { color: var(--color-muted); font-size: 13px; margin-bottom: 12px; overflow-wrap: anywhere; }
.device-table-actions { display: flex; align-items: center; flex-wrap: wrap; min-width: 0; max-width: 100%; gap: 8px; }
.device-table-actions :deep(.el-button + .el-button) { margin-left: 0; }
.list-query .el-select {
  --el-select-width: 180px;
}

.devices-page {
  .device-filter-card,
  .device-table-card {
    border-radius: var(--radius-lg);
  }

  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}

.device-table-toolbar {
  display: flex;
  align-items: flex-start;
  flex-direction: column;
  gap: 12px;
  margin-bottom: 14px;
}

.device-table-title {
  color: var(--color-text);
  font-size: 18px;
  font-weight: 700;
}

.device-table-subtitle {
  margin-top: 4px;
  color: var(--color-muted);
  font-size: 13px;
}

.last_oline_time {
  display: flex;
  justify-content: center;
  align-items: center;
}

.device-registration {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.device-quarantine {
  overflow: hidden;
  color: var(--color-muted);
  font-size: 12px;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.device-muted { color: var(--color-muted); }

.dialog-hint {
  margin: 0 0 12px;
  color: var(--color-muted);
  font-size: 13px;
}

</style>
