<template>
  <div class="workspace-page">
    <page-header
        :title="T('MySharedSessions')"
        :subtitle="T('MySharedSessionsHelp')"
    />
    <page-section class="list-query" :title="T('SessionControls')">
      <el-form inline label-width="80px">
        <el-form-item>
          <el-button @click="getList">{{ T('Refresh') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" :title="T('MySharedSessions')" :subtitle="T('RecordCount', { count: listRes.total })">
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
            { prop: 'peer_id', label: T('Peer'), align: 'center' },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center' },
            { prop: 'expires_at', label: T('ExpireTime'), align: 'center', minWidth: 200, slot: 'expire' },
            { label: T('ShareDuration'), align: 'center', slot: 'duration' }
          ].map(column => sortableColumn(column, sortFields))"
      >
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
  import { onActivated, onMounted, watch } from 'vue'
  import { T } from '@/utils/i18n'
  import { useRepositories } from '@/views/share_record'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'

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
  } = useRepositories('my')

  const sortFields = ["created_at", "expires_at"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)
  const handleSelectionChange = (val) => {
    multipleSelection.value = val
  }


</script>

<style scoped lang="scss">
.list-query .el-select {
  --el-select-width: 160px;
}

.workspace-page {
  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}


</style>
