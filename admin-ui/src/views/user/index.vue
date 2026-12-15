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
    <page-section class="list-query" :title="T('Filters')">
      <el-form inline label-position="top" @submit.prevent="handlerQuery">
        <el-form-item :label="T('Username')">
          <el-input v-model="listQuery.username" clearable/>
        </el-form-item>
        <el-form-item :label="T('Email')">
          <el-input v-model="listQuery.email" clearable/>
        </el-form-item>
        <el-form-item>
          <el-button native-type="submit" type="primary">{{ T('Filter') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" :title="T('Users')" :subtitle="T('RecordCount', { count: listRes.total })">
      <actions-toolbar :selected="selectedRows">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled || selected.some(row => !canManage(row))" @click="removeSelected">
            {{ T('DeleteSelected') }} ({{ selected.length }})
          </el-button>
          <span v-if="selected.some(row => userStore.id > 0 && row.id === userStore.id)" class="account-action-hint">{{ T('AccountSelfProtection') }}</span>
        </template>
      </actions-toolbar>
      <div v-if="listRes.groupsLoading" role="status">{{ T('Group') }}: {{ T('TableLoading') }}</div>
      <div v-else-if="listRes.groupsError" role="alert">
        {{ T('Group') }}: {{ T('FailedToLoad') }}
        <el-button text @click="getGroups">{{ T('Refresh') }}</el-button>
      </div>
      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="defaultSort"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'id', label: 'ID', align: 'left', width: 100 },
            { prop: 'username', label: T('Username'), align: 'left' },
            { prop: 'email', label: T('Email'), align: 'left' },
            { prop: 'nickname', label: T('Nickname'), align: 'left' },
            { label: T('Group'), align: 'center', slot: 'group' },
            { label: T('AccountRole'), align: 'left', slot: 'role' },
            { label: T('Status'), align: 'left', minWidth: 180, slot: 'status' },
            { prop: 'remark', label: T('Remark'), align: 'left' },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center' },
            { prop: 'updated_at', label: T('UpdatedAt'), align: 'center' },
            { label: T('Actions'), align: 'left', width: 170, fixed: appStore.setting.isMobile ? false : 'right', slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #group="{ row }">
          <span v-if="row.group_id"> <el-tag>{{ listRes.groups.find(g => g.id === row.group_id)?.name || '#' + row.group_id }} </el-tag> </span>
          <span v-else> - </span>
        </template>
        <template #role="{ row }">
          <span>{{ row.is_admin ? T('AccountAdministrator') : T('User') }}</span>
        </template>
        <template #status="{ row }">
          <div class="account-status-cell">
            <el-tag :type="row.status === ENABLE_STATUS ? 'success' : 'info'">
              {{ T(row.status === ENABLE_STATUS ? 'AccountActive' : 'AccountBlocked') }}
            </el-tag>
            <el-button v-if="canManage(row)" link :type="row.status === ENABLE_STATUS ? 'danger' : 'primary'"
                       :loading="pendingStatus.has(row.id)" :disabled="confirmingStatus.has(row.id)"
                       @click="changeStatus(row)">
              {{ T(row.status === ENABLE_STATUS ? 'AccountBlock' : 'AccountUnblock') }}
            </el-button>
          </div>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) },
            { id: 'toTag', label: T('UserTags'), run: () => toTag(row) },
            { id: 'toAddressBook', label: T('UserAddressBook'), run: () => toAddressBook(row) },
            { id: 'changePass', label: T('ResetPassword'), run: () => changePass(row) }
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
  </div>
</template>

<script setup>
  import { useRepositories, useDel, useToEditOrAdd, useChangePwd } from '@/views/user/composables'
  import { T } from '@/utils/i18n'
  import { DISABLE_STATUS, ENABLE_STATUS } from '@/utils/common_options'
  import { updateStatus } from '@/api/user'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { computed, onMounted, reactive, watch } from 'vue'
  import { useRoute } from 'vue-router'
  import { canManageAccount, requestStatusChange } from './composables/accountActions.mjs'
  import { useUserStore } from '@/store/user'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
  import { useAppStore } from '@/store/app'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { remove as apiRemove } from '@/api/user'

  const appStore = useAppStore()
  const route = useRoute()
  const {
    listRes,
    listQuery,
    handlerQuery,
    getList,
    getGroups,
    toExport,
  } = useRepositories(route.query)
  const defaultSort = computed(() => ({ prop: listQuery.sort_by, order: listQuery.sort_order === 'desc' ? 'descending' : 'ascending' }))

  const sortFields = ["username","nickname","created_at"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'username')

  onMounted(getGroups)

  onMounted(getList)

  watch(() => listQuery.page, getList)
  watch(() => listQuery.page_size, handlerQuery)

  const { toEdit, toAdd, toAddressBook, toTag } = useToEditOrAdd(listQuery)

  const { changePass } = useChangePwd()

  const { del } = useDel()

  const { selectedRows, bulkRemove } = useBulkRemove({
    removeApi: apiRemove,
    getList: () => getList(listQuery),
    label: T('User'),
    warningMessage: T('DeletingUsersWarning'),
  })

  const userStore = useUserStore()
  const canManage = row => canManageAccount(row, userStore.id)
  const removeSelected = () => {
    if (selectedRows.value.length && selectedRows.value.every(canManage)) return bulkRemove()
  }
  const pendingStatus = reactive(new Set())
  const confirmingStatus = reactive(new Set())
  const changeStatus = async (row) => {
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
      if (await requestStatusChange(row, next, pendingStatus, updateStatus)) {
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
.account-status-cell {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.account-action-hint {
  color: var(--color-muted);
  font-size: 12px;
}
.security-page {
  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}
</style>
