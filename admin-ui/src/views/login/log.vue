<template>
  <div class="monitoring-page">
    <page-header
        :title="T('LoginHistory')"
        :subtitle="T('LoginHistoryHelp')"
    />
    <page-section>
      <filter-bar
          :fields="filterFields"
          :filters="listQuery"
          @filter="handlerQuery"
      >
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
          table-id="login.history.admin"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'created_at', order: 'descending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          :columns="[
            { prop: 'client', label: T('LoginClient'), type: 'text' },
            { label: T('Peer'), type: 'text', slot: 'peer' },
            { label: T('Owner'), type: 'tag', slot: 'owner' },
            { prop: 'type', label: T('LoginMethod'), type: 'text' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'platform', label: T('LoginPlatform'), type: 'text' },
            { prop: 'ip', label: T('Ip'), type: 'text' },
            { prop: 'uuid', label: T('Uuid'), type: 'text' },
            { prop: 'id', label: T('Id'), type: 'text' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #owner="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.user_id">
              <cell-text :text="allUsers?.find(u => u.id === row.user_id)?.username || '—'" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #peer="{ row }">
          <cell-text :text="row.device_id || row.peer?.id || '—'" />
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
  </div>
</template>

<script setup lang="ts">
  import { onActivated, onMounted, ref, watch, reactive, computed } from 'vue'
  import { loadAllUsers } from '@/global'
  import { useRepositories } from '@/views/login/log.ts'
  import { T } from '@/utils/i18n'
import { historyRangeField } from '@/utils/historyRange'
  import { downBlob, jsonToCsv } from '@/utils/file'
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
  // Deleting login history is administrator-only; auditors keep the read-only list.
  const canDelete = computed(() => isAdminRole(userStore.role))

  const { allUsers, getAllUsers } = loadAllUsers()
  getAllUsers()

  const {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchdel,
    toExport,
  } = useRepositories('admin')

  const sortFields = ["created_at"]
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
      key: 'user_id',
      label: T('User'),
      component: 'el-select',
      clearable: true,
      get options() {
        return allUsers.value.map(u => ({
          label: u.username,
          value: u.id
        }))
      }
    },
  ])

</script>

<style scoped lang="scss">
</style>
