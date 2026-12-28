<template>
  <div class="security-page">
    <page-header
        :title="T('DeviceGroups')"
        :subtitle="T('DeviceGroupsHelp')"
    >
      <template #actions>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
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
          table-id="groups.devices"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'name', order: 'ascending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="id"
          :columns="[
            { prop: 'name', label: T('Name'), type: 'text' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'updated_at', label: T('UpdatedAt'), type: 'date' },
            { prop: 'id', label: T('Id'), type: 'text' },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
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
        :loading="submitting"
        :title="!formData.id ? T('Create') : T('Update')"
        width="480"
        :confirm-text="T(formData.id ? 'Save' : 'Create')"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" :disabled="submitting" label-position="top" @submit.prevent="submit">
        <el-form-item :label="T('Name')" prop="name" required>
          <el-input v-model="formData.name"></el-input>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { onMounted, reactive, watch, ref, onActivated, computed } from 'vue'
  import { deviceGroupList as list, deviceGroupCreate as create, deviceGroupUpdate as update, deviceGroupRemove as remove } from '@/api/client'
  import { ElMessage, type FormInstance } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, createLatestListLoader, type SortEvent } from '@/utils/serverSort.ts'
  import AppDialog from '@/components/ui/AppDialog.vue'

  interface DeviceGroupRow {
    id: number
    name: string
    type: number
  }

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    name: '',
    sort_by: "name", sort_order: "asc",
  })

  const sortFields = ["name"]
  const filterFields = computed(() => [
    { key: 'name', label: T('Name'), component: 'el-input' },
  ])
  const getList = createLatestListLoader(listQuery, listRes, list)
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, "name")
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const { selectedRows, bulkRemove: bulkDel } = useBulkRemove({
    removeApi: remove,
    getList,
    label: T('DeviceGroup'),
    onAfterRemove: undefined,
    selectionRef: undefined,
    getRemovePayload: undefined,
    warningMessage: T('DeletingDeviceGroupsWarning'),
  })

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const formVisible = ref(false)
  const form = ref<FormInstance>()
  const submitting = ref(false)
  const formData = reactive({
    id: 0,
    name: '',
    type: 1,
  })

  const toEdit = (row: DeviceGroupRow) => {
    formVisible.value = true
    formData.id = row.id
    formData.name = row.name
    formData.type = row.type
  }
  const toAdd = () => {
    formVisible.value = true
    formData.id = 0
    formData.name = ''
    formData.type = 1
  }
  const submit = async () => {
    if (submitting.value) return
    submitting.value = true
    try {
      if (!await form.value?.validate().catch(() => false)) return
      const api = formData.id ? update : create
      const res = await api({ ...formData }).catch(() => null)
      if (res?.code === 0) {
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      submitting.value = false
    }
  }

</script>
