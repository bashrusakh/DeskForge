<template>
  <div class="security-page">
    <page-header
        :title="T('Users')"
        :subtitle="T('UsersHelp')"
    >
      <template #actions>
        <el-button type="primary" @click="toAdd">{{ T('UserAdd') }}</el-button>
        <el-button @click="toExport">{{ T('Export') }}</el-button>
      </template>
    </page-header>
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery" />
      <actions-toolbar :selected="selectedRows" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled || selected.some(row => !canManage(row))" @click="removeSelected">
            {{ T('DeleteSelected') }}
          </el-button>
          <span class="account-action-hint">{{ T('AccountSelfProtection') }}</span>
        </template>
      </actions-toolbar>
      <div class="group-directory-status">
        <div v-if="listRes.groupsLoading" role="status">{{ T('Group') }}: {{ T('TableLoading') }}</div>
        <div v-else-if="listRes.groupsError" role="alert">
          {{ T('Group') }}: {{ T('FailedToLoad') }}
          <el-button text @click="getGroups">{{ T('Refresh') }}</el-button>
        </div>
      </div>
      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          table-id="users.admin"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="defaultSort"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'username', label: T('Username'), type: 'text' },
            { prop: 'email', label: T('Email'), type: 'text' },
            { prop: 'nickname', label: T('Nickname'), type: 'text' },
            { label: T('Status'), type: 'status', slot: 'status' },
            { label: T('AccountRole'), type: 'text', slot: 'role' },
            { label: T('Group'), type: 'tag', slot: 'group' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'updated_at', label: T('UpdatedAt'), type: 'date' },
            { prop: 'remark', label: T('Remark'), type: 'text' },
            { prop: 'id', label: T('Id'), type: 'text', width: 100 },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #group="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.group_id">
              <cell-text :text="listRes.groups.find(g => g.id === row.group_id)?.name || '#' + row.group_id" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #role="{ row }">
          <cell-text :text="T(roleLabelKey(row.role))" />
        </template>
        <template #status="{ row }">
          <el-tag :type="row.status === ENABLE_STATUS ? 'success' : 'info'">
            <cell-text :text="T(row.status === ENABLE_STATUS ? 'AccountActive' : 'AccountBlocked')" />
          </el-tag>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) },
            { id: 'toTag', label: T('UserTags'), run: () => toTag(row) },
            { id: 'toAddressBook', label: T('UserAddressBook'), run: () => toAddressBook(row) },
            { id: 'changePass', label: T('ResetPassword'), run: () => changePass(row) },
            {
              id: 'changeStatus',
              label: T(row.status === ENABLE_STATUS ? 'AccountBlock' : 'AccountUnblock') + (pendingStatus.has(row.id) ? '…' : ''),
              run: () => changeStatus(row),
              visible: canManage(row),
              disabled: pendingStatus.has(row.id) || confirmingStatus.has(row.id),
              danger: row.status === ENABLE_STATUS
            }
          ]" />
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
  import { useRepositories, useDel, useToEditOrAdd, useChangePwd } from '@/views/user/composables'
  import { T } from '@/utils/i18n'
  import { roleLabelKey } from '@/utils/roles.ts'
  import { DISABLE_STATUS, ENABLE_STATUS } from '@/utils/common_options'
  import { userUpdateStatus as updateStatus } from '@/api/client'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { computed, onMounted, reactive, watch } from 'vue'
  import { useRoute } from 'vue-router'
  import { canManageAccount, requestStatusChange, type AccountRow } from './composables/accountActions.ts'
  import { useUserStore } from '@/store/user'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { userRemove as apiRemove } from '@/api/client'

  const route = useRoute()
  const {
    listRes,
    listQuery,
    handlerQuery,
    getList,
    getGroups,
    toExport,
  } = useRepositories(route.query)
  const defaultSort = computed<{ prop?: string; order?: 'ascending' | 'descending' }>(() => ({ prop: listQuery.sort_by, order: listQuery.sort_order === 'desc' ? 'descending' : 'ascending' }))
  const filterFields = computed(() => [
    { key: 'username', label: T('Username'), component: 'el-input' },
    { key: 'email', label: T('Email'), component: 'el-input' },
  ])

  const sortFields = ["username","nickname","created_at"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'username')

  onMounted(getGroups)

  onMounted(getList)

  watch(() => listQuery.page, getList)
  watch(() => listQuery.page_size, handlerQuery)

  const { toEdit, toAdd, toAddressBook, toTag } = useToEditOrAdd(listQuery)

  const { changePass } = useChangePwd()

  const { del } = useDel()

  const { selectedRows, bulkRemove } = useBulkRemove({
    removeApi: apiRemove,
    getList: () => getList(),
    label: T('User'),
    onAfterRemove: undefined,
    selectionRef: undefined,
    getRemovePayload: undefined,
    warningMessage: T('DeletingUsersWarning'),
  })

  const userStore = useUserStore()
  const canManage = (row: unknown) => canManageAccount(row, userStore.id)
  const removeSelected = () => {
    if (selectedRows.value.length && selectedRows.value.every(canManage)) return bulkRemove()
  }
  const pendingStatus = reactive(new Set<number>())
  const confirmingStatus = reactive(new Set<number>())
  const changeStatus = async (row: AccountRow) => {
    if (!canManage(row) || pendingStatus.has(row.id) || confirmingStatus.has(row.id)) return
    const next = row.status === ENABLE_STATUS ? DISABLE_STATUS : ENABLE_STATUS
    confirmingStatus.add(row.id)
    try {
      if (next === DISABLE_STATUS) {
        const confirmed = await ElMessageBox.confirm(T('AccountBlockConfirm', { username: row.username }), {
          confirmButtonText: T('AccountBlock'),
          cancelButtonText: T('Cancel'),
          type: 'warning',
        }).catch(() => false)
        if (!confirmed) return
      }
      if (!canManage(row)) return
      if (await requestStatusChange(row, next, pendingStatus, payload => updateStatus({ ...payload, status: next }))) {
        row.status = next
        ElMessage.success(T('OperationSuccess'))
        await getList()
      }
    } finally {
      confirmingStatus.delete(row.id)
    }
  }

</script>

<style scoped lang="scss">
.group-directory-status { min-height: 1.5em; color: var(--color-muted); font-size: 13px; line-height: 1.5; }

.account-action-hint {
  color: var(--color-muted);
  font-size: 12px;
}
</style>
