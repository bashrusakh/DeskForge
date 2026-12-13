<template>
  <div class="workspace-page">
    <page-header
        title="My Tags"
        subtitle="Manage personal address book tags for your remote devices."
        eyebrow="Workspace"
        pulse="online"
    >
      <template #actions>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section class="list-query" title="Filters" subtitle="Filter personal tags by address book.">
      <el-form inline label-width="120px">
        <el-form-item :label="T('AddressBook')">
          <el-select v-model="listQuery.collection_id" clearable>
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-for="c in collectionListRes.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
        </el-form-item>
        <el-form-item>
          <el-button @click="handlerQuery">{{ T('Filter') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" title="My Tags" :subtitle="`${listRes.total} tags`">
      <actions-toolbar :selected="selectedRows">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled" @click="bulkDel">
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
          :default-sort="{ prop: 'name', order: 'ascending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'id', label: 'ID', align: 'left', width: 100 },
            { label: T('AddressBook'), align: 'left', width: 150, slot: 'collection' },
            { prop: 'name', label: T('Name'), align: 'left' },
            { label: T('Color'), align: 'center', slot: 'color' },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center' },
            { prop: 'updated_at', label: T('UpdatedAt'), align: 'center' },
            { label: T('Actions'), align: 'left', width: 100, slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #collection="{ row }">
          <span v-if="row.collection_id === 0">{{ T('MyAddressBook') }}</span>
          <span v-else>{{ collectionListRes.list.find(c => c.id === row.collection_id)?.name }}</span>
        </template>
        <template #color="{ row }">
          <div class="colors">
            <div style="background-color: var(--tag-bg-color)" class="colorbox">
              <div :style="{backgroundColor: row.color}" class="dot"></div>
            </div>
          </div>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) }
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
    <app-dialog
        v-model="formVisible"
        :title="!formData.id ? T('Create') : T('Update')"
        width="800"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" label-width="120px">
        <el-form-item :label="T('AddressBook')">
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
              <div :style="{backgroundColor: currentColor}" class="dot"></div>
            </div>
          </div>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup>
  import { onMounted, watch, onActivated, ref } from 'vue'
  import { useRepositories } from '@/views/tag'
  import { T } from '@/utils/i18n'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { remove as apiRemove } from '@/api/my/tag'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
  import AppDialog from '@/components/ui/AppDialog.vue'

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
    getCollectionList,

    collectionListResForUpdate,
    getCollectionListForUpdate,
  } = useRepositories('my')

  const selectedRows = ref([])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi: apiRemove,
    getList,
    label: T('Tag'),
    selectionRef: selectedRows,
  })

  const sortFields = ["name"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'name')

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  onMounted(getCollectionList)
  onMounted(getCollectionListForUpdate)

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

.colors {
  display: flex;
  justify-content: center;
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
