<template>
  <div class="organizations" :aria-busy="listRes.loading">
    <page-header :title="T('OrganizationManagement')" :subtitle="T('OrganizationsHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="refreshList">
          {{ T('Refresh') }}
        </el-button>
        <el-button type="primary" @click="openCreate">{{ T('OrganizationsCreate') }}</el-button>
      </template>
    </page-header>

    <page-section>
      <div v-if="listRes.error" class="organizations__error">
        <el-alert
            :type="listRes.list.length ? 'warning' : 'error'"
            :closable="false"
            show-icon
            role="alert"
            :title="listErrorTitle"
            :description="listErrorDetail"
        />
        <el-button text native-type="button" @click="getList">{{ T('Retry') }}</el-button>
      </div>

      <data-table
          v-show="!listRes.error || listRes.list.length > 0"
          table-id="admin.organizations"
          :data="listRes.list"
          :loading="listRes.loading"
          row-key="id"
          :columns="columns"
      >
        <template #name="{ row }">
          <cell-text :text="row.name || '—'" />
        </template>
        <template #id="{ row }">
          <cell-text :text="organizationRowIdLabel(row.id)" />
        </template>
        <template #status="{ row }">
          <el-tag :type="organizationStatusTagType(row.status)">
            <cell-text :text="T(organizationStatusLabelKey(row.status))" />
          </el-tag>
        </template>
        <template #seatLimit="{ row }">
          <cell-text :text="organizationSeatLimitText(row.seat_limit, T)" />
        </template>
        <template #createdAt="{ row }">
          <cell-text :text="formatTime(row.created_at)" />
        </template>
        <template #updatedAt="{ row }">
          <cell-text :text="formatTime(row.updated_at)" />
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="organizationRowActions(row)" />
        </template>
        <template #empty>
          <empty-state
              :title="T('OrganizationsEmptyTitle')"
              :description="T('OrganizationsEmptyHelp')"
          >
            <template #actions>
              <el-button type="primary" @click="openCreate">{{ T('OrganizationsCreate') }}</el-button>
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
        v-model="formDialog.visible"
        :title="formDialogTitle"
        width="560"
        :loading="formDialog.loadingDetail || formDialog.submitting"
    >
      <div v-if="formDialog.loadingDetail" class="organizations__state" role="status" aria-live="polite">
        <loading-state :title="T('TableLoading')" />
      </div>
      <div v-else-if="formDialog.notFound" class="organizations__state" role="alert">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrganizationsNotFound')"
        />
        <div class="organizations__state-actions">
          <el-button :disabled="formDialog.submitting" @click="closeForm">{{ T('Cancel') }}</el-button>
          <el-button @click="loadEditDetail">{{ T('Retry') }}</el-button>
        </div>
      </div>
      <div v-else-if="formDialog.detailErrorKey" class="organizations__state">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrganizationsDetailLoadFailed')"
            :description="T(formDialog.detailErrorKey)"
        />
        <div class="organizations__state-actions">
          <el-button :disabled="formDialog.submitting" @click="closeForm">{{ T('Cancel') }}</el-button>
          <el-button @click="loadEditDetail">{{ T('Retry') }}</el-button>
        </div>
      </div>
      <el-form v-else class="organizations__form" label-position="top" @submit.prevent="submitForm">
        <el-form-item
            class="is-required"
            :label="T('OrganizationsName')"
            prop="name"
            :error="nameErrorText || undefined"
        >
          <el-input
              v-model="formDialog.name"
              autocomplete="off"
              :disabled="formDialog.submitting"
              @blur="formDialog.showValidation = true"
          />
          <p class="organizations__hint">{{ T('OrganizationsNameHelp') }}</p>
        </el-form-item>
        <el-form-item
            class="is-required"
            :label="T('OrganizationsSeatLimit')"
            prop="seat_limit"
            :error="seatLimitErrorText || undefined"
        >
          <el-input
              v-model="formDialog.seat_limit"
              inputmode="numeric"
              autocomplete="off"
              :disabled="formDialog.submitting"
              @blur="formDialog.showValidation = true"
          />
          <p class="organizations__hint">{{ T('OrganizationsSeatLimitHelp') }}</p>
        </el-form-item>
        <el-alert
            v-if="formDialog.errorKey"
            class="organizations__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(formDialog.errorKey)"
        />
      </el-form>
      <template #footer>
        <el-button :disabled="formDialog.submitting" @click="closeForm">{{ T('Cancel') }}</el-button>
        <el-button
            type="primary"
            :loading="formDialog.submitting"
            :disabled="!formReady || formDialog.submitting"
            @click="submitForm"
        >
          {{ T(formDialog.mode === 'edit' ? 'Save' : 'Create') }}
        </el-button>
      </template>
    </app-dialog>

    <app-dialog
        v-model="disableDialog.visible"
        :title="T('OrganizationsDisableTitle')"
        width="520"
        :loading="disableDialog.submitting"
        danger
    >
      <div class="organizations__dialog-body">
        <p class="organizations__dialog-text">
          {{ T('OrganizationsDisableConfirm', { name: displayTargetName(disableDialog.name, disableDialog.id), id: disableDialog.id }) }}
        </p>
        <el-alert
            class="organizations__alert"
            type="warning"
            :closable="false"
            show-icon
            :title="T('OrganizationsDefaultOrgWarning')"
        />
        <el-alert
            v-if="disableDialog.errorKey"
            class="organizations__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(disableDialog.errorKey)"
        />
      </div>
      <template #footer>
        <el-button :disabled="disableDialog.submitting" @click="disableDialog.visible = false">{{ T('Cancel') }}</el-button>
        <el-button
            type="danger"
            :loading="disableDialog.submitting"
            :disabled="disableDialog.submitting"
            @click="submitDisable"
        >
          {{ T('OrganizationsDisableAction') }}
        </el-button>
      </template>
    </app-dialog>

    <app-dialog
        v-model="enableDialog.visible"
        :title="T('OrganizationsEnableTitle')"
        width="520"
        :loading="enableDialog.submitting"
    >
      <div class="organizations__dialog-body">
        <p class="organizations__dialog-text">
          {{ T('OrganizationsEnableConfirm', { name: displayTargetName(enableDialog.name, enableDialog.id), id: enableDialog.id }) }}
        </p>
        <el-alert
            v-if="enableDialog.errorKey"
            class="organizations__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(enableDialog.errorKey)"
        />
      </div>
      <template #footer>
        <el-button :disabled="enableDialog.submitting" @click="enableDialog.visible = false">{{ T('Cancel') }}</el-button>
        <el-button
            type="primary"
            :loading="enableDialog.submitting"
            :disabled="enableDialog.submitting"
            @click="submitEnable"
        >
          {{ T('OrganizationsEnableAction') }}
        </el-button>
      </template>
    </app-dialog>

    <app-dialog
        v-model="deleteDialog.visible"
        :title="T('OrganizationsDeleteTitle')"
        width="520"
        :loading="deleteDialog.submitting"
        danger
    >
      <el-form class="organizations__form" label-position="top" @submit.prevent="submitDelete">
        <p class="organizations__dialog-text">
          {{ T('OrganizationsDeleteConfirm', { name: displayTargetName(deleteDialog.name, deleteDialog.id), id: deleteDialog.id }) }}
        </p>
        <el-form-item :label="T('OrganizationsDeleteTypeName', { name: displayTargetName(deleteDialog.name, deleteDialog.id) })">
          <el-input
              v-model="deleteDialog.typedName"
              autocomplete="off"
              :disabled="deleteDialog.submitting"
          />
        </el-form-item>
        <el-alert
            v-if="deleteDialog.errorKey"
            class="organizations__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(deleteDialog.errorKey)"
        />
      </el-form>
      <template #footer>
        <el-button :disabled="deleteDialog.submitting" @click="deleteDialog.visible = false">{{ T('Cancel') }}</el-button>
        <el-button
            type="danger"
            :loading="deleteDialog.submitting"
            :disabled="deleteDialog.submitting || !deleteConfirmMatch"
            @click="submitDelete"
        >
          {{ T('OrganizationsDeleteAction') }}
        </el-button>
      </template>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { computed, onMounted, reactive, ref, watch } from 'vue'
  import { useRoute, useRouter } from 'vue-router'
  import { Refresh } from '@element-plus/icons-vue'
  import { ElMessage } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import {
    organizationCreate,
    organizationDelete,
    organizationDetail,
    organizationDisable,
    organizationList,
    organizationUpdate,
  } from '@/api/client'
  import type { Organization } from '@/types/api'
  import { createLatestListLoader, type ListState } from '@/utils/serverSort.ts'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import { loadOrganizations } from '@/views/org/composables/useOrgContextSync'
  import { parseOrgId } from '@/utils/orgContext'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import EmptyState from '@/components/ui/EmptyState.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import {
    ORGANIZATION_ACTION_LABEL_KEYS,
    ORGANIZATION_MANAGEMENT_FALLBACK,
    ORGANIZATION_STATUS_DISABLED,
    ORGANIZATION_STATUS_ENABLED,
    buildOrganizationCreatePayload,
    buildOrganizationUpdatePayload,
    createDefaultOrganizationForm,
    isOrganizationNotFoundError,
    normalizeOrganizationName,
    normalizeOrganizationRows,
    organizationDeleteNameMatches,
    organizationListRouteQuery,
    organizationManagementErrorKey,
    organizationNameErrorKey,
    organizationResponseMatches,
    organizationRowActionIds,
    organizationRowId,
    organizationRowIdLabel,
    organizationSeatLimitErrorKey,
    organizationSeatLimitText,
    organizationStatusLabelKey,
    organizationStatusTagType,
    readOrganizationListContext,
    type OrganizationFormState,
    type OrganizationRow,
    type OrganizationUpdateBaseline,
  } from './organizationAdmin'

  interface OrganizationFormDialog {
    visible: boolean
    mode: 'create' | 'edit'
    id: number
    name: string
    seat_limit: string
    loadingDetail: boolean
    detailErrorKey: string
    notFound: boolean
    submitting: boolean
    errorKey: string
    showValidation: boolean
    baseline: OrganizationUpdateBaseline | null
  }

  const route = useRoute()
  const router = useRouter()
  const orgStore = useOrgStore()
  const display = useDisplayTime()

  const context = readOrganizationListContext(route.query)
  const listQuery = reactive({
    page: context.page,
    page_size: context.page_size,
  })
  const listRes = reactive<ListState<OrganizationRow>>({
    list: [],
    total: 0,
    loading: false,
    refreshing: false,
    error: false,
  })
  const listErrorKey = ref('')
  const pendingRowIds = reactive(new Set<number>())

  const getList = createLatestListLoader<OrganizationRow, OrganizationRow>(
    listQuery,
    listRes,
    async params => {
      try {
        const res = await organizationList({
          page: Number(params.page),
          page_size: Number(params.page_size),
        }, { skipErrorMessage: true, skipAuthRedirect: true })
        listErrorKey.value = ''
        return res
      } catch (error) {
        listErrorKey.value = organizationManagementErrorKey(error)
        throw error
      }
    },
    rows => normalizeOrganizationRows(rows),
  )

  const listErrorTitle = computed(() =>
    listRes.list.length ? T('OrganizationsRefreshFailed') : T('OrganizationsLoadFailed'))
  const listErrorDetail = computed(() =>
    T(listErrorKey.value || ORGANIZATION_MANAGEMENT_FALLBACK))
  const formatTime = (value: unknown): string => display.formatDateTime(value, { fallback: '—' })
  const columns = computed(() => [
    { prop: 'name', label: T('Name'), type: 'text', slot: 'name' },
    { prop: 'id', label: T('Id'), type: 'text', slot: 'id' },
    { prop: 'status', label: T('Status'), type: 'status', slot: 'status' },
    { prop: 'seat_limit', label: T('OrganizationsSeatLimit'), type: 'text', slot: 'seatLimit' },
    { prop: 'created_at', label: T('CreatedAt'), type: 'date', slot: 'createdAt' },
    { prop: 'updated_at', label: T('UpdatedAt'), type: 'date', slot: 'updatedAt' },
    { label: T('Actions'), type: 'actions', slot: 'rowActions' },
  ])

  const syncRouteQuery = (): void => {
    const next = organizationListRouteQuery(listQuery)
    const current = readOrganizationListContext(route.query)
    if (next.page === String(current.page) && next.page_size === String(current.page_size) &&
        !Object.prototype.hasOwnProperty.call(route.query, 'org_id')) return
    void router.replace({ name: 'OrganizationList', query: next })
  }
  const refreshList = (): Promise<void> => getList()
  const handlerQuery = (): void => {
    if (listQuery.page === 1) void getList()
    else listQuery.page = 1
    syncRouteQuery()
  }

  onMounted(() => { void getList() })
  watch(() => listQuery.page, () => {
    syncRouteQuery()
    void getList()
  })
  watch(() => listQuery.page_size, handlerQuery)

  const refreshAfterMutation = async (): Promise<void> => {
    await Promise.all([getList(), loadOrganizations(true)])
  }

  const displayTargetName = (name: string, id: number): string =>
    normalizeOrganizationName(name) || `#${id}`

  const formDialog = reactive<OrganizationFormDialog>({
    visible: false,
    mode: 'create',
    id: 0,
    name: '',
    seat_limit: '0',
    loadingDetail: false,
    detailErrorKey: '',
    notFound: false,
    submitting: false,
    errorKey: '',
    showValidation: false,
    baseline: null,
  })
  const formOriginal = ref<Organization | null>(null)
  let detailGeneration = 0

  const formDialogTitle = computed(() =>
    T(formDialog.mode === 'edit' ? 'OrganizationsEditTitle' : 'OrganizationsCreateTitle'))
  const nameErrorText = computed(() => {
    if (!formDialog.showValidation) return ''
    const key = organizationNameErrorKey(formDialog.name)
    return key ? T(key) : ''
  })
  const seatLimitErrorText = computed(() => {
    if (!formDialog.showValidation) return ''
    const key = organizationSeatLimitErrorKey(formDialog.seat_limit)
    return key ? T(key) : ''
  })
  const formReady = computed(() =>
    !formDialog.loadingDetail && !formDialog.notFound && !formDialog.detailErrorKey &&
    (formDialog.mode === 'create' || formDialog.baseline !== null))

  const resetFormDialog = (): void => {
    detailGeneration += 1
    const defaults = createDefaultOrganizationForm()
    formDialog.mode = 'create'
    formDialog.id = 0
    formDialog.name = defaults.name
    formDialog.seat_limit = defaults.seat_limit
    formDialog.loadingDetail = false
    formDialog.detailErrorKey = ''
    formDialog.notFound = false
    formDialog.submitting = false
    formDialog.errorKey = ''
    formDialog.showValidation = false
    formDialog.baseline = null
    formOriginal.value = null
  }

  const openCreate = (): void => {
    resetFormDialog()
    formDialog.visible = true
  }
  const openEdit = (row: OrganizationRow): void => {
    const id = organizationRowId(row)
    if (id === null) return
    resetFormDialog()
    formDialog.mode = 'edit'
    formDialog.id = id
    formDialog.visible = true
    void loadEditDetail()
  }
  const closeForm = (): void => {
    if (formDialog.submitting) return
    formDialog.visible = false
  }
  watch(() => formDialog.visible, visible => {
    if (visible) return
    detailGeneration += 1
    formDialog.loadingDetail = false
    formDialog.errorKey = ''
    formDialog.showValidation = false
  })

  const loadEditDetail = async (): Promise<void> => {
    if (formDialog.mode !== 'edit' || formDialog.id <= 0) return
    const id = formDialog.id
    const generation = ++detailGeneration
    formDialog.loadingDetail = true
    formDialog.detailErrorKey = ''
    formDialog.notFound = false
    formDialog.baseline = null
    formOriginal.value = null
    try {
      const res = await organizationDetail(id, { skipErrorMessage: true, skipAuthRedirect: true })
      if (generation !== detailGeneration || !formDialog.visible) return
      const organization = res?.data
      if (!organizationResponseMatches(organization, id)) {
        formDialog.detailErrorKey = ORGANIZATION_MANAGEMENT_FALLBACK
        return
      }
      const seatLimit = typeof organization.seat_limit === 'number' &&
        Number.isSafeInteger(organization.seat_limit) && organization.seat_limit >= 0
        ? organization.seat_limit
        : 0
      formOriginal.value = organization
      formDialog.name = organization.name ?? ''
      formDialog.seat_limit = String(seatLimit)
      formDialog.baseline = {
        name: organization.name ?? '',
        seat_limit: seatLimit,
      }
    } catch (error) {
      if (generation !== detailGeneration || !formDialog.visible) return
      if (isOrganizationNotFoundError(error)) {
        formDialog.notFound = true
        return
      }
      formDialog.detailErrorKey = organizationManagementErrorKey(error)
    } finally {
      if (generation === detailGeneration) formDialog.loadingDetail = false
    }
  }

  const applyOrganizationResponse = (data: unknown, id: number, fallback: Partial<Organization>): boolean => {
    const known = orgStore.organizations.find(entry => parseOrgId(entry.id) === id) ??
      listRes.list.find(entry => parseOrgId(entry.id) === id) ??
      formOriginal.value ??
      {}
    const snapshot = (organizationResponseMatches(data, id)
      ? data
      : { ...known, ...fallback, id }) as Organization
    return orgStore.applyOrganizationSnapshot(snapshot)
  }

  const submitForm = async (): Promise<void> => {
    if (formDialog.submitting || !formReady.value) return
    formDialog.showValidation = true
    formDialog.errorKey = ''
    if (organizationNameErrorKey(formDialog.name) || organizationSeatLimitErrorKey(formDialog.seat_limit)) return
    const formState: OrganizationFormState = {
      name: formDialog.name,
      seat_limit: formDialog.seat_limit,
    }
    formDialog.submitting = true
    let pendingId: number | null = null
    try {
      if (formDialog.mode === 'edit') {
        const id = formDialog.id
        const baseline = formDialog.baseline
        if (baseline === null || id <= 0) return
        const payload = buildOrganizationUpdatePayload(id, baseline, formState)
        if (!payload) {
          ElMessage.info(T('OrganizationsNoChanges'))
          return
        }
        pendingId = id
        pendingRowIds.add(id)
        const res = await organizationUpdate(payload, { skipErrorMessage: true, skipAuthRedirect: true })
        if (res?.code !== 0) {
          formDialog.errorKey = organizationManagementErrorKey(res)
          return
        }
        applyOrganizationResponse(res?.data, id, {
          name: payload.name ?? baseline.name,
          seat_limit: payload.seat_limit ?? baseline.seat_limit,
        })
        formDialog.visible = false
        ElMessage.success(T('OrganizationsSaveSuccess'))
        await refreshAfterMutation()
      } else {
        const payload = buildOrganizationCreatePayload(formState)
        if (!payload) return
        const res = await organizationCreate(payload, { skipErrorMessage: true, skipAuthRedirect: true })
        if (res?.code !== 0) {
          formDialog.errorKey = organizationManagementErrorKey(res)
          return
        }
        if (res?.data && parseOrgId(res.data.id) !== null) orgStore.applyOrganizationSnapshot(res.data)
        formDialog.visible = false
        ElMessage.success(T('OrganizationsCreateSuccess'))
        await refreshAfterMutation()
      }
    } catch (error) {
      formDialog.errorKey = organizationManagementErrorKey(error)
    } finally {
      formDialog.submitting = false
      if (pendingId !== null) pendingRowIds.delete(pendingId)
    }
  }

  const disableDialog = reactive({
    visible: false,
    id: 0,
    name: '',
    submitting: false,
    errorKey: '',
  })
  const openDisable = (row: OrganizationRow): void => {
    const id = organizationRowId(row)
    if (id === null || row.status !== ORGANIZATION_STATUS_ENABLED) return
    disableDialog.id = id
    disableDialog.name = normalizeOrganizationName(row.name)
    disableDialog.submitting = false
    disableDialog.errorKey = ''
    disableDialog.visible = true
  }
  const submitDisable = async (): Promise<void> => {
    if (disableDialog.submitting) return
    const id = disableDialog.id
    if (parseOrgId(id) === null) return
    disableDialog.errorKey = ''
    disableDialog.submitting = true
    pendingRowIds.add(id)
    try {
      const res = await organizationDisable({ id }, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        disableDialog.errorKey = organizationManagementErrorKey(res)
        return
      }
      const cleared = applyOrganizationResponse(res?.data, id, { status: ORGANIZATION_STATUS_DISABLED })
      disableDialog.visible = false
      ElMessage.success(T('OrganizationsDisableSuccess'))
      if (cleared) ElMessage.info(T('OrganizationsSelectionCleared'))
      await refreshAfterMutation()
    } catch (error) {
      disableDialog.errorKey = organizationManagementErrorKey(error)
    } finally {
      disableDialog.submitting = false
      pendingRowIds.delete(id)
    }
  }

  const enableDialog = reactive({
    visible: false,
    id: 0,
    name: '',
    submitting: false,
    errorKey: '',
  })
  const openEnable = (row: OrganizationRow): void => {
    const id = organizationRowId(row)
    if (id === null || row.status !== ORGANIZATION_STATUS_DISABLED) return
    enableDialog.id = id
    enableDialog.name = normalizeOrganizationName(row.name)
    enableDialog.submitting = false
    enableDialog.errorKey = ''
    enableDialog.visible = true
  }
  const submitEnable = async (): Promise<void> => {
    if (enableDialog.submitting) return
    const id = enableDialog.id
    if (parseOrgId(id) === null) return
    enableDialog.errorKey = ''
    enableDialog.submitting = true
    pendingRowIds.add(id)
    try {
      const res = await organizationUpdate({ id, status: 1 }, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        enableDialog.errorKey = organizationManagementErrorKey(res)
        return
      }
      const cleared = applyOrganizationResponse(res?.data, id, { status: ORGANIZATION_STATUS_ENABLED })
      enableDialog.visible = false
      ElMessage.success(T('OrganizationsEnableSuccess'))
      if (cleared) ElMessage.info(T('OrganizationsSelectionCleared'))
      await refreshAfterMutation()
    } catch (error) {
      enableDialog.errorKey = organizationManagementErrorKey(error)
    } finally {
      enableDialog.submitting = false
      pendingRowIds.delete(id)
    }
  }

  const deleteDialog = reactive({
    visible: false,
    id: 0,
    name: '',
    typedName: '',
    submitting: false,
    errorKey: '',
  })
  const deleteConfirmMatch = computed(() =>
    organizationDeleteNameMatches(deleteDialog.name, deleteDialog.typedName))
  const openDelete = (row: OrganizationRow): void => {
    const id = organizationRowId(row)
    if (id === null || row.status !== ORGANIZATION_STATUS_DISABLED) return
    deleteDialog.id = id
    deleteDialog.name = normalizeOrganizationName(row.name)
    deleteDialog.typedName = ''
    deleteDialog.submitting = false
    deleteDialog.errorKey = ''
    deleteDialog.visible = true
  }
  const submitDelete = async (): Promise<void> => {
    if (deleteDialog.submitting || !deleteConfirmMatch.value) return
    const id = deleteDialog.id
    if (parseOrgId(id) === null) return
    deleteDialog.errorKey = ''
    deleteDialog.submitting = true
    pendingRowIds.add(id)
    try {
      const res = await organizationDelete({ id }, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        deleteDialog.errorKey = organizationManagementErrorKey(res)
        return
      }
      const cleared = orgStore.removeOrganization(id)
      deleteDialog.visible = false
      ElMessage.success(T('OrganizationsDeleteSuccess'))
      if (cleared) ElMessage.info(T('OrganizationsSelectionCleared'))
      await refreshAfterMutation()
    } catch (error) {
      deleteDialog.errorKey = organizationManagementErrorKey(error)
    } finally {
      deleteDialog.submitting = false
      pendingRowIds.delete(id)
    }
  }

  const organizationRowActions = (row: OrganizationRow) => {
    const id = organizationRowId(row)
    const pending = id !== null && pendingRowIds.has(id)
    const disabled = id === null || pending
    return organizationRowActionIds(row).map(action => ({
      id: action,
      label: T(ORGANIZATION_ACTION_LABEL_KEYS[action]),
      disabled,
      danger: action === 'disable' || action === 'delete',
      run: () => {
        if (action === 'edit') openEdit(row)
        else if (action === 'disable') openDisable(row)
        else if (action === 'enable') openEnable(row)
        else if (action === 'delete') openDelete(row)
      },
    }))
  }
</script>

<style scoped lang="scss">
.organizations {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.organizations__error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  min-width: 0;
}

.organizations__error :deep(.el-alert) {
  flex: 1 1 320px;
  min-width: 0;
}

.organizations__state {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-3);
  min-width: 0;
}

.organizations__state-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.organizations__form,
.organizations__dialog-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  min-width: 0;
}

.organizations__dialog-text {
  margin: 0;
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.organizations__hint {
  width: 100%;
  margin: var(--space-1) 0 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.organizations__alert {
  margin-bottom: var(--space-1);
}
</style>
