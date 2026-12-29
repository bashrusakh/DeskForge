<template>
  <div class="access-page">
    <page-header
        :title="T('Collections')"
        :subtitle="T('CollectionsHelp')"
    >
      <template #actions>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery" />
      <actions-toolbar :selected="selectedRows" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="disabled" @click="bulkDel">
            {{ T('DeleteSelected') }}
          </el-button>
        </template>
      </actions-toolbar>
      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          table-id="address-book.collections.admin"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'name', order: 'ascending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'name', label: T('Name'), type: 'text' },
            { prop: 'owner', label: T('Owner'), type: 'tag', slot: 'owner' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'id', label: T('Id'), type: 'text' },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #owner="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.user_id">
              <cell-text :text="allUsers?.find(u => u.id === row.user_id)?.username || '—'" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) },
            { id: 'showRules', label: T('ShareRules'), run: () => showRules(row) }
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
    <app-dialog
        v-model="formVisible"
        :loading="submitting"
        :title="!formData.id ? T('Create') : T('Update')"
        width="800"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" label-width="120px" :disabled="submitting" @submit.prevent="submit">
        <el-form-item :label="T('Owner')" prop="user_id" required>
          <el-select v-model="formData.user_id">
            <el-option
                v-for="item in allUsers"
                :key="item.id"
                :label="item.username"
                :value="item.id"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('Name')" prop="name" required>
          <el-input v-model="formData.name"></el-input>
        </el-form-item>
      </el-form>
    </app-dialog>
    <app-dialog
        v-model="rulesVisible"
        :title="T('ShareRules')"
        width="80%"
        destroy-on-close
        :hide-footer="true"
    >
      <Rule :collection="clickRow" :is_my="0"></Rule>
    </app-dialog>

  </div>
</template>

<script setup lang="ts">
  import { T } from '@/utils/i18n'
  import { computed, ref } from 'vue'
  import { useRepositories } from '@/views/address_book/collection'
  import { onActivated, onMounted, watch } from 'vue'
  import Rule from '@/views/address_book/rule.vue'
  import { loadAllUsers } from '@/global'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { addressBookCollectionRemove as apiRemove } from '@/api/client'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
  import AppDialog from '@/components/ui/AppDialog.vue'

  const { allUsers, getAllUsers } = loadAllUsers()
  getAllUsers()
  const {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    formVisible,
    formData,
    submitting,
    toEdit,
    toAdd,
    submit,
  } = useRepositories('admin')

  Object.assign(listQuery, { is_my: 0 })
  const filterFields = computed(() => [
    {
      key: 'user_id',
      label: T('Owner'),
      component: 'el-select',
      options: allUsers.value.map(item => ({ value: item.id, label: item.username })),
    },
  ])

  const selectedRows = ref<Record<string, unknown>[]>([])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi: apiRemove,
    getList,
    label: T('Collections'),
    onAfterRemove: undefined,
    selectionRef: selectedRows,
    getRemovePayload: undefined,
    warningMessage: T('DeletingCollectionsWarning') !== 'DeletingCollectionsWarning' ? T('DeletingCollectionsWarning') : 'Deleting this collection will also permanently remove ALL address book entries and sharing rules within it.',
  })

  const clickRow = ref<Record<string, unknown>>({})
  const rulesVisible = ref(false)
  const showRules = (row: Record<string, unknown>) => {
    clickRow.value = row
    rulesVisible.value = true
  }

  const sortFields = ["name","owner","created_at"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'name')

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

</script>
