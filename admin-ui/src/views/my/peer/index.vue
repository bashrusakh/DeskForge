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
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">
        <template #actions>
          <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
        </template>
      </filter-bar>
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
          <el-button type="danger" :disabled="disabled" @click="toBatchRevoke">
            {{ T('RevokeSelectedSessions') }}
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
          table-id="devices.personal"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          :columns="[
            { label: T('Status'), type: 'status', slot: 'status' },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' },
            { prop: 'id', label: T('Id'), type: 'text', slot: 'id' },
            { prop: 'hostname', label: T('Hostname'), type: 'text' },
            { prop: 'alias', label: T('Alias'), type: 'text' },
            { prop: 'username', label: T('Username'), type: 'text' },
            { prop: 'os', label: T('Os'), type: 'text' },
            { prop: 'last_online_time', label: T('LastOnlineTime'), type: 'date', slot: 'lastOnlineTime' },
            { prop: 'last_online_ip', label: T('LastOnlineIp'), type: 'text' },
            { prop: 'version', label: T('Version'), type: 'text' },
            { prop: 'cpu', label: T('Cpu'), type: 'text' },
            { prop: 'memory', label: T('Memory'), type: 'size' },
            { prop: 'uuid', label: T('Uuid'), type: 'text' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'updated_at', label: T('UpdatedAt'), type: 'date' }
          ].map(column => sortableColumn(deviceColumnWidth(column), sortFields))"
      >
        <template #status="{ row }">
          <peer-presence :status="presence(row)"/>
        </template>
        <template #id="{ row }">
          <copyable-text :text="row.id" />
        </template>
        <template #lastOnlineTime="{ row }">
          <cell-text :text="lastSeenAbsolute(row) || '—'" />
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'connectByClient', label: T('RowConnect'), context: String(row.alias || row.hostname || row.id || '#' + row.row_id), icon: Connection, run: () => connectByClient(row.id) },
            { id: 'toWebClientLink', label: T('RowWebClient'), run: () => toWebClientLink(row), visible: Number(appStore.setting.appConfig.web_client) === 1 },
            { id: 'toAddressBook', label: T('AddToAddressBook'), run: () => toAddressBook(row) },
            { id: 'toView', label: T('View'), run: () => toView(row) },
            { id: 'revoke', label: T('RevokeSessions'), run: () => revoke(row), danger: true }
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

