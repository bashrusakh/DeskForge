<template>
  <div class="monitoring-page">
    <page-header
        :title="T('SharedSessions')"
        :subtitle="T('SharedSessionsHelp')"
    />
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">
        <template #actions>
          <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="getList">{{ T('Refresh') }}</el-button>
        </template>
      </filter-bar>
      <actions-toolbar :selected="multipleSelection" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="disabled || listRes.loading" @click="toBatchDelete">
            {{ T('DeleteSelected') }}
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
            { prop: 'id', label: 'ID', type: 'text' },
            { label: T('User'), type: 'tag', slot: 'user' },
            { prop: 'peer_id', label: T('Peer'), type: 'text' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'expires_at', label: T('ExpireTime'), type: 'date', slot: 'expire' },
            { label: T('ShareDuration'), type: 'text', slot: 'duration' }
          ].map(column => sortableColumn(column, sortFields))"
      >
        <template #user="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.user_id">
              <cell-text :text="allUsers?.find(u => u.id === row.user_id)?.username || '—'" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #expire="{ row }">
          <div class="data-table__cell-stack">
            <server-date :value="row.expires_at" />
            <el-tag :type="expiryTagType(row)">{{ T(expiryStatusKey(row)) }}</el-tag>
          </div>
        </template>
        <template #duration="{ row }">
          <cell-text :text="durationLabel(row)" :detail="durationDetail(row)" />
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

<script setup>
  import { Refresh } from '@element-plus/icons-vue'
  import { onActivated, onMounted, ref, watch, reactive, computed } from 'vue'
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
  import CellText from '@/components/ui/CellText.vue'
  import ServerDate from '@/components/ui/ServerDate.vue'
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
    expiryTagType,
    expiryStatusKey,
    durationLabel,
    durationDetail,
    rangeError,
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

  const filterFields = computed(() => [
    {
      ...historyRangeField(T),
      get error() { return rangeError.value ? T(rangeError.value) : '' },
    },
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
