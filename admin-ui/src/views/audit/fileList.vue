<template>
  <div class="monitoring-page">
    <page-header
        :title="T('FileTransferHistory')"
        :subtitle="T('FileHistoryHelp')"
    />
    <filter-bar
        :title="T('Filters')"
        :fields="filterFields"
        :filters="listQuery"
        @filter="handlerQuery"
    >
      <template #actions>
        <el-button @click="toExport">{{ T('Export') }}</el-button>
      </template>
    </filter-bar>
    <page-section class="list-body" :title="T('FileTransferHistory')" :subtitle="T('RecordCount', { count: listRes.total })">
      <actions-toolbar :selected="multipleSelection">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled || listRes.loading" @click="toBatchDelete">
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
          :default-sort="{ prop: 'created_at', order: 'descending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          maxHeight="750"
          :columns="[
            { prop: 'id', label: 'ID', align: 'center', width: 100 },
            { label: T('Peer'), prop: 'peer_id', align: 'center', width: 120 },
            { label: T('FromPeer'), prop: 'from_peer', align: 'center', width: 120 },
            { label: T('FromName'), prop: 'from_name', align: 'center', width: 120 },
            { label: T('Ip'), prop: 'ip', align: 'center', width: 120 },
            { label: T('Type'), align: 'center', width: 200, slot: 'type' },
            { label: T('Num'), prop: 'num', align: 'center', width: 100 },
            { label: T('FileInfo'), align: 'center', width: 300, slot: 'fileInfo' },
            { label: T('Path'), prop: 'path', align: 'center', width: 150, showOverflowTooltip: true },
            { label: 'uuid', prop: 'uuid', align: 'center', width: 120, showOverflowTooltip: true },
            { label: T('CreatedAt'), prop: 'created_at', align: 'center', minWidth: 120 }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #type="{ row }">
          <el-tag v-if="row.type === 1" type="warning"> {{ T('ToRemote') }}:
            <el-icon><Right/></el-icon> {{ row.peer_id }}
          </el-tag>
          <el-tag v-else>{{ T('ToLocal') }}:
            <el-icon><Right/></el-icon> {{ row.from_peer }}
          </el-tag>
        </template>
        <template #fileInfo="{ row }">
          <div v-if="row.fileInfo.invalid" role="status">
            <el-tag type="warning">{{ T('InvalidParam', { param: T('FileInfo') }) }}</el-tag>
          </div>
          <div v-else-if="row.fileInfo.missing">{{ T('DashboardUnknown') }}</div>
          <template v-if="!row.is_file && row.fileInfo.files.length">
            <div class="file-info-list">
              <div
                  v-for="(file, index) in row.fileInfo.files.slice(0, showDirFileNum)"
                  :key="`${row.id}-${index}`"
                  class="file-info-item"
              >
                <span class="file-info-name" :title="file[0]">{{ file[0] }}</span>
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
        v-model="allFilesVisible"
        :title="T('File')"
        :show-confirm="false"
        :hide-footer="true"
    >
      <data-table
          :data="showFiles"
          maxHeight="800"
          row-key="0"
          :columns="[
            { type: 'index', label: T('IndexNum'), width: 120, align: 'center' },
            { prop: '0', label: T('FileName'), align: 'center' },
            { prop: '1', label: T('Size'), align: 'center', slot: 'size' }
          ]"
      >
        <template #size="{ row: _row }">
          {{ sizeFormat(_row[1]) }}
        </template>
      </data-table>
      <el-button @click="allFilesVisible=false" style="margin-top: 20px;width: 100%" type="primary">{{ T('Close') }}</el-button>
    </app-dialog>
  </div>
</template>

<script setup>
  import { onActivated, onMounted, ref, watch } from 'vue'
  import { useFileRepositories } from '@/views/audit/reponsitories'
  import { T } from '@/utils/i18n'
import { historyRangeField } from '@/utils/historyRange.mjs'
  import { sizeFormat } from '@/utils/file'
  import { Right } from '@element-plus/icons-vue'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import FilterBar from '@/components/ui/FilterBar.vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import DataTable from '@/components/ui/DataTable.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'

const showDirFileNum = 3
const {
  listRes,
  listQuery,
  getList,
  handlerQuery,
  del,
  batchdel,
  toExport,
} = useFileRepositories()

const sortFields = ["created_at"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
onActivated(getList)

watch(() => listQuery.page, getList)

watch(() => listQuery.page_size, handlerQuery)

const allFilesVisible = ref(false)
const showFiles = ref([])
const showAllFile = (files) => {
  showFiles.value = files
  allFilesVisible.value = true
}

const multipleSelection = ref([])
const handleSelectionChange = (val) => {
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

const filterFields = [
    historyRangeField(T),
  {
    key: 'peer_id',
    label: 'Peer',
    component: 'el-input',
    clearable: true,
    placeholder: 'Peer ID',
  },
  {
    key: 'from_peer',
    label: 'From Peer',
    component: 'el-input',
    clearable: true,
    placeholder: 'From Peer ID',
  },
]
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
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.file-info-size {
  color: var(--color-muted);
  font-variant-numeric: tabular-nums;
}

</style>
