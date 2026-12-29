<template>
  <div class="access-page">
    <page-header
        :title="T('Tags')"
        :subtitle="T('TagsHelp')"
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
          table-id="tags.admin"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'name', order: 'ascending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'name', label: T('Name'), type: 'text' },
            { label: T('Color'), type: 'text', slot: 'color' },
            { label: T('Owner'), type: 'tag', slot: 'owner' },
            { label: T('AddressBook'), type: 'text', slot: 'collection' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'updated_at', label: T('UpdatedAt'), type: 'date' },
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
        <template #collection="{ row }">
          <cell-text :text="row.collection_id === 0 ? T('MyAddressBook') : (row.collection?.name || '—')" />
        </template>
        <template #color="{ row }">
          <div class="colors">
            <div style="background-color: var(--tag-bg-color)" class="colorbox">
              <span class="visually-hidden">{{ T('Color') + ': ' + (row.color || '—') }}</span>
              <div :style="{backgroundColor: row.color}" class="dot" aria-hidden="true"></div>
            </div>
          </div>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) }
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
        :title="!formData.id ? T('Create') : T('Update')"
        width="800"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" label-width="120px">
        <el-form-item :label="T('Owner')" prop="user_id" required>
          <el-select v-model="formData.user_id" @change="changeUserForUpdate">
            <el-option
                v-for="item in allUsers"
                :key="item.id"
                :label="item.username"
                :value="item.id"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('AddressBook')" prop="collection_id" required>
          <el-select v-model="formData.collection_id" clearable>
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-for="c in collectionListResForUpdate.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('Name')" prop="name" required>
          <el-input v-model="formData.name"></el-input>
        </el-form-item>
        <el-form-item :label="T('Color')" prop="color" required>
          <el-color-picker v-model="formData.color" show-alpha @active-change="activeChange"></el-color-picker>
          <div class="colors">
            <div style="background-color: var(--tag-bg-color)" class="colorbox">
              <span class="visually-hidden">{{ T('Color') + ': ' + (currentColor || '—') }}</span>
              <div :style="{backgroundColor: currentColor}" class="dot" aria-hidden="true"></div>
            </div>
          </div>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { onMounted, reactive, watch, ref, onActivated, computed } from 'vue'
  import { useRepositories } from '@/views/tag/index'
  import { T } from '@/utils/i18n'
  import { loadAllUsers } from '@/global'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { tagRemove as apiRemove } from '@/api/client'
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
  onMounted(getAllUsers)
  const {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    formVisible,
    formData,
    toEdit,
    toAdd,
    submit,
    activeChange,
    currentColor,

    collectionListRes,
    changeUser,
    initFilterCollections,

    collectionListResForUpdate,
    changeUserForUpdate,
    // getCollectionListForUpdate,
  } = useRepositories('admin')

  const selectedRows = ref<Record<string, unknown>[]>([])
  const filterFields = computed(() => [
    {
      key: 'user_id',
      label: T('Owner'),
      component: 'el-select',
      props: { onChange: changeUser },
      options: allUsers.value.map(item => ({ value: item.id, label: item.username })),
    },
    {
      key: 'collection_id',
      label: T('AddressBook'),
      component: 'el-select',
      options: [
        { value: 0, label: T('MyAddressBook') },
        ...collectionListRes.list.map(c => ({ value: c.id, label: c.name })),
      ],
    },
  ])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi: apiRemove,
    getList,
    label: T('Tag'),
    onAfterRemove: undefined,
    selectionRef: selectedRows,
    getRemovePayload: undefined,
    warningMessage: undefined,
  })

  const sortFields = ["name"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'name')

  onMounted(getList)
  onMounted(initFilterCollections)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)


</script>

<style scoped lang="scss">
.colors {
  display: flex;
  justify-content: flex-start;
  align-items: center;

  .colorbox {
    width: 50px;
    height: 30px;
    display: flex;
    justify-content: center;
    align-items: center;

    .dot {
      width: 10px;
      height: 10px;
      display: block;
      border-radius: 50%;
    }
  }

}

</style>
