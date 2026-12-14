<template>
  <div class="security-page">
    <page-header
        :title="T('Group')"
        :subtitle="T('UserGroupsHelp')"
    >
      <template #actions>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section class="list-query" :title="T('Filters')">
      <el-form inline label-position="top" @submit.prevent="handlerQuery">
        <el-form-item :label="T('Name')">
          <el-input v-model="listQuery.name" clearable/>
        </el-form-item>
        <el-form-item>
          <el-button native-type="submit" type="primary">{{ T('Filter') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" :title="T('Group')" :subtitle="T('RecordCount', { count: listRes.total })">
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
            { prop: 'name', label: T('Name'), align: 'left' },
            { label: T('Type'), align: 'center', slot: 'type' },
            { prop: 'created_at', label: T('CreatedAt'), align: 'center' },
            { prop: 'updated_at', label: T('UpdatedAt'), align: 'center' },
            { label: T('Actions'), align: 'left', width: 100, slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #type="{ row }">
          <span v-if="row.type === 1">{{ T('CommonGroup') }}</span>
          <span v-else>{{ T('SharedGroup') }}</span>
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
        :loading="submitting"
        :title="!formData.id ? T('Create') : T('Update')"
        width="480"
        :confirm-text="T(formData.id ? 'Save' : 'Create')"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" :disabled="submitting" label-position="top">
        <el-form-item :label="T('Name')" prop="name" required>
          <el-input v-model="formData.name"></el-input>
        </el-form-item>
        <el-form-item :label="T('Type')" prop="type" required>
          <el-radio-group v-model="formData.type" class="group-type-options">
            <el-radio v-for="item in groupTypes" :key="item.value" :value="item.value" style="display: block">
              {{ item.label }}
              <span class="group-type-note">{{ item.note }}</span>
            </el-radio>
          </el-radio-group>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup>
  import { onMounted, reactive, watch, ref, onActivated } from 'vue'
  import { list, create, update, detail, remove } from '@/api/group'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { T } from '@/utils/i18n'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, createLatestListLoader } from '@/utils/serverSort.mjs'
  import AppDialog from '@/components/ui/AppDialog.vue'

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
  const getList = createLatestListLoader(listQuery, listRes, list)
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, "name")
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await remove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      selectedRows.value = selectedRows.value.filter(r => r.id !== row.id)
      getList()
    }
  }

  const selectedRows = ref([])

  const bulkDel = async () => {
    if (!selectedRows.value.length) return
    const count = selectedRows.value.length
    const cf = await ElMessageBox.confirm(
      T('Confirm?', { param: `${T('Delete')} (${count})` }),
      { confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning' }
    ).catch(_ => false)
    if (!cf) return
    const results = await Promise.all(
      selectedRows.value.map(r => remove({ id: r.id }).catch(() => false))
    )
    const ok = results.filter(Boolean).length
    selectedRows.value = []
    if (ok) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const groupTypes = [
    { label: T('CommonGroup'), value: 1, note: T('CommonGroupNote') },
    { label: T('SharedGroup'), value: 2, note: T('SharedGroupNote') },
  ]
  const formVisible = ref(false)
  const form = ref(null)
  const submitting = ref(false)
  const formData = reactive({
    id: 0,
    name: '',
    type: 1,
  })

  const toEdit = (row) => {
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
      const res = await api({ ...formData }).catch(() => false)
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

<style scoped lang="scss">
.group-type-options { display: flex; flex-direction: column; align-items: flex-start; gap: 12px; }
.group-type-options :deep(.el-radio) { height: auto; margin-right: 0; white-space: normal; }
.group-type-note { display: block; color: var(--color-muted); font-size: 12px; }
.security-page {
  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}
</style>
