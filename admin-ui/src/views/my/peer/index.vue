<template>
  <div class="workspace-page">
    <page-header
        :title="T('MyDevices')"
        :subtitle="T('MyDevicesHelp')"
    >
      <template #actions>
        <el-button @click="toExport">{{ T('Export') }}</el-button>
      </template>
    </page-header>
    <page-section class="list-query" :title="T('Filters')">
      <el-form inline label-width="150px">
        <el-form-item label="ID">
          <el-input v-model="listQuery.id" clearable/>
        </el-form-item>
        <el-form-item :label="T('Hostname')">
          <el-input v-model="listQuery.hostname" clearable/>
        </el-form-item>
        <el-form-item :label="T('Status')" label-width="auto">
          <el-select v-model="listQuery.presence" clearable :value-on-clear="null">
            <el-option value="online" :label="T('DeviceOnline')"/>
            <el-option value="offline" :label="T('DeviceOffline')"/>
            <el-option value="unknown" :label="T('DashboardUnknown')"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('LastOnlineTime')">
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
        <el-form-item>
          <el-button type="primary" @click="handlerQuery">{{ T('Filter') }}</el-button>
          <el-button :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" :title="T('MyDevices')" :subtitle="T('RecordCount', { count: listRes.total })">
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
          <el-button type="danger" :disabled="disabled" @click="toBatchRevoke">
            {{ T('RevokeSelectedSessions') }} ({{ selected.length }})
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
          size="small"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          :columns="[
            { prop: 'id', label: 'ID', align: 'left', width: 150, slot: 'id' },
            { label: T('Status'), align: 'left', minWidth: 140, slot: 'status' },
            { prop: 'cpu', label: 'CPU', align: 'left', width: 100, showOverflowTooltip: true },
            { prop: 'hostname', label: T('Hostname'), align: 'left', width: 120 },
            { prop: 'memory', label: T('Memory'), align: 'center', width: 120 },
            { prop: 'os', label: T('Os'), align: 'left', width: 120, showOverflowTooltip: true },
            { prop: 'last_online_time', label: T('LastOnlineTime'), align: 'center', minWidth: 120, slot: 'lastOnlineTime' },
            { prop: 'last_online_ip', label: T('LastOnlineIp'), align: 'left', minWidth: 120 },
            { prop: 'username', label: T('Username'), align: 'left', width: 120 },
            { prop: 'uuid', label: T('Uuid'), align: 'left', width: 120, showOverflowTooltip: true },
            { prop: 'version', label: T('Version'), align: 'left', width: 80 },
            { prop: 'alias', label: T('Alias'), align: 'left', width: 80 },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center', width: 150 },
            { prop: 'updated_at', label: T('UpdatedAt'), align: 'center', width: 150 },
            { label: T('Actions'), align: 'left', width: 170, fixed: appStore.setting.isMobile ? false : 'right', slot: 'rowActions' }
          ].map(column => sortableColumn(deviceColumnWidth(column), sortFields))"
      >
        <template #status="{ row }">
          <peer-presence :status="presence(row)"/>
        </template>
        <template #id="{ row }">
          <copyable-text :text="row.id" />
        </template>
        <template #lastOnlineTime="{ row }">
          <div class="last_oline_time">
            <span :title="lastSeenAbsolute(row) || undefined">{{ lastSeenLabel(row) || '—' }}</span>
          </div>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'connectByClient', label: T('RowConnect'), run: () => connectByClient(row.id) },
            { id: 'toWebClientLink', label: T('RowWebClient'), run: () => toWebClientLink(row), visible: Number(appStore.setting.appConfig.web_client) === 1 },
            { id: 'toAddressBook', label: T('AddToAddressBook'), run: () => toAddressBook(row) },
            { id: 'toView', label: T('View'), run: () => toView(row) },
            { id: 'revoke', label: T('RevokeSessions'), run: () => revoke(row), danger: true }
          ]" />
        </template>
      </data-table>
    </page-section>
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
        :title="T('Information')"
        width="800"
        :show-confirm="false"
    >
      <el-form class="dialog-form" ref="form" :model="formData" label-width="120px">
        <el-form-item label="ID" prop="id">
          <el-input v-model="formData.id" disabled></el-input>
        </el-form-item>
        <el-form-item :label="T('Username')" prop="username">
          <el-input v-model="formData.username" disabled></el-input>
        </el-form-item>
        <el-form-item :label="T('Hostname')" prop="hostname">
          <el-input v-model="formData.hostname" disabled></el-input>
        </el-form-item>
        <el-form-item label="CPU" prop="cpu">
          <el-input v-model="formData.cpu" disabled></el-input>
        </el-form-item>
        <el-form-item :label="T('Memory')" prop="memory">
          <el-input v-model="formData.memory" disabled></el-input>
        </el-form-item>
        <el-form-item :label="T('Os')" prop="os">
          <el-input v-model="formData.os" disabled></el-input>
        </el-form-item>
        <el-form-item :label="T('Uuid')" prop="uuid">
          <el-input v-model="formData.uuid" disabled></el-input>
        </el-form-item>
        <el-form-item :label="T('Version')" prop="version">
          <el-input v-model="formData.version" disabled></el-input>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="ABFormVisible"
        :loading="ABSubmitting"
        :title="T('Create')"
        width="800"
        @confirm="ABSubmit"
    >
      <el-form class="dialog-form" ref="form" :model="ABFormData" label-width="120px" :disabled="ABSubmitting" @submit.prevent="ABSubmit">
        <el-form-item :label="T('Name')" required prop="collection_id">
          <el-select v-model="ABFormData.collection_id" filterable clearable :value-on-clear="null"
                     :loading="collectionListResForUpdate.loading" :disabled="collectionListResForUpdate.loading || collectionListResForUpdate.error"
                     @change="changeCollectionForUpdate">
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-for="c in collectionListResForUpdate.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
          <directory-feedback :state="collectionListResForUpdate" @retry="getCollectionListForUpdate"/>
        </el-form-item>
        <el-form-item label="ID" prop="id" required>
          <el-input v-model="ABFormData.id"></el-input>
        </el-form-item>
        <el-form-item :label="T('Username')" prop="username">
          <el-input v-model="ABFormData.username"></el-input>
        </el-form-item>
        <el-form-item :label="T('Alias')" prop="alias">
          <el-input v-model="ABFormData.alias"></el-input>
        </el-form-item>
        <el-form-item :label="T('Hostname')" prop="hostname">
          <el-input v-model="ABFormData.hostname"></el-input>
        </el-form-item>
        <el-form-item :label="T('Platform')" prop="platform">
          <el-select v-model="ABFormData.platform">
            <el-option
                v-for="item in ABPlatformList"
                :key="item.value"
                :label="item.label"
                :value="item.value"
            ></el-option>
          </el-select>
        </el-form-item>

        <el-form-item :label="T('Tags')" prop="tags">
          <el-select v-model="ABFormData.tags" filterable multiple :loading="tagListRes.loading"
                     :disabled="tagListRes.loading || tagListRes.error || ABFormData.collection_id == null">
            <el-option
                v-for="item in tagListRes.list"
                :key="item.name"
                :label="item.name"
                :value="item.name"
            ></el-option>
          </el-select>
          <directory-feedback :state="tagListRes" @retry="getTagList"/>
        </el-form-item>
      </el-form>
    </app-dialog>

    <app-dialog
        v-model="batchABFormVisible"
        :title="T('Create')"
        width="800"
        @confirm="submitBatchAddToAB"
    >
      <el-form class="dialog-form" ref="form" :model="batchABFormData" label-width="120px">
        <el-form-item :label="T('Name')" required prop="collection_id">
          <el-select v-model="batchABFormData.collection_id" filterable clearable :value-on-clear="null"
                     :loading="collectionListResForUpdate.loading" :disabled="collectionListResForUpdate.loading || collectionListResForUpdate.error"
                     @change="changeCollectionForBatchCreateAB">
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-for="c in collectionListResForUpdate.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
          <directory-feedback :state="collectionListResForUpdate" @retry="getCollectionListForUpdate"/>
        </el-form-item>
        <el-form-item :label="T('Tags')" prop="tags">
          <el-select v-model="batchABFormData.tags" filterable multiple :loading="tagListRes.loading"
                     :disabled="tagListRes.loading || tagListRes.error || batchABFormData.collection_id == null">
            <el-option
                v-for="item in tagListRes.list"
                :key="item.name"
                :label="item.name"
                :value="item.name"
            ></el-option>
          </el-select>
          <directory-feedback :state="tagListRes" @retry="getTagList"/>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup>
  import { computed, onActivated, onMounted, reactive, ref, watch } from 'vue'
  import { list, remove, batchRemove } from '@/api/my/peer'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { toWebClientLink } from '@/utils/webclient'
  import { T } from '@/utils/i18n'
  import { deviceColumnWidth } from '@/views/peer/deviceColumnWidth.mjs'
  import { usePeerSnapshot } from '@/composables/usePeerSnapshot'
  import PeerPresence from '@/components/ui/PeerPresence.vue'
  import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
  import { useBatchRemove } from '@/composables/useBatchRemove'
  import { useRepositories as useABRepositories } from '@/views/address_book/index'
  import { useAppStore } from '@/store/app'
  import { connectByClient } from '@/utils/peer'
  import { normalizeDeviceId } from '@/utils/deviceConnection.mjs'
  import { batchCreateFromPeers } from '@/api/my/address_book'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import { collectionId, directoryIssue } from '@/views/address_book/contactDirectoryScope.mjs'

  const appStore = useAppStore()
  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: "", sort_order: "",
    time_ago: null,
    presence: null,
    id: '',
    hostname: '',
  })

  const sortFields = ["id","hostname","last_online_time","created_at"]
  const { getList, presence, snapshotLabel, snapshotStale, lastSeenLabel, lastSeenAbsolute } = usePeerSnapshot(listQuery, listRes, list)
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, "")
  const handlerQuery = () => {
    listQuery.id = normalizeDeviceId(listQuery.id)
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  /*const del = async (row) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await remove({ row_id: row.row_id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }*/
  const revoke = async (row) => {
    const cf = await ElMessageBox.confirm(T('RevokeDeviceSessionsConfirm'), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await remove({ row_id: row.row_id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const formVisible = ref(false)
  const formData = reactive({
    row_id: 0,
    cpu: '',
    hostname: '',
    id: '',
    memory: '',
    os: '',
    username: '',
    uuid: '',
    version: '',
  })

  const toView = (row) => {
    formVisible.value = true
    //将row中的数据赋值给formData
    Object.keys(formData).forEach(key => {
      formData[key] = row[key]
    })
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
    const q = { ...listQuery }
    q.page_size = 10000
    q.page = 1
    const res = await list(q).catch(_ => false)
    const rows = csvResponseRows(res)
    if (rows !== null) {
      const data = rows.map(item => {
        item.last_online_time = item.last_online_time ? new Date(item.last_online_time * 1000).toLocaleString() : '-'
        delete item.user_id
        delete item.user
        return item
      })
      downloadCsvRows(data, 'peers.csv', res.data.total)
    }
  }

  const {
    platformList: ABPlatformList,
    formVisible: ABFormVisible,
    formData: ABFormData,
    submitting: ABSubmitting,
    collectionListResForUpdate,
    getCollectionListForUpdate,
    tagListRes,
    getTagList,
    changeCollectionForUpdate,
    submit: ABSubmit,
    fromPeer,
  } = useABRepositories('my')
  const toAddressBook = (peer) => {
    fromPeer(peer)
    ABFormVisible.value = true
  }

  const multipleSelection = ref([])
  const handleSelectionChange = (val) => {
    multipleSelection.value = val
  }
  /*const toBatchDelete = async () => {
    if (!multipleSelection.value.length) {
      ElMessage.warning(T('PleaseSelectData'))
      return false
    }
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('BatchDelete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await batchRemove({ row_ids: multipleSelection.value.map(i => i.row_id) }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }*/
  const { confirmAndRemove: batchRevokePeers } = useBatchRemove({
    batchApi: batchRemove,
    buildPayload: (rows) => ({ row_ids: rows.map(i => i.row_id) }),
    getList,
    message: () => T('RevokeDeviceSessionsBatchConfirm'),
    selectionRef: multipleSelection,
  })
  const toBatchRevoke = () => batchRevokePeers(multipleSelection.value)

  const batchABFormVisible = ref(false)
  const toBatchAddToAB = () => {
    batchABFormData.value = { collection_id: 0, tags: [], peer_ids: [] }
    getCollectionListForUpdate()
    changeCollectionForUpdate(0)
    batchABFormVisible.value = true
  }
  const batchABFormData = ref({
    collection_id: 0,
    tags: [],
    peer_ids: [],
  })
  const changeCollectionForBatchCreateAB = (val) => {
    batchABFormData.value.tags = []
    changeCollectionForUpdate(val)
  }
  const submitBatchAddToAB = async () => {
    if (multipleSelection.value.length === 0) {
      ElMessage.warning(T('PleaseSelectData'))
      return false
    }
    batchABFormData.value.peer_ids = multipleSelection.value.map(i => i.row_id)
    if (!batchABFormData.value.peer_ids.length) {
      ElMessage.warning(T('PleaseSelectData'))
      return false
    }

    const issue = directoryIssue(collectionListResForUpdate, tagListRes)
    if (issue) {
      ElMessage.warning(T(issue))
      return false
    }
    if (collectionId(batchABFormData.value.collection_id) === null) {
      ElMessage.warning(T('ParamRequired', { param: T('AddressBook') }))
      return false
    }
    const res = await batchCreateFromPeers(batchABFormData.value).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      batchABFormVisible.value = false
    }
  }

</script>

<style scoped lang="scss">
.peer-snapshot { color: var(--color-muted); font-size: 13px; margin-bottom: 12px; overflow-wrap: anywhere; }
.list-query .el-select {
  --el-select-width: 180px;
}

.workspace-page {
  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}

.last_oline_time {
  display: flex;
  justify-content: center;
  align-items: center;
}

</style>
