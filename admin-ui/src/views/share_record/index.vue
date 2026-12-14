<template>
  <div class="monitoring-page">
    <page-header
        :title="T('SharedSessions')"
        :subtitle="T('SharedSessionsHelp')"
    />
    <filter-bar
        :title="T('Filters')"
        :fields="filterFields"
        :filters="listQuery"
        @filter="handlerQuery"
    />
    <page-section class="list-body" :title="T('SharedSessions')" :subtitle="T('RecordCount', { count: listRes.total })">
      <template #actions>
        <el-button :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
      </template>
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
          :columns="[
            { prop: 'id', label: 'ID', align: 'center', width: 100 },
            { label: T('User'), align: 'center', width: 120, slot: 'user' },
            { prop: 'peer_id', label: T('Peer'), align: 'center' },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center' },
            { prop: 'expires_at', label: T('ExpireTime'), align: 'center', minWidth: 200, slot: 'expire' },
            { label: T('ShareDuration'), align: 'center', slot: 'duration' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #user="{ row }">
          <span v-if="row.user_id"> <el-tag>{{ allUsers?.find(u => u.id === row.user_id)?.username }}</el-tag> </span>
        </template>
        <template #expire="{ row }">
          <div>{{ expiryLabel(row) }}</div>
          <el-tag :type="expiryTagType(row)">{{ T(expiryStatusKey(row)) }}</el-tag>
        </template>
        <template #duration="{ row }">
          <span :title="durationDetail(row)">{{ durationLabel(row) }}</span>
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
  import { onActivated, onMounted, ref, watch, reactive } from 'vue'
  import { loadAllUsers } from '@/global'
  import { T } from '@/utils/i18n'
import { historyRangeField } from '@/utils/historyRange.mjs'
  import { remove, list, batchDelete } from '@/api/share_record'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { useRepositories } from '@/views/share_record/index'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'

  const { allUsers, getAllUsers } = loadAllUsers()
  getAllUsers()

  const {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    multipleSelection,
    toBatchDelete,
    expiryLabel,
    expiryTagType,
    expiryStatusKey,
    durationLabel,
    durationDetail,
  } = useRepositories('admin')

  const sortFields = ["created_at", "expires_at"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)
  const handleSelectionChange = (val) => {
    multipleSelection.value = val
  }

  const filterFields = [
    historyRangeField(T),
    {
      key: 'user_id',
      label: 'User',
      component: 'el-select',
      clearable: true,
      get options() {
        return allUsers.value.map(u => ({
          label: u.username,
          value: u.id
        }))
      }
    },
  ]
</script>

<style scoped lang="scss">
.list-query .el-select {
  --el-select-width: 160px;
}


</style>
