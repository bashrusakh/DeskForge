<template>
  <div class="monitoring-page">
    <page-header
        :title="T('FileTransferHistory')"
        :subtitle="T('FileHistoryHelp')"
    />
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">
        <template #actions>
          <el-button @click="toExport">{{ T('Export') }}</el-button>
        </template>
      </filter-bar>
      <actions-toolbar :selected="multipleSelection" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="!canDelete || disabled || listRes.loading" @click="toBatchDelete">
            {{ T('DeleteSelected') }}
          </el-button>
        </template>
      </actions-toolbar>
      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          table-id="audit.files"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'created_at', order: 'descending' }"
          :data="displayList"
          :loading="listRes.loading"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          maxHeight="750"
          :columns="[
            { label: T('Peer'), prop: 'peer_id', type: 'text' },
            { label: T('FromPeer'), prop: 'from_peer', type: 'text' },
            { label: T('FromName'), prop: 'from_name', type: 'text' },
            { label: T('Type'), type: 'tag', slot: 'type' },
            { label: T('CreatedAt'), prop: 'created_at', type: 'date', minWidth: 330, slot: 'createdAt' },
            { label: T('Num'), prop: 'num', type: 'number' },
            { label: T('FileInfo'), type: 'text', slot: 'fileInfo', wrap: true, minWidth: 300 },
            { label: T('Path'), prop: 'path', type: 'text' },
            { label: T('Ip'), prop: 'ip', type: 'text' },
            { label: T('Uuid'), prop: 'uuid', type: 'text' },
            { label: T('Id'), prop: 'id', type: 'text' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #type="{ row }">
          <disclosure-tooltip :content="transferLabel(row)" :label="transferLabel(row)">
            <el-tag v-if="row.type === 1" type="warning">
              {{ T('ToRemote') }}: <el-icon aria-hidden="true"><Right/></el-icon> {{ row.peer_id }}
            </el-tag>
            <el-tag v-else>
              {{ T('ToLocal') }}: <el-icon aria-hidden="true"><Right/></el-icon> {{ row.from_peer }}
            </el-tag>
          </disclosure-tooltip>
        </template>
        <template #createdAt="{ row }"><cell-text :text="row.created_at" /></template>
        <template #fileInfo="{ row }">
          <div v-if="row.fileInfo.invalid" role="status">
            <el-tag type="warning"><cell-text :text="T('InvalidParam', { param: T('FileInfo') })" /></el-tag>
          </div>
          <div v-else-if="row.fileInfo.missing">{{ T('DashboardUnknown') }}</div>
          <template v-if="!row.is_file && row.fileInfo.files.length">
            <div class="file-info-list">
              <div
                  v-for="(file, index) in row.fileInfo.files.slice(0, showDirFileNum)"
                  :key="`${row.id}-${index}`"
                  class="file-info-item"
              >
                <div class="file-info-name">
                  <cell-text :text="file[0]" />
                </div>
                <span class="file-info-size">{{ sizeFormat(file[1]) }}</span>
              </div>
            </div>
            <el-button size="small" v-if="row.fileInfo.files.length>showDirFileNum" style="width: 100%;margin-top: 5px" type="primary" @click="showAllFile(row.fileInfo.files)">
              {{ T('More') }}({{ row.fileInfo.files.length - showDirFileNum }})
            </el-button>
          </template>
          <div v-else-if="row.is_file && row.fileInfo.files.length">
            {{ sizeFormat(row.fileInfo.files[0][1]) }}
          </div>
          <div v-else-if="!row.fileInfo.invalid && !row.fileInfo.missing">—</div>
        </template>
      </data-table>
      <template #footer>
        <span class="list-footer__count">{{ T('RecordCount', { count: listRes.total }) }}</span>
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
        v-model="allFilesVisible"
        :title="T('File')"
        :show-confirm="false"
        :hide-footer="true"
    >
      <data-table
          table-id="audit.file-details"
          :data="showFiles"
          maxHeight="800"
          row-key="0"
          :columns="[
            { type: 'index', label: T('IndexNum'), width: 120 },
            { label: T('FileName'), type: 'text', slot: 'fileName' },
            { label: T('Size'), type: 'size', slot: 'size' }
          ]"
      >
        <template #fileName="{ row: _row }">
          <cell-text :text="_row[0]" />
        </template>
        <template #size="{ row: _row }">
          {{ sizeFormat(_row[1]) }}
        </template>
      </data-table>
      <el-button @click="allFilesVisible=false" style="margin-top: 20px;width: 100%" type="primary">{{ T('Close') }}</el-button>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { onActivated, onMounted, ref, watch, computed } from 'vue'
  import { useFileRepositories } from '@/views/audit/reponsitories'
  import { T } from '@/utils/i18n'
import { historyRangeField } from '@/utils/historyRange'
  import { sizeFormat } from '@/utils/file'
  import { Right } from '@element-plus/icons-vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import FilterBar from '@/components/ui/FilterBar.vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import DataTable from '@/components/ui/DataTable.vue'
import CellText from '@/components/ui/CellText.vue'
import DisclosureTooltip from '@/components/ui/DisclosureTooltip.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
import { useUserStore } from '@/store/user'
import { isAdminRole } from '@/utils/roles.ts'

const userStore = useUserStore()
// Deleting audit rows is administrator-only; auditors keep the read-only list.
const canDelete = computed(() => isAdminRole(userStore.role))

const showDirFileNum = 3
const transferLabel = (row: Record<string, unknown>): string => `${T(row.type === 1 ? 'ToRemote' : 'ToLocal')}: ${
  row.type === 1 ? row.peer_id : row.from_peer}`
const {
  listRes,
  displayList,
  listQuery,
  getList,
  handlerQuery,
  del,
  batchdel,
  toExport,
} = useFileRepositories()

const sortFields = ["created_at"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
onActivated(getList)

watch(() => listQuery.page, getList)

watch(() => listQuery.page_size, handlerQuery)

const allFilesVisible = ref(false)
const showFiles = ref<Record<string, unknown>[]>([])
const showAllFile = (files: Record<string, unknown>[]) => {
  showFiles.value = files
  allFilesVisible.value = true
}

const multipleSelection = ref<Record<string, unknown>[]>([])
const handleSelectionChange = (val: Record<string, unknown>[]) => {
  multipleSelection.value = val
}
const toBatchDelete = async () => {
  if (multipleSelection.value.length === 0) {
    return
  }
  const result = await batchdel(multipleSelection.value)
  if (result) {
    multipleSelection.value = []
  }
}

const filterFields = computed(() => [
    historyRangeField(T),
  {
    key: 'peer_id',
    label: T('Peer'),
    component: 'el-input',
    clearable: true,
    placeholder: T('PeerId'),
  },
  {
    key: 'from_peer',
    label: T('FromPeer'),
    component: 'el-input',
    clearable: true,
    placeholder: T('FromPeerId'),
  },
])
</script>

<style scoped lang="scss">
.file-info-list {
  display: grid;
  gap: 6px;
}

.file-info-item {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: 10px;
  align-items: center;
  padding: 6px 8px;
  border: 1px solid var(--color-border);
  border-radius: 8px;
  background: var(--color-surface-2);
  font-size: 12px;
}

.file-info-name {
  min-width: 0;
}

.file-info-size {
  color: var(--color-muted);
  font-variant-numeric: tabular-nums;
}

</style>
