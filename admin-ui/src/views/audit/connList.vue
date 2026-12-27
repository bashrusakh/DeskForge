<template>
  <div class="monitoring-page">
    <page-header
        :title="T('ConnectionHistory')"
        :subtitle="T('ConnectionHistoryHelp')"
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
          table-id="audit.connections"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'created_at', order: 'descending' }"
          :data="displayList"
          :loading="listRes.loading"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          :columns="[
            { prop: 'peer_id', label: T('Peer'), type: 'text' },
            { prop: 'from_peer', label: T('FromPeer'), type: 'text' },
            { prop: 'from_name', label: T('FromName'), type: 'text' },
            { label: T('Type'), type: 'tag', slot: 'type' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date', minWidth: 330, slot: 'createdAt' },
            { prop: 'close_time', label: T('CloseTime'), type: 'date', minWidth: 190, slot: 'closeTime' },
            { prop: 'ip', label: T('Ip'), type: 'text' },
            { prop: 'uuid', label: T('Uuid'), type: 'text' },
            { prop: 'id', label: T('Id'), type: 'text' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #type="{ row }">
          <el-tag v-if="row.type === 1" type="warning"><cell-text :text="T('File')" /></el-tag>
          <el-tag v-else><cell-text :text="T('Common')" /></el-tag>
        </template>
        <template #createdAt="{ row }"><cell-text :text="row.created_at" /></template>
        <template #closeTime="{ row }"><cell-text :text="row.close_time" /></template>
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
  </div>
</template>

<script setup lang="ts">
import { onActivated, onMounted, ref, watch, computed } from 'vue'
import { useRepositories } from '@/views/audit/reponsitories'
import { T } from '@/utils/i18n'
import { historyRangeField } from '@/utils/historyRange'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import FilterBar from '@/components/ui/FilterBar.vue'
import DataTable from '@/components/ui/DataTable.vue'
import CellText from '@/components/ui/CellText.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
import { useUserStore } from '@/store/user'
import { isAdminRole } from '@/utils/roles.ts'

const userStore = useUserStore()
// Deleting audit rows is administrator-only; auditors keep the read-only list.
const canDelete = computed(() => isAdminRole(userStore.role))

const {
  listRes,
  displayList,
  listQuery,
  getList,
  handlerQuery,
  del,
  batchdel,
  toExport,
} = useRepositories()

const sortFields = ["created_at","close_time"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
onActivated(getList)

watch(() => listQuery.page, getList)

watch(() => listQuery.page_size, handlerQuery)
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
