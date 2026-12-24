<template>
  <div class="devices-page">
    <page-header
        class="device-table-toolbar"
        :title="T('AllDevices')"
        :subtitle="T('DeviceListHelp')"
    >
      <template #actions>
        <div class="device-table-actions">
          <el-button @click="toExport">{{ T('Export') }}</el-button>
          <el-button :icon="Setting" @click="showColumnSetting">{{ T('Columns') }}</el-button>
        </div>
      </template>
    </page-header>
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">
        <template #actions>
          <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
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
        </template>
      </filter-bar>
      <div v-if="groupListRes.error" role="alert">
        {{ T('DeviceGroup') }}: {{ T('FailedToLoad') }}
        <el-button text @click="getGroupList">{{ T('Refresh') }}</el-button>
      </div>
      <div v-if="!listRes.error" class="peer-snapshot">
        <template v-if="snapshotAt">
          <template v-if="listRes.loading && !listRes.refreshing">
            <span>{{ T('DeviceSnapshotAt', { time: '—' }) }}</span>
          </template>
          <template v-else-if="snapshotShort && snapshotFull">
            <span class="peer-snapshot__time">
              <cell-text
                  :text="T('DeviceSnapshotAt', { time: snapshotShort })"
                  :detail="T('DeviceSnapshotAt', { time: snapshotFull })"
                  always-hint
              />
            </span>
          </template>
          <template v-else>
            <span>{{ T('DeviceSnapshotAt', { time: snapshotShort || '—' }) }}</span>
          </template>
          <span v-if="snapshotStale && (!listRes.loading || listRes.refreshing)" class="peer-snapshot__stale"> · {{ T('DeviceSnapshotStale') }}</span>
        </template>
        <template v-else>{{ T('DashboardPresenceSnapshotUnavailable') }}</template>
      </div>
      <actions-toolbar :selected="multipleSelection" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button :disabled="disabled" @click="toBatchAddToAB">
            {{ T('BatchAddToAB') }}
          </el-button>
          <el-button :disabled="disabled" @click="toBatchAssign">
            {{ T('PeerBatchAssign') }}
          </el-button>
          <el-button type="danger" :disabled="disabled" @click="toBatchDelete">
            {{ T('DeleteSelected') }}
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
          selectable
          @selection-change="handleSelectionChange"
          row-key="row_id"
          :columns="tableColumns"
      >
        <template #status="{ row }">
          <peer-presence :status="presence(row)"/>
        </template>
        <template #hbbsStatus="{ row }">
          <disclosure-tooltip
              :content="deviceStatusHint(row)"
              :label="T(peerHbbsStatusKey(peerHbbsStatus(row)))"
              placement="top"
          >
            <el-tag :type="peerHbbsStatusTagType(peerHbbsStatus(row))">
              {{ T(peerHbbsStatusKey(peerHbbsStatus(row))) }}
            </el-tag>
          </disclosure-tooltip>
        </template>
        <template #id="{ row }">
          <copyable-text v-if="row.id" :text="row.id" />
          <span v-else class="data-table__cell-meta">—</span>
        </template>
        <template #registration="{ row }">
          <div class="data-table__cell-stack">
            <el-tag :type="matchStateTagType(row.match_state)">{{ matchStateLabel(row.match_state) }}</el-tag>
            <div v-if="row.quarantine_reason" class="data-table__cell-meta">
              <cell-text :text="row.quarantine_reason" />
            </div>
          </div>
        </template>
        <template #guid="{ row }">
          <copyable-text v-if="row.guid" :text="row.guid" />
          <span v-else class="data-table__cell-meta">—</span>
        </template>
        <template #lastHbbsSeen="{ row }">
          <cell-text :text="hbbsSeenLabel(row) || '—'" />
        </template>
        <template #lastOnlineTime="{ row }">
          <cell-text :text="lastSeenAbsolute(row) || '—'" />
        </template>
        <template #lastSysinfoAt="{ row }">
          <cell-text :text="inventoryLabel(row) || '—'" />
        </template>
        <template #group="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.group_id">
              <cell-text :text="peerGroupLabel(row.group_id, groupListRes.list) || '—'" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #ownerGroup="{ row }">
          <div class="data-table__cell-stack">
            <div class="data-table__cell-inline">
              <el-tag v-if="row.user_id" :type="peerAssignmentStateTagType(row.assignment_state)">
                <cell-text :text="peerOwnerLabel(row.user_id, allUsers) || '—'" />
              </el-tag>
              <span v-else class="data-table__cell-meta">—</span>
              <span v-if="row.user_id || row.assignment_state"
                    class="data-table__cell-meta peer-assignment-state">
                {{ T(peerAssignmentStateKey(row.assignment_state)) }}
              </span>
            </div>
            <div class="data-table__cell-inline">
              <el-tag v-if="row.group_id">
                <cell-text :text="peerGroupLabel(row.group_id, groupListRes.list) || '—'" />
              </el-tag>
              <span v-else class="data-table__cell-meta">—</span>
            </div>
          </div>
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
      <template #footer>
        <span class="list-footer__count">{{ listRes.error ? T('RecordCountUnknown') : T('RecordCount', { count: listRes.total }) }}</span>
        <el-pagination background
                       layout="prev, pager, next, sizes, jumper"
                       :page-sizes="[10,20,50,100]"
                       v-model:page-size="listQuery.page_size"
                       v-model:current-page="listQuery.page"
                       :total="listRes.total">
        </el-pagination>
      </template>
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
          <el-input :model-value="formData.id || '—'" readonly/>
        </el-form-item>
        <el-form-item :label="T('Uuid')" prop="uuid">
          <el-input :model-value="formData.uuid || '—'" readonly/>
        </el-form-item>
        <el-form-item :label="T('DeviceRegistrationState')">
          <el-input :model-value="matchStateLabel(formData.match_state)" readonly/>
        </el-form-item>
        <el-form-item :label="T('DeviceGuid')">
          <el-input :model-value="formData.guid || '—'" readonly/>
        </el-form-item>
        <el-form-item v-if="formData.quarantine_reason" :label="T('DeviceQuarantineReason')">
          <el-input :model-value="formData.quarantine_reason" readonly/>
        </el-form-item>
        <el-form-item :label="T('DeviceHbbsSeen')">
          <el-input :model-value="hbbsSeenLabel(formData) || '—'" readonly/>
        </el-form-item>
        <el-form-item :label="T('DeviceHttpActivity')">
          <el-input :model-value="lastSeenAbsolute(formData) || '—'" readonly/>
        </el-form-item>
        <el-form-item :label="T('DeviceInventoryUpdated')">
          <el-input :model-value="inventoryLabel(formData) || '—'" readonly/>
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
        <el-form-item :label="T('Note')" prop="note">
          <el-input v-model="formData.note" type="textarea" :rows="3" maxlength="512" show-word-limit/>
          <p class="field-help">{{ T('PeerNoteHelp') }}</p>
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
          <el-input :model-value="assignRow?.id || '#' + (assignRow?.row_id ?? '')" readonly/>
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
            <el-option v-if="assignRow && Number(assignRow.user_id) > 0 && !allUsers.some(user => user.id === assignRow?.user_id)"
                       :value="assignRow.user_id" :label="'#' + assignRow.user_id"/>
            <el-option v-for="item in allUsers" :key="item.id" :label="item.username" :value="item.id"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('PeerAssignGroup')">
          <el-select v-model="assignForm.group_id" filterable>
            <el-option :value="0" :label="T('PeerAssignClearGroup')"/>
            <el-option v-if="assignRow && Number(assignRow.group_id) > 0 && !groupListRes.list.some(group => group.id === assignRow?.group_id)"
                       :value="assignRow.group_id" :label="'#' + assignRow.group_id"/>
            <el-option v-for="item in groupListRes.list" :key="item.id" :label="item.name" :value="item.id"/>
          </el-select>
          <div v-if="groupListRes.error" role="alert">
            {{ T('FailedToLoad') }}
            <el-button text :disabled="assignSubmitting" @click="getGroupList">{{ T('Refresh') }}</el-button>
          </div>
        </el-form-item>
        <el-form-item v-if="assignCanVerifyOwner">
          <el-checkbox v-model="assignVerifyOwner">{{ T('PeerAssignVerifyOwner') }}</el-checkbox>
          <p class="field-help">{{ T('PeerAssignVerifyOwnerHint') }}</p>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="batchAssignVisible"
        :title="T('PeerBatchAssignTitle')"
        :loading="batchAssignSubmitting"
        width="640"
        :confirm-text="T('Assign')"
        @confirm="submitBatchAssign"
    >
      <el-form class="dialog-form" :disabled="batchAssignSubmitting" label-width="140px" @submit.prevent="submitBatchAssign">
        <p class="dialog-hint">{{ T('PeerBatchAssignSelected', { count: batchAssignRows.length }) }}</p>
        <el-form-item :label="T('PeerAssignUser')">
          <el-select v-model="batchAssignForm.user_id" filterable>
            <el-option :value="PEER_ASSIGN_KEEP" :label="T('PeerBatchAssignNoChange')"/>
            <el-option :value="0" :label="T('PeerAssignUnassignUser')"/>
            <el-option v-for="item in allUsers" :key="item.id" :label="item.username" :value="item.id"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('PeerAssignGroup')">
          <el-select v-model="batchAssignForm.group_id" filterable>
            <el-option :value="PEER_ASSIGN_KEEP" :label="T('PeerBatchAssignNoChange')"/>
            <el-option :value="0" :label="T('PeerAssignClearGroup')"/>
            <el-option v-for="item in groupListRes.list" :key="item.id" :label="item.name" :value="item.id"/>
          </el-select>
        </el-form-item>
        <el-alert v-if="batchAssignUnverifiedRows.length"
                  class="batch-assign-warning"
                  type="warning" :closable="false" show-icon
                  :title="T('PeerBatchAssignUnverified', { count: batchAssignUnverifiedRows.length })">
          <ul class="batch-assign-warning__list">
            <li v-for="row in batchAssignUnverifiedShown" :key="row.row_id">
              {{ row.id || '#' + row.row_id }} · {{ peerOwnerLabel(row.user_id, allUsers) || T('PeerAssignNoOwner') }}
            </li>
          </ul>
          <p v-if="batchAssignUnverifiedRows.length > batchAssignUnverifiedShown.length">
            {{ T('PeerBatchAssignMore', { count: batchAssignUnverifiedRows.length - batchAssignUnverifiedShown.length }) }}
          </p>
          <p>{{ T('PeerBatchAssignUnverifiedHint') }}</p>
          <p v-if="batchAssignOwnerlessRows.length">{{ T('PeerBatchAssignOwnerlessHint') }}</p>
        </el-alert>
        <el-form-item v-if="batchAssignVerifiableRows.length && batchAssignForm.user_id === PEER_ASSIGN_KEEP">
          <el-checkbox v-model="batchAssignVerifyOwner">{{ T('PeerBatchAssignVerifyOwner') }}</el-checkbox>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="importResultVisible"
        :title="T('PeerImportResultTitle')"
        width="800"
        :show-confirm="false"
        :cancel-text="T('Close')"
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
        <data-table
            density="compact"
            border
            :data="importResult.failures"
            :columns="importFailureColumns"
        />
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
          <el-tooltip :content="T('MoveColumnUp', { param: T(row.label) })"
                      placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
            <el-button :icon="ArrowUp" :disabled="index === 0"
                       :aria-label="T('MoveColumnUp', { param: T(row.label) })"
                       @click="reorderColumn(index, -1, $event)"/>
          </el-tooltip>
          <el-tooltip :content="T('MoveColumnDown', { param: T(row.label) })"
                      placement="top" :trigger="['hover', 'focus']" :trigger-keys="[]">
            <el-button :icon="ArrowDown" :disabled="index === columnDraft.length - 1"
                       :aria-label="T('MoveColumnDown', { param: T(row.label) })"
                       @click="reorderColumn(index, 1, $event)"/>
          </el-tooltip>
        </div>
      </div>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { computed, nextTick, onActivated, onMounted, reactive, ref, watch } from 'vue'
  import { peerAssign as assign, peerImport as importPeers, peerBatchDelete as batchRemove, peerList as list, peerRemove as remove, peerStatus as setStatus, peerUpdate as update, deviceGroupList as groupList, type PeerImportBody } from '@/api/client'
  import { ElMessage, ElMessageBox, type FormInstance } from 'element-plus'
  import { toWebClientLink } from '@/utils/webclient'
  import { T } from '@/utils/i18n'
  import { deviceColumnWidth } from '@/views/peer/deviceColumnWidth.ts'
  import { peerInstant, peerMatchStateKey } from '@/utils/peerPresence.ts'
  import { usePeerSnapshot } from '@/composables/usePeerSnapshot'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import PeerPresence from '@/components/ui/PeerPresence.vue'
  import CellText from '@/components/ui/CellText.vue'
  import DisclosureTooltip from '@/components/ui/DisclosureTooltip.vue'
  import { parseCsvRows } from '@/utils/file'
  import { downloadCsvRows } from '@/utils/exportCsv'
  import { preparePeerImport, importPeerRows, type PeerImportResult, type PeerImportSkip } from './peerCsvImport.ts'
  import {
    PEER_ASSIGN_KEEP, deleteOutcomeLine, deleteOutcomeMessageKey, peerAssignmentStateKey, peerAssignmentStateTagType,
    peerAssignPayload, peerBulkAssignPlan, peerGroupLabel, peerHbbsStatus, peerHbbsStatusKey, peerHbbsStatusTagType,
    peerIsMatched, peerOwnerLabel, peerStatusActionDisabled, summarizeAssignOutcomes, summarizeDeleteOutcomes,
    summarizeImportResults,
  } from './peerManagement.ts'
  import { loadAllUsers } from '@/global'
  import { useAppStore } from '@/store/app'
  import { connectByClient } from '@/utils/peer'
  import { normalizeDeviceId } from '@/utils/deviceConnection.ts'
  import { ArrowUp, ArrowDown, Setting, Refresh } from '@element-plus/icons-vue'
  import { addressBookBatchCreateFromPeers as batchCreateFromPeers } from '@/api/client'
  import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
  import createABForm from '@/views/peer/createABForm.vue'
  import { UploadFilled } from '@element-plus/icons-vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, type ListState, type SortEvent } from '@/utils/serverSort.ts'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import { ownerId, collectionId, directoryIssue } from '@/views/address_book/contactDirectoryScope.ts'
  import { loadDirectoryRows } from '@/utils/directoryRows.ts'
  import { cloneColumnSettings, readColumnSettings, moveColumn, persistColumnSettings, defaultPeerColumnSettings, type ColumnSetting } from './columnSettings.ts'
  import { createPeerForm, peerUpdatePayload, type PeerForm } from './peerForm.ts'

  const appStore = useAppStore()
  const display = useDisplayTime()

  interface DirectoryRow {
    id: number
    name?: string
  }

  // A device row as the API projects it. The fields the merged device
  // management reads are typed; the rest stays open for the column pipeline.
  interface PeerRow {
    row_id: number
    id?: string
    user_id?: number | null
    group_id?: number | null
    assignment_state?: number | null
    match_state?: number | null
    hbbs_status?: number | null
    hbbs_status_at?: number | null
    presence?: string
    last_online_time?: number
    last_hbbs_seen?: number
    last_sysinfo_at?: number
    [key: string]: unknown
  }

  interface BatchAssignOutcome {
    row: PeerRow
    result: string
    owner?: number
    reason?: string
  }

  //group
  const groupListRes = reactive<ListState<DirectoryRow>>({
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

  const listRes = reactive<ListState<PeerRow>>({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: "", sort_order: "",
    time_ago: null as number | null,
    presence: null as string | null,
    match_state: null as number | null,
    id: '',
    hostname: '',
    alias: '',
    group_id: null as number | null,
    username: '',
    ip: '',
  })

  const sortFields = ["id","hostname","last_online_time","created_at"]
  const { getList, presence, snapshotAt, snapshotAgeLabel, snapshotStale, lastSeenAbsolute, hbbsSeenLabel, inventoryLabel } = usePeerSnapshot(listQuery, listRes, list)
  const snapshotShort = computed(() => snapshotAt.value
    ? display.formatDateTime(snapshotAt.value, { fallback: '—' })
    : null)
  const snapshotFull = computed(() => snapshotAt.value
    ? display.formatDateTime(snapshotAt.value, { withTimeZone: true, fallback: '—' })
    : null)
  const matchStateOptions = computed(() => [0, 1, 2, 3].map(value => ({ value, label: T(peerMatchStateKey(value)) })))
  const matchStateLabel = (value: number) => T(peerMatchStateKey(value))
  const matchStateTagType = (value: number) => value === 1 ? 'success' : value === 2 ? 'danger' : value === 3 ? 'warning' : 'info'
  const deviceStatusHint = (row: PeerRow) => {
    if (peerHbbsStatus(row) === 'unknown') return T('PeerStatusUnknownHint')
    const time = peerInstant(row.hbbs_status_at, {
      locale: display.locale.value, timeZone: display.timeZone.value, withTimeZone: true,
    })
    if (time) return T('PeerStatusConfirmedAt', { time })
    return T('PeerStatusConfirmedUnavailable', { reason: T('DashboardUnknown') })
  }
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, "")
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
  const changeStatus = async (row: PeerRow, status: number) => {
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
  const deletePeer = async (row: PeerRow) => {
    const cf = await ElMessageBox.confirm(
      T('PeerDeleteConfirm', { id: row.id || '#' + row.row_id }),
      {
        confirmButtonText: T('Confirm'),
        cancelButtonText: T('Cancel'),
        type: 'warning',
      },
    ).catch(_ => false)
    if (!cf) return false
    const res = await remove({ row_id: row.row_id }).catch(() => null)
    if (!res) return false
    const outcome = res.data && typeof res.data === 'object' ? res.data as Record<string, unknown> : {}
    ElMessage[outcome.result === 'deleted' ? 'success' : 'warning'](T(deleteOutcomeMessageKey(outcome)))
    getList()
    return true
  }
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const formVisible = ref(false)
  const form = ref<FormInstance>()
  const submitting = ref(false)
  const formData = reactive<PeerForm>(createPeerForm())
  const noteOriginal = ref('')

  const toEdit = (row: PeerRow) => {
    Object.assign(formData, createPeerForm(row))
    noteOriginal.value = formData.note
    formVisible.value = true
  }
  const submit = async () => {
    if (submitting.value) return
    submitting.value = true
    try {
      if (!await form.value?.validate().catch(() => false)) return
      // Identity fields stay in the payload unchanged: the update endpoint
      // writes id/uuid unconditionally, so omitting them would clear them.
      // Note is sent only when changed: omitted keeps, empty clears.
      const res = await update(peerUpdatePayload(formData, noteOriginal.value)).catch(() => null)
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

  const filterFields = computed(() => [
    { key: 'id', label: T('Id'), component: 'el-input' },
    { key: 'hostname', label: T('Hostname'), component: 'el-input' },
    { key: 'alias', label: T('Alias'), component: 'el-input' },
    {
      key: 'group_id',
      label: T('DeviceGroup'),
      component: 'el-select',
      props: {
        filterable: true,
        valueOnClear: null,
        loading: groupListRes.loading,
      },
      get options() {
        const options = [{ value: 0, label: T('UngroupedDevices') }]
        const groupId = listQuery.group_id
        if (groupId !== null && groupId > 0 && !groupListRes.list.some(group => group.id === groupId)) {
          options.push({ value: groupId, label: '#' + groupId })
        }
        for (const group of groupListRes.list) {
          options.push({ value: group.id, label: group.name! })
        }
        return options
      },
    },
    {
      key: 'presence',
      label: T('Status'),
      component: 'el-select',
      props: { valueOnClear: null },
      options: [
        { value: 'online', label: T('DeviceOnline') },
        { value: 'offline', label: T('DeviceOffline') },
        { value: 'unknown', label: T('DashboardUnknown') },
      ],
    },
    {
      key: 'match_state',
      label: T('DeviceRegistrationState'),
      component: 'el-select',
      props: { valueOnClear: null },
      options: [0, 1, 2, 3].map(value => ({ value, label: T(peerMatchStateKey(value)) })),
    },
    { key: 'username', label: T('Username'), component: 'el-input' },
    {
      key: 'time_ago',
      label: T('DeviceLastOnline'),
      component: 'el-select',
      advanced: true,
      options: timeFilters.value.map(item => ({
        value: item.value,
        label: item.text,
        disabled: item.value === 0,
      })),
    },
    { key: 'ip', label: T('Ip'), component: 'el-input', advanced: true },
  ])

  const toExport = async () => {
    // Paginated export: iterate through pages until the server returns a short
    // page (or none). Previously this asked for page_size=1000000 in a single
    // call which could DoS the API on large deployments and never finished if
    // the dataset exceeded the limit. The MAX_ROWS cap keeps the browser
    // responsive if pagination is misbehaving server-side.
    const PAGE_SIZE = 1000
    const MAX_ROWS = 100000
    // The list serializer drops null filters, which the generated query type
    // omits.
    const q = {
      ...listQuery,
      page_size: PAGE_SIZE,
      page: 1,
      time_ago: listQuery.time_ago ?? undefined,
      presence: listQuery.presence ?? undefined,
      match_state: listQuery.match_state ?? undefined,
      group_id: listQuery.group_id ?? undefined,
    }
    const all = []
    let truncated = false
    let pageFailed = false
    while (all.length < MAX_ROWS) {
      const res = await list(q).catch(_ => null)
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
        const { user_id: _userId, user: _user, ...rest } = item
        // Overwriting an existing key keeps its position, so the CSV column
        // order is unchanged from the mutating version.
        return {
          ...rest,
          last_online_time: item.last_online_time
            ? display.formatDateTime(item.last_online_time, { withTimeZone: true, fallback: '-' })
            : '-',
        }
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
    rows: [] as PeerImportResult[], failures: [] as PeerImportResult[], skipped: [] as PeerImportSkip[],
  })
  const parseCsv = async (file: File) => {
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
      const { results, requestFailed } = await importPeerRows(prepared.valid, payload => importPeers(payload as PeerImportBody))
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
  const clickRow = ref<Record<string, unknown>>({})
  const toAddressBook = (row: Record<string, unknown>) => {
    clickRow.value = row
    ABFormVisible.value = true
  }

  const multipleSelection = ref<PeerRow[]>([])
  const handleSelectionChange = (val: Record<string, unknown>[]) => {
    multipleSelection.value = val as PeerRow[]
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
    const res = await batchRemove({ row_ids: rows.map(row => row.row_id) }).catch(() => null)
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
  const assignRow = ref<PeerRow | null>(null)
  const assignForm = reactive({ user_id: 0, group_id: 0 })
  const assignVerifyOwner = ref(false)
  const assignCanVerifyOwner = computed(() =>
    assignRow.value?.assignment_state === 1 && Number(assignRow.value?.user_id) > 0)
  const toAssign = (row: PeerRow) => {
    assignRow.value = row
    assignForm.user_id = Number(row.user_id) || 0
    assignForm.group_id = Number(row.group_id) || 0
    // Verifying is an explicit, opted-in action: a save that changes only the
    // group must not verify or clear the owner as a side effect.
    assignVerifyOwner.value = false
    assignVisible.value = true
  }
  const submitAssign = async () => {
    if (assignSubmitting.value || !assignRow.value) return
    const payload = peerAssignPayload(assignRow.value, assignForm.user_id, assignForm.group_id, assignVerifyOwner.value)
    if (Object.keys(payload).length === 1) {
      ElMessage.info(T('PeerAssignNoChanges'))
      return
    }
    assignSubmitting.value = true
    try {
      const res = await assign(payload).catch(() => null)
      if (!res) return
      assignVisible.value = false
      getList()
      // The API returns the stored post-state. An unverified owner is not a
      // permission, so report the remaining block instead of success.
      if (res.data?.assignment_state === 1) {
        ElMessage.warning(T('PeerAssignStillUnverified'))
      } else {
        ElMessage.success(T('OperationSuccess'))
      }
    } finally {
      assignSubmitting.value = false
    }
  }

  // Batch assignment: the selection is snapshotted so the dialog keeps
  // operating on the rows the operator saw when opening it. Each row goes
  // through the same audited assignment endpoint as the single dialog.
  const BATCH_ASSIGN_LIST_LIMIT = 8
  const BATCH_ASSIGN_OUTCOME_LIMIT = 20
  const batchAssignVisible = ref(false)
  const batchAssignSubmitting = ref(false)
  const batchAssignRows = ref<PeerRow[]>([])
  const batchAssignForm = reactive({ user_id: PEER_ASSIGN_KEEP, group_id: PEER_ASSIGN_KEEP })
  const batchAssignVerifyOwner = ref(false)
  const batchAssignUnverifiedRows = computed(() =>
    batchAssignRows.value.filter(row => row.assignment_state === 1))
  // Only a row that already has an owner can be verified by naming that owner;
  // a row without one needs an owner selected first.
  const batchAssignVerifiableRows = computed(() =>
    batchAssignUnverifiedRows.value.filter(row => Number(row.user_id) > 0))
  const batchAssignOwnerlessRows = computed(() =>
    batchAssignUnverifiedRows.value.filter(row => !Number(row.user_id)))
  const batchAssignUnverifiedShown = computed(() =>
    batchAssignUnverifiedRows.value.slice(0, BATCH_ASSIGN_LIST_LIMIT))
  const toBatchAssign = () => {
    if (!multipleSelection.value.length) {
      ElMessage.warning(T('PleaseSelectData'))
      return
    }
    batchAssignRows.value = [...multipleSelection.value]
    batchAssignForm.user_id = PEER_ASSIGN_KEEP
    batchAssignForm.group_id = PEER_ASSIGN_KEEP
    batchAssignVerifyOwner.value = false
    batchAssignVisible.value = true
  }
  const batchAssignOutcomeLines = (outcomes: BatchAssignOutcome[]) => {
    // Failures and blocked rows first so a bounded list never hides the rows
    // that need action.
    const ordered = [
      ...outcomes.filter(item => item.result === 'failed'),
      ...outcomes.filter(item => item.result === 'unverified'),
      ...outcomes.filter(item => item.result !== 'failed' && item.result !== 'unverified'),
    ]
    const shown = ordered.slice(0, BATCH_ASSIGN_OUTCOME_LIMIT)
    const lines = shown.map(outcome => {
      const id = outcome.row.id || `#${outcome.row.row_id}`
      if (outcome.result === 'assigned') return `${id}: ${T('PeerBatchAssignResultAssigned')}`
      if (outcome.result === 'cleared') return `${id}: ${T('PeerBatchAssignResultCleared')}`
      if (outcome.result === 'unchanged') return `${id}: ${T('PeerBatchAssignResultUnchanged')}`
      if (outcome.result === 'unverified') {
        return `${id}: ${T(outcome.owner ? 'PeerBatchAssignResultUnverified' : 'PeerBatchAssignResultUnverifiedNoOwner')}`
      }
      return `${id}: ${T('PeerBatchAssignResultFailed', { reason: outcome.reason })}`
    })
    if (ordered.length > shown.length) {
      lines.push(T('PeerBatchAssignMore', { count: ordered.length - shown.length }))
    }
    return lines
  }
  const reportBatchAssignOutcomes = (outcomes: BatchAssignOutcome[]) => {
    const { assigned, cleared, unverified, unchanged, failed } = summarizeAssignOutcomes(outcomes)
    if (!failed && !unverified) {
      if (assigned && cleared) ElMessage.success(T('PeerBatchAssignDoneMixed', { assigned, cleared }))
      else if (assigned) ElMessage.success(T('PeerBatchAssignDone', { count: assigned }))
      else if (cleared) ElMessage.success(T('PeerBatchAssignCleared', { count: cleared }))
      else ElMessage.info(T('PeerAssignNoChanges'))
      return
    }
    const lines = [T('PeerBatchAssignSummary', { assigned, cleared, unverified, unchanged, failed })]
    if (failed) lines.push(T('PeerBatchAssignPartial'))
    if (unverified) lines.push(T('PeerBatchAssignUnverifiedNext'))
    lines.push(...batchAssignOutcomeLines(outcomes))
    ElMessageBox.alert(lines.join('\n'), T('PeerBatchAssignResult'), {
      type: assigned || cleared || unverified ? 'warning' : 'error',
      confirmButtonText: T('Confirm'),
    }).catch(() => {})
  }
  const submitBatchAssign = async () => {
    if (batchAssignSubmitting.value || !batchAssignRows.value.length) return
    const plan = peerBulkAssignPlan(batchAssignRows.value, {
      userId: batchAssignForm.user_id,
      groupId: batchAssignForm.group_id,
      verifyOwner: batchAssignVerifyOwner.value,
    })
    if (plan.every(item => item.unchanged)) {
      ElMessage.info(T('PeerAssignNoChanges'))
      return
    }
    batchAssignSubmitting.value = true
    try {
      const outcomes: BatchAssignOutcome[] = []
      for (const item of plan) {
        if (item.unchanged) {
          outcomes.push({ row: item.row, result: 'unchanged' })
          continue
        }
        const res = await assign(item.payload).catch((error: unknown) => ({
          message: error instanceof Error ? error.message : String(error),
        }))
        if ('code' in res && res.code === 0) {
          // The stored post-state decides the outcome: a successful request
          // that leaves the owner unverified is not an assignment success, and
          // an explicit 0 is a clear, not an assignment.
          if (res.data?.assignment_state === 1) {
            outcomes.push({ row: item.row, result: 'unverified', owner: Number(res.data?.user_id) || 0 })
          } else if (item.payload.user_id === 0) {
            outcomes.push({ row: item.row, result: 'cleared' })
          } else {
            outcomes.push({ row: item.row, result: 'assigned' })
          }
        } else {
          // Bounded server/transport message; the row identity stays visible.
          const reason = String(res?.message || '').trim().slice(0, 160) || T('DashboardUnknown')
          outcomes.push({ row: item.row, result: 'failed', reason })
        }
      }
      batchAssignVisible.value = false
      multipleSelection.value = []
      getList()
      reportBatchAssignOutcomes(outcomes)
    } finally {
      batchAssignSubmitting.value = false
    }
  }

  const {
    listRes: collectionListResForBatchCreateAB,
    listQuery: collectionListQueryForBatchCreateAB,
    getList: getCollectionListForBatchCreateAB,
  } = useCollectionRepositories('admin')
  collectionListQueryForBatchCreateAB.page_size = 9999
  const batchABForm = ref<FormInstance>()
  const batchABSubmitting = ref(false)
  const batchABFormVisible = ref(false)
  interface BatchABFormData {
    collection_id: number | null
    tags: string[]
    peer_ids: number[]
    user_id: number | null
  }
  const batchABFormData = ref<BatchABFormData>({ collection_id: null, tags: [], peer_ids: [], user_id: null })
  const changeUserForBatchCreateAB = (val: number | null) => {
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
      const res = await batchCreateFromPeers({ user_id: owner, collection_id: collection, peer_ids: [...peer_ids], tags: [] }).catch(() => null)
      if (res?.code === 0) {
        const { created, skipped, failed } = (res.data || {}) as { created?: number; skipped?: number; failed?: number }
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
  // Device-management projections on top of the shared defaults: available
  // in column settings, hidden by default so the standard budget is unchanged.
  const deviceManagementColumns: ColumnSetting[] = [
    { name: 'match_state', visible: false, label: 'DeviceRegistrationState' },
    { name: 'hbbs_status', visible: false, label: 'DeviceStatus' },
    { name: 'guid', visible: false, label: 'DeviceGuid' },
    { name: 'last_hbbs_seen', visible: false, label: 'DeviceHbbsSeen' },
    { name: 'last_sysinfo_at', visible: false, label: 'DeviceInventoryUpdated' },
    { name: 'note', visible: false, label: 'Note' },
  ]
  const allColumns = ref<ColumnSetting[]>(cloneColumnSettings([...defaultPeerColumnSettings, ...deviceManagementColumns]))
  const visibleColumns = ref<ColumnSetting[]>(readColumnSettings(() => localStorage.getItem('peer_visible_columns'), allColumns.value))
  const columnDraft = ref<ColumnSetting[]>([])

  const columnProps: Record<string, { prop: string; label?: string; type?: string; slot?: string }> = {
    id: { prop: 'id', label: 'ID', type: 'text', slot: 'id' },
    cpu: { prop: 'cpu', label: 'CPU', type: 'text' },
    hostname: { prop: 'hostname', label: T('Hostname'), type: 'text' },
    memory: { prop: 'memory', label: T('Memory'), type: 'size' },
    os: { prop: 'os', label: T('Os'), type: 'text' },
    last_online_time: { prop: 'last_online_time', label: T('LastOnlineTime'), type: 'date', slot: 'lastOnlineTime' },
    last_online_ip: { prop: 'last_online_ip', label: T('LastOnlineIp'), type: 'text' },
    username: { prop: 'username', label: T('Username'), type: 'text' },
    group_id: { prop: 'group_id', label: T('Group'), type: 'tag', slot: 'group' },
    owner_group: { prop: 'owner_group', label: T('OwnerGroup'), type: 'tag', slot: 'ownerGroup' },
    uuid: { prop: 'uuid', label: T('Uuid'), type: 'text' },
    version: { prop: 'version', label: T('Version'), type: 'text' },
    alias: { prop: 'alias', label: T('Alias'), type: 'text' },
    created_at: { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
    updated_at: { prop: 'updated_at', label: T('UpdatedAt'), type: 'date' },
    // Device-management projections; geometry comes from the shared contract.
    match_state: { prop: 'match_state', label: T('DeviceRegistrationState'), type: 'tag', slot: 'registration' },
    hbbs_status: { prop: 'hbbs_status', label: T('DeviceStatus'), type: 'status', slot: 'hbbsStatus' },
    guid: { prop: 'guid', label: T('DeviceGuid'), type: 'text', slot: 'guid' },
    last_hbbs_seen: { prop: 'last_hbbs_seen', label: T('DeviceHbbsSeen'), type: 'date', slot: 'lastHbbsSeen' },
    last_sysinfo_at: { prop: 'last_sysinfo_at', label: T('DeviceInventoryUpdated'), type: 'date', slot: 'lastSysinfoAt' },
    note: { prop: 'note', label: T('Note'), type: 'text' },
  }

  const tableColumns = computed(() => {
    const statusCol = { label: T('Status'), type: 'status', slot: 'status' }
    const dynamicCols = visibleColumns.value
        .filter(c => c.visible)
        .map(c => sortableColumn(columnProps[c.name] || { prop: c.name, label: c.label || c.name }, sortFields))
    return [statusCol, ...dynamicCols, { label: T('Actions'), type: 'actions', slot: 'rowActions' }].map(deviceColumnWidth)
  })
  const importFailureColumns = computed(() => [
    { prop: 'index', label: T('Index'), width: 80, preserveWidth: true },
    { prop: 'id', label: 'ID', minWidth: 140 },
    { prop: 'result', label: T('Result'), width: 110, preserveWidth: true },
    { prop: 'reason', label: T('Reason'), minWidth: 160 },
  ])
  watch(() => visibleColumns.value.filter(c => c.visible).map(c => c.name).join('|'), () => {
    if (listQuery.sort_by && !visibleColumns.value.some(c => c.visible && c.name === listQuery.sort_by)) changeSort({ order: null })
  })
  const showColumnSetting = () => {
    columnDraft.value = cloneColumnSettings(visibleColumns.value)
    columnSettingVisible.value = true
  }
  interface ColumnRow extends HTMLElement {
    querySelector(selectors: 'button:not(:disabled)'): HTMLButtonElement | null
  }
  const reorderColumn = async (index: number, direction: number, event?: MouseEvent) => {
    const button = event?.currentTarget instanceof HTMLButtonElement ? event.currentTarget : null
    const row = button?.closest<ColumnRow>('.column-setting-row')
    if (!moveColumn(columnDraft.value, index, direction)) return
    await nextTick()
    if (!row?.isConnected) return
    // A row can only exist when its trigger button did.
    if (!button) return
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
.column-setting-row { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: var(--space-3); margin-bottom: var(--space-2); }
.column-setting-row :deep(.el-checkbox) { min-width: 0; height: auto; margin-right: 0; }
.column-setting-row :deep(.el-checkbox__label) { white-space: normal; overflow-wrap: anywhere; }
.column-setting-actions { display: flex; gap: var(--space-2); }
.column-setting-actions :deep(.el-button + .el-button) { margin-left: 0; }
.peer-snapshot {
  min-width: 0;
  margin-bottom: var(--space-3);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  overflow-wrap: anywhere;
}
.peer-snapshot__time { display: inline-block; min-width: 0; max-width: 100%; vertical-align: bottom; }
.peer-snapshot__stale { margin-left: var(--space-1); }
.peer-assignment-state { flex: 0 0 auto; }
.device-table-actions { display: flex; align-items: center; flex-wrap: wrap; min-width: 0; max-width: 100%; gap: var(--space-2); }
.device-table-actions :deep(.el-button + .el-button) { margin-left: 0; }

.device-table-toolbar {
  display: flex;
  align-items: flex-start;
  flex-direction: column;
  gap: var(--space-3);
  margin-bottom: var(--space-3);
}

.dialog-hint {
  margin: 0 0 var(--space-3);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
}

.batch-assign-warning { margin-bottom: var(--space-4); }
.batch-assign-warning__list { margin: var(--space-2) 0; padding-left: var(--space-6); }
.batch-assign-warning p { margin: var(--space-1) 0 0; }

.field-help {
  margin: var(--space-1) 0 0;
  width: 100%;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
}

</style>
