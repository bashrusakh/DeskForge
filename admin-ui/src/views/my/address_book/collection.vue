<template>
  <div class="workspace-page">
    <page-header
        :title="T('MyCollections')"
        :subtitle="T('MyCollectionsHelp')"
    >
      <template #actions>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section>
      <el-tag type="danger" effect="light" style="margin-bottom: 10px">{{ T('MyAddressBookTips') }}</el-tag>
      <actions-toolbar :selected="selectedRows" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled || selected.some(isUngroupedRow)" @click="bulkDel">
            {{ T('DeleteSelected') }}
          </el-button>
        </template>
      </actions-toolbar>
      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          table-id="address-book.collections.personal"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'name', order: 'ascending' }"
          :data="list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'name', label: T('Name'), type: 'text' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row), disabled: row.id === 0 },
            { id: 'showRules', label: T('ShareRules'), run: () => showRules(row), visible: row.id !== 0 }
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
      <Rule :collection="clickRow" :is_my="1"></Rule>
    </app-dialog>

  </div>
</template>

<script setup lang="ts">
  import { T } from '@/utils/i18n'
  import { computed, ref } from 'vue'
  import { useRepositories } from '@/views/address_book/collection'
  import { onActivated, onMounted, watch } from 'vue'
  import Rule from '@/views/address_book/rule.vue'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { myAddressBookCollectionRemove as apiRemove } from '@/api/client'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
  import AppDialog from '@/components/ui/AppDialog.vue'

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
  } = useRepositories('my')

  const selectedRows = ref<Record<string, unknown>[]>([])
  const isUngroupedRow = (row: unknown) => (row as { id?: number }).id === 0

  const { bulkRemove } = useBulkRemove({
    removeApi: apiRemove,
    getList,
    label: T('Collections'),
    onAfterRemove: undefined,
    selectionRef: selectedRows,
    getRemovePayload: undefined,
    warningMessage: T('DeletingCollectionsWarning') !== 'DeletingCollectionsWarning' ? T('DeletingCollectionsWarning') : 'Deleting this collection will also permanently remove ALL address book entries and sharing rules within it.',
  })

  const bulkDel = () => {
    if (selectedRows.value.some(row => row.id === 0)) return
    return bulkRemove()
  }

  const sortFields = ["name","created_at"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'name')

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)
  const list = computed<Record<string, unknown>[]>(_ => {
    if (listQuery.page > 1) {
      return listRes.list
    } else {
      return [
        { id: 0, name: T('MyAddressBook') },
        ...listRes.list,
      ]
    }
  })
  const clickRow = ref<Record<string, unknown>>({})
  const rulesVisible = ref(false)
  const showRules = (row: Record<string, unknown>) => {
    clickRow.value = row
    rulesVisible.value = true
  }

</script>
