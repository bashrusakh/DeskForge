<template>
  <div class="org-device-groups" :aria-busy="listRes.loading">
    <page-header :title="T('OrgDeviceGroups')" :subtitle="T('OrgDeviceGroupsHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="getList">
          {{ T('Refresh') }}
        </el-button>
        <el-button v-if="canManageGroups" type="primary" @click="openCreate">{{ T('Create') }}</el-button>
      </template>
    </page-header>

    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery" />

      <div v-if="listRes.error" class="org-device-groups__error">
        <el-alert
            :type="listRes.list.length ? 'warning' : 'error'"
            :closable="false"
            show-icon
            role="alert"
            :title="listErrorTitle"
            :description="listErrorDetail"
        />
        <el-button text native-type="button" @click="getList">{{ T('Refresh') }}</el-button>
      </div>

      <data-table
          v-show="!listRes.error || listRes.list.length > 0"
          table-id="org.device-groups"
          :data="listRes.list"
          :loading="listRes.loading"
          :default-sort="defaultSort"
          row-key="id"
          :columns="columns"
          @sort-change="changeSort"
      >
        <template #createdAt="{ row }">
          <cell-text :text="formatTime(row.created_at)" />
        </template>
        <template #updatedAt="{ row }">
          <cell-text :text="formatTime(row.updated_at)" />
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="deviceGroupRowActions(row)" />
        </template>
        <template #empty>
          <empty-state
              :title="T('OrgDeviceGroupsEmptyTitle')"
              :description="T('OrgDeviceGroupsEmptyHelp')"
          >
            <template #actions>
              <el-button v-if="canManageGroups" type="primary" @click="openCreate">{{ T('Create') }}</el-button>
            </template>
          </empty-state>
        </template>
      </data-table>

      <template #footer>
        <span class="list-footer__count">
          {{ (listRes.loading && !listRes.refreshing) || (listRes.error && !listRes.list.length) ? '—' : T('RecordCount', { count: listRes.total }) }}
        </span>
        <el-pagination
            background
            layout="prev, pager, next, sizes, jumper"
            :page-sizes="[10, 20, 50, 100]"
            v-model:page-size="listQuery.page_size"
            v-model:current-page="listQuery.page"
            :total="listRes.total"
        />
      </template>
    </page-section>

    <app-dialog
        v-if="canManageGroups"
        v-model="formDialog.visible"
        :title="formDialogTitle"
        :loading="formDialog.submitting || formDialog.loadingDetail"
        :show-confirm="formReady"
        :confirm-text="T(formDialog.mode === 'edit' ? 'Save' : 'Create')"
        @confirm="submit"
    >
      <div v-if="formDialog.loadingDetail" class="org-device-groups__state" role="status" aria-live="polite">
        <loading-state :title="T('OrgDeviceGroupLoading')" />
      </div>
      <div v-else-if="formDialog.notFound" class="org-device-groups__state" role="alert">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrgDeviceGroupNotFound')"
        />
      </div>
      <div v-else-if="formDialog.detailErrorKey" class="org-device-groups__state">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrgDeviceGroupDetailLoadFailed')"
            :description="T(formDialog.detailErrorKey)"
        />
        <el-button @click="loadEditDetail">{{ T('Retry') }}</el-button>
      </div>
      <el-form v-else class="org-device-groups__form" label-position="top" @submit.prevent="submit">
        <el-form-item
            class="is-required"
            :label="T('Name')"
            prop="name"
            :error="nameErrorText || undefined"
        >
          <el-input
              v-model="formDialog.name"
              autocomplete="off"
              :disabled="formDialog.submitting"
              @blur="formDialog.showValidation = true"
          />
        </el-form-item>
        <el-alert
            v-if="formDialog.errorKey"
            class="org-device-groups__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(formDialog.errorKey)"
        />
      </el-form>
    </app-dialog>

    <app-dialog
        v-if="canManageGroups"
        v-model="deleteDialog.visible"
        :title="T('OrgDeviceGroupDeleteTitle')"
        :loading="deleteDialog.submitting"
        danger
        :confirm-text="T('Delete')"
        @confirm="submitDelete"
    >
      <div class="org-device-groups__dialog-body">
        <p class="org-device-groups__dialog-text">
          {{ T('OrgDeviceGroupDeleteConfirm', { name: deleteDialog.name || `#${deleteDialog.id}` }) }}
        </p>
        <p class="org-device-groups__dialog-text">{{ T('OrgDeviceGroupDeleteHelp') }}</p>
        <el-alert
            v-if="deleteDialog.errorKey"
            class="org-device-groups__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(deleteDialog.errorKey)"
        />
      </div>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { computed, onMounted, reactive, ref, watch } from 'vue'
  import { Refresh } from '@element-plus/icons-vue'
  import { ElMessage } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import {
    orgDeviceGroupCreate,
    orgDeviceGroupDelete,
    orgDeviceGroupDetail,
    orgDeviceGroupList,
    orgDeviceGroupUpdate,
  } from '@/api/client'
  import type { OrgDeviceGroup } from '@/types/api'
  import { applyServerSort, createLatestListLoader, sortableColumn, type ListState, type SortEvent } from '@/utils/serverSort.ts'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import CellText from '@/components/ui/CellText.vue'
  import EmptyState from '@/components/ui/EmptyState.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import { ORG_PERMISSION } from '@/utils/orgPermissions'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import {
    buildOrgDeviceGroupCreatePayload,
    buildOrgDeviceGroupDeletePayload,
    buildOrgDeviceGroupUpdatePayload,
    isOrgDeviceGroupNotFoundError,
    parseOrgDeviceGroupId,
    validateOrgDeviceGroupName,
  } from './orgDevices'

  interface DeviceGroupFormDialog {
    visible: boolean
    mode: 'create' | 'edit'
    id: number
    name: string
    loadingDetail: boolean
    detailErrorKey: string
    notFound: boolean
    submitting: boolean
    errorKey: string
    showValidation: boolean
  }

  const orgStore = useOrgStore()
  const display = useDisplayTime()

  const listQuery = reactive({
    page: 1,
    page_size: 10,
    name: '',
    sort_by: 'name',
    sort_order: 'asc',
  })
  const listRes = reactive<ListState<OrgDeviceGroup>>({
    list: [],
    total: 0,
    loading: false,
    error: false,
  })
  const listErrorKey = ref('')
  const canManageGroups = computed(() => orgStore.can(ORG_PERMISSION.groupsManage))

  const getList = createLatestListLoader<OrgDeviceGroup, OrgDeviceGroup>(
    listQuery,
    listRes,
    async params => {
      try {
        const res = await orgDeviceGroupList({
          page: Number(params.page),
          page_size: Number(params.page_size),
          name: typeof params.name === 'string' ? params.name : '',
          sort_by: typeof params.sort_by === 'string' && params.sort_by ? params.sort_by : 'name',
          sort_order: params.sort_order === 'desc' ? 'desc' : 'asc',
        }, { skipErrorMessage: true, skipAuthRedirect: true })
        listErrorKey.value = ''
        return res
      } catch (error) {
        const key = orgErrorKey(error, orgStore.license)
        listErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgDeviceGroupsLoadFailed' : key
        throw error
      }
    },
    rows => rows.map(row => ({ ...row })),
  )

  const defaultSort = computed<{ prop?: string; order?: 'ascending' | 'descending' }>(() => ({
    prop: 'name',
    order: listQuery.sort_order === 'desc' ? 'descending' : 'ascending',
  }))
  const sortFields = ['name']
  const filterFields = computed(() => [
    { key: 'name', label: T('Name'), component: 'el-input' },
  ])
  const columns = computed(() => {
    const list: Array<{ prop?: string; label: string; type?: string; slot?: string }> = [
      { prop: 'name', label: T('Name'), type: 'text' },
      { prop: 'created_at', label: T('CreatedAt'), type: 'date', slot: 'createdAt' },
      { prop: 'updated_at', label: T('UpdatedAt'), type: 'date', slot: 'updatedAt' },
    ].map(column => sortableColumn(column, sortFields))
    if (canManageGroups.value) {
      list.push({ label: T('Actions'), type: 'actions', slot: 'rowActions' })
    }
    return list
  })

  const formatTime = (value: unknown): string => display.formatDateTime(value, { fallback: '—' })
  const listErrorTitle = computed(() =>
    listRes.list.length ? T('OrgRefreshFailedPrevious') : T('OrgDeviceGroupsLoadFailed'))
  const listErrorDetail = computed(() => {
    const key = listErrorKey.value
    return key && key !== 'OrgDeviceGroupsLoadFailed' ? T(key) : ''
  })

  const handlerQuery = (): void => {
    if (listQuery.page === 1) {
      void getList()
    } else {
      listQuery.page = 1
    }
  }
  const changeSort = (event: SortEvent | null | undefined): void => {
    applyServerSort(listQuery, event, sortFields, handlerQuery, 'name', 'asc')
  }

  const formDialog = reactive<DeviceGroupFormDialog>({
    visible: false,
    mode: 'create',
    id: 0,
    name: '',
    loadingDetail: false,
    detailErrorKey: '',
    notFound: false,
    submitting: false,
    errorKey: '',
    showValidation: false,
  })
  const formDialogTitle = computed(() =>
    T(formDialog.mode === 'edit' ? 'OrgDeviceGroupEditTitle' : 'OrgDeviceGroupCreateTitle'))
  const nameValidation = computed(() => validateOrgDeviceGroupName(
    formDialog.name,
    listRes.list,
    formDialog.mode === 'edit' ? formDialog.id : 0,
  ))
  const nameErrorText = computed(() =>
    formDialog.showValidation && !nameValidation.value.ok ? T(nameValidation.value.errorKey) : '')
  const formReady = computed(() =>
    !formDialog.loadingDetail && !formDialog.notFound && !formDialog.detailErrorKey)

  let detailGeneration = 0
  const loadEditDetail = async (): Promise<void> => {
    if (formDialog.mode !== 'edit' || formDialog.id <= 0) return
    const id = formDialog.id
    const current = ++detailGeneration
    formDialog.loadingDetail = true
    formDialog.detailErrorKey = ''
    formDialog.notFound = false
    try {
      const res = await orgDeviceGroupDetail(id, { skipErrorMessage: true, skipAuthRedirect: true })
      if (current !== detailGeneration || !formDialog.visible) return
      const group = res?.data
      if (!group || group.id !== id) {
        formDialog.detailErrorKey = ORG_ERROR_FALLBACK
        return
      }
      formDialog.name = group.name ?? ''
    } catch (error) {
      if (current !== detailGeneration || !formDialog.visible) return
      if (isOrgDeviceGroupNotFoundError(error)) {
        formDialog.notFound = true
        return
      }
      formDialog.detailErrorKey = orgErrorKey(error, orgStore.license)
    } finally {
      if (current === detailGeneration) formDialog.loadingDetail = false
    }
  }

  const openCreate = (): void => {
    if (!canManageGroups.value) return
    detailGeneration += 1
    formDialog.mode = 'create'
    formDialog.id = 0
    formDialog.name = ''
    formDialog.loadingDetail = false
    formDialog.detailErrorKey = ''
    formDialog.notFound = false
    formDialog.submitting = false
    formDialog.errorKey = ''
    formDialog.showValidation = false
    formDialog.visible = true
  }
  const openEdit = (row: OrgDeviceGroup): void => {
    if (!canManageGroups.value) return
    const id = parseOrgDeviceGroupId(row.id)
    if (id === null) return
    formDialog.mode = 'edit'
    formDialog.id = id
    formDialog.name = ''
    formDialog.loadingDetail = true
    formDialog.detailErrorKey = ''
    formDialog.notFound = false
    formDialog.submitting = false
    formDialog.errorKey = ''
    formDialog.showValidation = false
    formDialog.visible = true
    void loadEditDetail()
  }

  watch(() => formDialog.visible, visible => {
    if (visible) return
    detailGeneration += 1
    formDialog.mode = 'create'
    formDialog.id = 0
    formDialog.name = ''
    formDialog.loadingDetail = false
    formDialog.detailErrorKey = ''
    formDialog.notFound = false
    formDialog.errorKey = ''
    formDialog.showValidation = false
  })

  const submit = async (): Promise<void> => {
    if (!canManageGroups.value || formDialog.submitting || formDialog.loadingDetail || !formReady.value) return
    formDialog.showValidation = true
    formDialog.errorKey = ''
    const validation = validateOrgDeviceGroupName(
      formDialog.name,
      listRes.list,
      formDialog.mode === 'edit' ? formDialog.id : 0,
    )
    if (!validation.ok) return
    formDialog.submitting = true
    try {
      if (formDialog.mode === 'edit') {
        const payload = buildOrgDeviceGroupUpdatePayload(formDialog.id, validation.name)
        if (!payload) return
        const res = await orgDeviceGroupUpdate(payload, { skipErrorMessage: true, skipAuthRedirect: true })
        if (res?.code !== 0) {
          formDialog.errorKey = ORG_ERROR_FALLBACK
          return
        }
      } else {
        const payload = buildOrgDeviceGroupCreatePayload(validation.name)
        if (!payload) return
        const res = await orgDeviceGroupCreate(payload, { skipErrorMessage: true, skipAuthRedirect: true })
        if (res?.code !== 0) {
          formDialog.errorKey = ORG_ERROR_FALLBACK
          return
        }
      }
      formDialog.visible = false
      ElMessage.success(T('OperationSuccess'))
      orgStore.invalidateMutationCaches()
      await getList()
    } catch (error) {
      formDialog.errorKey = orgErrorKey(error, orgStore.license)
    } finally {
      formDialog.submitting = false
    }
  }

  const deleteDialog = reactive({
    visible: false,
    id: 0,
    name: '',
    submitting: false,
    errorKey: '',
  })
  const openDelete = (row: OrgDeviceGroup): void => {
    if (!canManageGroups.value) return
    const id = parseOrgDeviceGroupId(row.id)
    if (id === null) return
    deleteDialog.id = id
    deleteDialog.name = typeof row.name === 'string' ? row.name : ''
    deleteDialog.submitting = false
    deleteDialog.errorKey = ''
    deleteDialog.visible = true
  }
  const submitDelete = async (): Promise<void> => {
    if (!canManageGroups.value || deleteDialog.submitting) return
    deleteDialog.errorKey = ''
    const payload = buildOrgDeviceGroupDeletePayload(deleteDialog.id, deleteDialog.name)
    if (!payload) return
    deleteDialog.submitting = true
    try {
      const res = await orgDeviceGroupDelete(payload, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        deleteDialog.errorKey = ORG_ERROR_FALLBACK
        return
      }
      deleteDialog.visible = false
      ElMessage.success(T('OperationSuccess'))
      orgStore.invalidateMutationCaches()
      await getList()
    } catch (error) {
      deleteDialog.errorKey = orgErrorKey(error, orgStore.license)
    } finally {
      deleteDialog.submitting = false
    }
  }
  watch(() => deleteDialog.visible, visible => {
    if (!visible) deleteDialog.errorKey = ''
  })

  const deviceGroupRowActions = (row: OrgDeviceGroup) => {
    if (!canManageGroups.value) return []
    const id = parseOrgDeviceGroupId(row.id)
    return [
      { id: 'edit', label: T('Edit'), run: () => openEdit(row), disabled: id === null },
      { id: 'delete', label: T('Delete'), run: () => openDelete(row), disabled: id === null, danger: true },
    ]
  }

  onMounted(() => { void getList() })
  watch(() => listQuery.page, () => { void getList() })
  watch(() => listQuery.page_size, handlerQuery)
</script>

<style scoped lang="scss">
.org-device-groups {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-device-groups__error {
  display: flex;
  flex-wrap: wrap;
  align-items: flex-start;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  min-width: 0;
}

.org-device-groups__state {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-3);
  min-width: 0;
}

.org-device-groups__form,
.org-device-groups__dialog-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.org-device-groups__dialog-text {
  margin: 0;
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-device-groups__alert {
  margin-bottom: var(--space-1);
}
</style>
