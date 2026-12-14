<template>
  <div class="security-page">
    <page-header
:title="T('ApiSessionsTitle')"
        :subtitle="T('ApiSessionsHelp')"
    />
    <page-section class="list-query" :title="T('Filters')">
      <el-form inline label-width="80px">
        <el-form-item :label="T('User')">
          <el-select v-model="listQuery.user_id" clearable>
            <el-option
                v-for="item in allUsers"
                :key="item.id"
                :label="item.username"
                :value="item.id"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item>
          <el-button type="primary" @click="handlerQuery">{{ T('Filter') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" :title="T('ApiSessionsTitle')" :subtitle="listRes.loading || listRes.error ? '—' : T('RecordCount', { count: listRes.total })">
      <template #actions>
        <el-button :loading="listRes.loading" :disabled="listRes.loading || multipleSelection.length > 0" @click="getList">{{ T('Refresh') }}</el-button>
      </template>
      <actions-toolbar :selected="multipleSelection">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled || listRes.loading || listRes.error" @click="toBatchDelete">
            {{ T('RevokeSession') }} ({{ selected.length }})
          </el-button>
        </template>
      </actions-toolbar>
      <data-table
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
            { prop: 'id', label: 'ID', align: 'center', width: 100 },
            { label: T('Owner'), align: 'center', slot: 'owner' },
            { label: T('Token'), align: 'center', slot: 'token' },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center' },
            { prop: 'expired_at', label: T('ExpireTime'), align: 'center', slot: 'expire' },
            { label: T('Actions'), width: 160, slot: 'actions' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #owner="{ row }">
          <span v-if="row.user_id"><el-tag>{{ allUsers?.find(u => u.id === row.user_id)?.username || '#' + row.user_id }}</el-tag></span>
        </template>
        <template #token="{ row }">
          <span> {{ row.token || '—' }} </span>
        </template>
        <template #expire="{ row }">
          <div>{{ sessionExpiry(row.expired_at, now).date?.toLocaleString() || '—' }}</div>
          <el-tag :type="expiryTagType(row)">{{ T(expiryLabelKey(row)) }}</el-tag>
        </template>
        <template #actions="{ row }">
          <el-button type="danger" link @click="del(row)">{{ T('RevokeSession') }}</el-button>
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
  import { onActivated, onMounted, ref, watch } from 'vue'
  import { loadAllUsers } from '@/global'
  import { useRepositories } from '@/views/user/token.js'
  import { T } from '@/utils/i18n'
  import { sessionExpiry } from '@/utils/sessionExpiry.mjs'
  import { useReactiveNow } from '@/composables/useReactiveNow'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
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
    batchDelete,
  } = useRepositories()

  const sortFields = ["created_at","expired_at"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'created_at', 'desc')
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)
  const now = useReactiveNow()
  const expiryLabelKey = row => ({
    expired: 'SessionExpired',
    current: 'SessionNotExpired',
    unknown: 'SessionExpiryUnknown',
  })[sessionExpiry(row.expired_at, now.value).kind]
  const expiryTagType = row => sessionExpiry(row.expired_at, now.value).kind === 'current' ? 'success' : 'info'

  const multipleSelection = ref([])
  const handleSelectionChange = (val) => {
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

<style scoped lang="scss">
.list-query .el-select {
  --el-select-width: 160px;
}

.security-page {
  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}


</style>