<script setup lang="ts">
  import { Refresh, Connection } from '@element-plus/icons-vue'
  import { computed, onActivated, onMounted, reactive, ref, watch } from 'vue'
  import { myPeerList as list, myPeerRemove as remove, myPeerBatchDelete as batchRemove } from '@/api/client'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { toWebClientLink } from '@/utils/webclient'
  import { T } from '@/utils/i18n'
  import { deviceColumnWidth } from '@/views/peer/deviceColumnWidth.ts'
  import { usePeerSnapshot } from '@/composables/usePeerSnapshot'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import PeerPresence from '@/components/ui/PeerPresence.vue'
  import CellText from '@/components/ui/CellText.vue'
  import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
  import { useBatchRemove } from '@/composables/useBatchRemove'
  import { useRepositories as useABRepositories } from '@/views/address_book/index'
  import { useAppStore } from '@/store/app'
  import { connectByClient } from '@/utils/peer'
  import { normalizeDeviceId } from '@/utils/deviceConnection.ts'
  import { myAddressBookBatchCreateFromPeers as batchCreateFromPeers } from '@/api/client'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, type ListState, type SortEvent } from '@/utils/serverSort.ts'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import { collectionId, directoryIssue } from '@/views/address_book/contactDirectoryScope.ts'

  const appStore = useAppStore()
  const display = useDisplayTime()
  const listRes = reactive<ListState<Record<string, unknown>>>({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: "", sort_order: "",
    time_ago: null as number | null,
    presence: null as string | null,
    id: '',
    hostname: '',
  })

  const sortFields = ["id","hostname","last_online_time","created_at"]
  const { getList, presence, snapshotAt, snapshotAgeLabel, snapshotStale, lastSeenAbsolute } = usePeerSnapshot(listQuery, listRes, list)
  const snapshotShort = computed(() => snapshotAt.value
    ? display.formatDateTime(snapshotAt.value, { fallback: '—' })
    : null)
  const snapshotFull = computed(() => snapshotAt.value
    ? display.formatDateTime(snapshotAt.value, { withTimeZone: true, fallback: '—' })
    : null)
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, "")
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
  const revoke = async (row: { row_id: number }) => {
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

  const toView = (row: Record<string, unknown>) => {
    formVisible.value = true
    //将row中的数据赋值给formData
    const editable = formData as Record<string, unknown>
    Object.keys(formData).forEach(key => {
      editable[key] = row[key]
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

  const filterFields = computed(() => [
    { key: 'id', label: T('Id'), component: 'el-input' },
    { key: 'hostname', label: T('Hostname'), component: 'el-input' },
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
      key: 'time_ago',
      label: T('LastOnlineTime'),
      component: 'el-select',
      advanced: true,
      options: timeFilters.value.map(item => ({
        value: item.value,
        label: item.text,
        disabled: item.value === 0,
      })),
    },
  ])

  const toExport = async () => {
    // The list serializer drops null filters, which the generated query type
    // omits.
    const q = {
      ...listQuery,
      page_size: 10000,
      page: 1,
      time_ago: listQuery.time_ago ?? undefined,
      presence: listQuery.presence ?? undefined,
    }
    const res = await list(q).catch(_ => null)
    const rows = csvResponseRows(res)
    if (rows !== null) {
      const data = rows.map(item => {
        const row: Record<string, unknown> = { ...item }
        row.last_online_time = item.last_online_time
          ? display.formatDateTime(item.last_online_time, { withTimeZone: true, fallback: '-' })
          : '-'
        delete row.user_id
        delete row.user
        return row
      })
      downloadCsvRows(data, 'peers.csv', res!.data!.total)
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
  const toAddressBook = (peer: Record<string, unknown>) => {
    fromPeer(peer)
    ABFormVisible.value = true
  }

  const multipleSelection = ref<{ row_id: number }[]>([])
  const handleSelectionChange = (val: Record<string, unknown>[]) => {
    multipleSelection.value = val.map(row => ({ row_id: row.row_id as number }))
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
    buildPayload: (rows: { row_id: number }[]) => ({ row_ids: rows.map((i: { row_id: number }) => i.row_id) }),
    getList,
    message: () => T('RevokeDeviceSessionsBatchConfirm'),
    selectionRef: multipleSelection,
  })
  const toBatchRevoke = () => batchRevokePeers(multipleSelection.value)
  // The toolbar keeps the Delete action: it removes the selected rows through
  // the same batch endpoint, next to the session revoke above.
  const { confirmAndRemove: batchDeletePeers } = useBatchRemove({
    batchApi: batchRemove,
    buildPayload: (rows: { row_id: number }[]) => ({ row_ids: rows.map((i: { row_id: number }) => i.row_id) }),
    getList,
    selectionRef: multipleSelection,
  })
  const toBatchDelete = () => batchDeletePeers(multipleSelection.value)

  const batchABFormVisible = ref(false)
  const toBatchAddToAB = () => {
    batchABFormData.value = { collection_id: 0, tags: [], peer_ids: [] }
    getCollectionListForUpdate()
    changeCollectionForUpdate(0)
    batchABFormVisible.value = true
  }
  interface BatchABFormData {
    collection_id: number | null
    tags: string[]
    peer_ids: number[]
    user_id?: number | null
  }
  const batchABFormData = ref<BatchABFormData>({
    collection_id: 0,
    tags: [],
    peer_ids: [],
  })
  const changeCollectionForBatchCreateAB = (val: number | null) => {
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
    const collection = collectionId(batchABFormData.value.collection_id)
    if (collection === null) {
      ElMessage.warning(T('ParamRequired', { param: T('AddressBook') }))
      return false
    }
    const res = await batchCreateFromPeers({
      ...batchABFormData.value,
      collection_id: collection,
      user_id: batchABFormData.value.user_id ?? undefined,
    }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      batchABFormVisible.value = false
    }
  }

</script>

<style scoped lang="scss">
.peer-snapshot {
  min-width: 0;
  margin-bottom: var(--space-3);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  overflow-wrap: anywhere;
}
.peer-snapshot__time { display: inline-block; min-width: 0; max-width: 100%; vertical-align: bottom; }
.peer-snapshot__stale { margin-left: var(--space-1); }

</style>
