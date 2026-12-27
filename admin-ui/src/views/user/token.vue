<template>
  <div class="security-page">
    <page-header
        :title="T('ApiSessionsTitle')"
        :subtitle="T('ApiSessionsHelp')"
    />
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">
        <template #actions>
          <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
        </template>
      </filter-bar>
      <actions-toolbar :selected="multipleSelection" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="disabled || listRes.loading || listRes.error" @click="toBatchDelete">
            {{ T('RevokeSession') }}
          </el-button>
        </template>
      </actions-toolbar>
      <data-table
          table-id="users.sessions"
          :error="listRes.error"
          @retry="getList"
          @sort-change="changeSort"
          :default-sort="{ prop: 'created_at', order: 'descending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          @selection-change="handleSelectionChange"
          row-key="id"
          :columns="[
            { label: T('Owner'), type: 'tag', slot: 'owner' },
            { label: T('Token'), type: 'text', slot: 'token' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'expired_at', label: T('ExpireTime'), type: 'date', slot: 'expire', minWidth: 200 },
            { prop: 'id', label: T('Id'), type: 'text' },
            { label: T('Actions'), type: 'actions', slot: 'actions' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #owner="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.user_id">
              <cell-text :text="allUsers?.find(u => u.id === row.user_id)?.username || '#' + row.user_id" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #token="{ row }">
          <cell-text :text="row.token || '—'" />
        </template>
        <template #expire="{ row }">
          <div class="data-table__cell-stack">
            <cell-text :text="display.formatDateTime(sessionExpiry(row.expired_at, now).date, { fallback: '—' })" />
            <el-tag :type="expiryTagType(row)">{{ T(expiryLabelKey(row)) }}</el-tag>
          </div>
        </template>
        <template #actions="{ row }">
          <row-actions :actions="[
            { id: 'revoke', label: T('RevokeSession'), danger: true, run: () => del(row) }
          ]" />
        </template>
      </data-table>
      <template #footer>
        <span class="list-footer__count">{{ (listRes.loading && !listRes.refreshing) || listRes.error ? '—' : T('RecordCount', { count: listRes.total }) }}</span>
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
  import { Refresh } from '@element-plus/icons-vue'
  import { computed, onActivated, onMounted, ref, watch } from 'vue'
  import { loadAllUsers } from '@/global'
  import { useRepositories } from '@/views/user/token.ts'
  import { T } from '@/utils/i18n'
  import { sessionExpiry } from '@/utils/sessionExpiry.ts'
  import { useReactiveNow } from '@/composables/useReactiveNow'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import CellText from '@/components/ui/CellText.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'

  const { allUsers, getAllUsers } = loadAllUsers()
  getAllUsers()

  const {
    listRes: tokenListRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchDelete,
  } = useRepositories()

  // The latest-list loader sets `refreshing` dynamically; the JS repository's inferred type omits it.
  const listRes: typeof tokenListRes & { refreshing?: boolean } = tokenListRes

  const filterFields = computed(() => [
    {
      key: 'user_id',
      label: T('User'),
      component: 'el-select',
      options: allUsers.value.map(item => ({ value: item.id, label: item.username })),
    },
  ])

  const sortFields = ["created_at","expired_at"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)
  const now = useReactiveNow()
  const display = useDisplayTime()
  const expiryLabelKey = (row: { expired_at: number }) => ({
    expired: 'SessionExpired',
    current: 'SessionNotExpired',
    unknown: 'SessionExpiryUnknown',
  } as const)[sessionExpiry(row.expired_at, now.value).kind]
  const expiryTagType = (row: { expired_at: number }) => sessionExpiry(row.expired_at, now.value).kind === 'current' ? 'success' : 'info'

  const multipleSelection = ref<Record<string, unknown>[]>([])
  const handleSelectionChange = (val: Record<string, unknown>[]) => {
    multipleSelection.value = val
  }
  const toBatchDelete = async () => {
    if (multipleSelection.value.length === 0) {
      return
    }
    const result = await batchDelete(multipleSelection.value.map(v => v.id))
    if (result) {
      multipleSelection.value = []
    }
  }
</script>
