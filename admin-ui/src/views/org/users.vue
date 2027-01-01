<template>
  <div class="org-users" :aria-busy="listRes.loading">
    <page-header :title="T('OrgUsers')" :subtitle="T('OrgUsersHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="refreshAll">
          {{ T('Refresh') }}
        </el-button>
        <router-link v-if="canAddMember" :to="addLocation" custom v-slot="{ href }">
          <el-button type="primary" tag="a" :href="href" @click.prevent="toAdd">{{ T('OrgUsersAddMember') }}</el-button>
        </router-link>
      </template>
    </page-header>

    <div class="org-users__protections">
      <span class="org-users__protections-label">{{ T('OrgUserListProtectionTitle') }}</span>
      <info-hint :label="T('OrgUserListProtectionTitle')">
        <span>{{ T('OrgUserListProtectionHint') }}</span>
      </info-hint>
    </div>

    <el-alert
        v-if="!hasUserMutations"
        class="org-users__alert"
        type="info"
        :closable="false"
        show-icon
        role="status"
        :title="T('OrgUsersReadOnlyNotice')"
    />

    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery" />

      <div v-if="groupDirectory.loading || groupDirectory.error" class="org-users__directory">
        <el-alert
            v-if="groupDirectory.error"
            class="org-users__alert"
            type="warning"
            :closable="false"
            show-icon
            :title="groupErrorText"
            :description="T('OrgUsersGroupDirectoryFallback')"
        />
        <directory-feedback :state="groupDirectory" @retry="loadGroups" />
      </div>

      <div v-if="listRes.error" class="org-users__error" role="alert">
        {{ T('OrgUsersLoadFailed') }}
        <span>{{ listErrorText }}</span>
        <el-button text native-type="button" @click="getList">{{ T('Refresh') }}</el-button>
      </div>

      <data-table
          table-id="org.users"
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="defaultSort"
          :data="listRes.list"
          :loading="listRes.loading"
          row-key="id"
          :columns="columns"
      >
        <template #orgRole="{ row }">
          <div class="org-users__role">
            <cell-text :text="orgRoleText(row.org_role)" />
            <info-hint v-if="!isValidOrgRole(row.org_role)" :label="T('OrgRoleUnknown')">
              <span>{{ T('OrgRoleUnknown') }}</span>
            </info-hint>
          </div>
        </template>
        <template #group="{ row }">
          <el-tag>
            <cell-text :text="groupLabel(row)" />
          </el-tag>
        </template>
        <template #status="{ row }">
          <el-tag :type="orgUserStatusTagType(row.status)">
            <cell-text :text="T(orgUserStatusLabelKey(row.status))" />
          </el-tag>
        </template>
        <template #createdAt="{ row }">
          <cell-text :text="formatTime(row.created_at)" />
        </template>
        <template #updatedAt="{ row }">
          <cell-text :text="formatTime(row.updated_at)" />
        </template>
        <template #remark="{ row }">
          <cell-text :text="row.remark || '—'" />
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="userRowActions(row)" />
        </template>
      </data-table>

      <template #footer>
        <span class="list-footer__count">
          {{ (listRes.loading && !listRes.refreshing) || listRes.error ? '—' : T('RecordCount', { count: listRes.total }) }}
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
        v-if="canResetPassword"
        v-model="resetDialog.visible"
        :title="T('ResetPassword')"
        :loading="resetDialog.submitting"
        :confirm-text="T('ResetPassword')"
        @confirm="submitResetPassword"
    >
      <el-form class="org-users__dialog-form" label-position="top" @submit.prevent="submitResetPassword">
        <p class="org-users__dialog-text">
          {{ T('OrgUserResetPasswordTarget', { id: resetDialog.userId, username: resetDialog.username }) }}
        </p>
        <p class="org-users__dialog-text">{{ T('OrgUserResetPasswordRevoke') }}</p>
        <el-form-item
            :label="T('Password')"
            prop="password"
            :error="resetDialog.validationError || undefined"
        >
          <el-input
              v-model="resetDialog.password"
              type="password"
              show-password
              autocomplete="new-password"
              :disabled="resetDialog.submitting"
          />
          <p class="org-users__hint">{{ T('AccountPasswordLength') }}</p>
        </el-form-item>
        <el-alert
            v-if="resetDialog.errorKey"
            class="org-users__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(resetDialog.errorKey)"
        />
      </el-form>
    </app-dialog>

    <app-dialog
        v-if="canDeleteUsers"
        v-model="deleteDialog.visible"
        :title="T('OrgUserDeleteTitle')"
        :loading="deleteDialog.submitting"
        :danger="deleteDialog.mode === 'delete'"
        :confirm-text="deleteConfirmText"
        @confirm="submitDelete"
    >
      <div class="org-users__dialog-form">
        <p class="org-users__dialog-text">
          {{ T('OrgUserDeleteTarget', { id: deleteDialog.userId, username: deleteDialog.username }) }}
        </p>
        <el-radio-group
            v-model="deleteDialog.mode"
            class="org-users__delete-modes"
            :aria-label="T('OrgUserDeleteMode')"
            :disabled="deleteDialog.submitting"
        >
          <el-radio value="disable">{{ T('OrgUserDeleteDisable') }}</el-radio>
          <el-radio value="delete">{{ T('OrgUserDeletePermanent') }}</el-radio>
        </el-radio-group>
        <p class="org-users__hint">
          {{ T(deleteDialog.mode === 'delete' ? 'OrgUserDeletePermanentHelp' : 'OrgUserDeleteDisableHelp') }}
        </p>
        <el-alert
            v-if="deleteDialog.errorKey"
            class="org-users__alert"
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
  import { useRoute, useRouter } from 'vue-router'
  import { Refresh } from '@element-plus/icons-vue'
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { useUserStore } from '@/store/user'
  import {
    orgGroupList,
    orgUserChangePwd,
    orgUserDelete,
    orgUserUpdateStatus,
    orgUsers as fetchOrgUsers,
  } from '@/api/client'
  import type { OrgUserStatusBody } from '@/types/api'
  import { loadDirectoryRows } from '@/utils/directoryRows.ts'
  import { orgLocation, type OrgQuery } from '@/utils/orgContext.ts'
  import { ORG_PERMISSION } from '@/utils/orgPermissions.ts'
  import { isValidOrgRole, orgRoleDisplayLabel } from '@/utils/orgRoles.ts'
  import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes.ts'
  import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
  import { applyServerSort, createLatestListLoader, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
  import { requestStatusChange, isValidAccountPassword } from '@/views/user/composables/accountActions.ts'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import {
    DEFAULT_ORG_USER_DELETE_MODE,
    ORG_USER_SORT_FIELDS,
    buildOrgUserDeletePayload,
    canManageOrgUser,
    orgUserGroupLabel,
    orgUserListRouteQuery,
    orgUserStatusLabelKey,
    orgUserStatusTagType,
    parseOrgUserId,
    readOrgUserListContext,
    type OrgGroupOption,
    type OrgUserDeleteMode,
    type OrgUserRow,
  } from './orgUsers'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'

  interface OrgUserListQueryState {
    page: number
    page_size: number
    username: string
    email: string
    sort_by: string
    sort_order: string
  }

  const route = useRoute()
  const router = useRouter()
  const orgStore = useOrgStore()
  const userStore = useUserStore()
  const display = useDisplayTime()

  const context = readOrgUserListContext(route.query)
  const listQuery = reactive<OrgUserListQueryState>({
    page: context.page,
    page_size: context.page_size,
    username: context.username,
    email: context.email,
    sort_by: context.sort_by,
    sort_order: context.sort_order,
  })
  const listRes = reactive({
    list: [] as OrgUserRow[],
    total: 0,
    loading: false,
    refreshing: false,
    error: false,
  })
  const listErrorKey = ref('')
  const groups = ref<OrgGroupOption[]>([])
  const groupDirectory = reactive({ loading: false, error: false })
  const groupErrorKey = ref('')

  const listRouteQuery = (): Record<string, string> => orgUserListRouteQuery({ ...listQuery })
  const listLocation = (name: string, extra: Record<string, unknown> = {}) =>
    orgLocation(name, orgStore.isGlobalAdmin, orgStore.selectedOrgId, { ...listRouteQuery(), ...extra })

  const addLocation = computed(() =>
    orgLocation('OrgUserAdd', orgStore.isGlobalAdmin, orgStore.selectedOrgId, listRouteQuery()))

  const canCreateUsers = computed(() => orgStore.can(ORG_PERMISSION.usersCreate))
  const canUpdateUsers = computed(() => orgStore.can(ORG_PERMISSION.usersUpdate))
  const canDeleteUsers = computed(() => orgStore.can(ORG_PERMISSION.usersDelete))
  const canResetPassword = computed(() => orgStore.can(ORG_PERMISSION.usersPasswordReset))
  const canAddMember = computed(() =>
    canCreateUsers.value && canAccessRoute(userStore.route_names, 'OrgUserAdd'))
  const hasUserMutations = computed(() =>
    canCreateUsers.value || canUpdateUsers.value || canDeleteUsers.value || canResetPassword.value)
  const hasRowActions = computed(() =>
    canUpdateUsers.value || canDeleteUsers.value || canResetPassword.value)

  const defaultSort = computed<{ prop?: string; order?: 'ascending' | 'descending' }>(() => ({
    prop: listQuery.sort_by,
    order: listQuery.sort_order === 'desc' ? 'descending' : 'ascending',
  }))
  const filterFields = computed(() => [
    { key: 'username', label: T('Username'), component: 'el-input' },
    { key: 'email', label: T('Email'), component: 'el-input' },
  ])
  const columns = computed(() => {
    const list = [
      { prop: 'username', label: T('Username'), type: 'text' },
      { prop: 'email', label: T('Email'), type: 'text' },
      { prop: 'nickname', label: T('Nickname'), type: 'text' },
      { label: T('OrgUserRoleColumn'), type: 'text', slot: 'orgRole' },
      { label: T('Group'), type: 'tag', slot: 'group' },
      { label: T('Status'), type: 'status', slot: 'status' },
      { prop: 'created_at', label: T('CreatedAt'), type: 'date', slot: 'createdAt' },
      { prop: 'updated_at', label: T('UpdatedAt'), type: 'date', slot: 'updatedAt' },
      { prop: 'remark', label: T('Remark'), type: 'text', slot: 'remark' },
    ].map(column => sortableColumn(column, [...ORG_USER_SORT_FIELDS]))
    if (hasRowActions.value) {
      list.push({ label: T('Actions'), type: 'actions', slot: 'rowActions' })
    }
    return list
  })

  const orgRoleText = (role: unknown): string => orgRoleDisplayLabel(role, T)
  const listErrorText = computed(() => T(listErrorKey.value || ORG_ERROR_FALLBACK))
  const groupErrorText = computed(() => T(groupErrorKey.value || 'OrgUsersGroupDirectoryUnavailable'))
  const formatTime = (value: unknown): string => display.formatDateTime(value, { fallback: '—' })
  const groupLabel = (row: OrgUserRow): string =>
    orgUserGroupLabel(row.group_id, groups.value, T('OrgUserGroupDefault'))
  const canManage = (row: OrgUserRow): boolean => canManageOrgUser(row, userStore.id)

  const getList = createLatestListLoader<OrgUserRow, OrgUserRow>(
    listQuery,
    listRes,
    async params => {
      try {
        const res = await fetchOrgUsers({
          page: Number(params.page),
          page_size: Number(params.page_size),
          username: typeof params.username === 'string' ? params.username : '',
          email: typeof params.email === 'string' ? params.email : '',
          sort_by: typeof params.sort_by === 'string' ? params.sort_by : 'username',
          sort_order: typeof params.sort_order === 'string' ? params.sort_order : 'asc',
        }, { skipErrorMessage: true, skipAuthRedirect: true })
        listErrorKey.value = ''
        return res
      } catch (error) {
        const key = orgErrorKey(error, orgStore.license)
        listErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgUsersLoadFailed' : key
        throw error
      }
    },
    rows => rows.map(row => ({ ...row })),
  )

  const loadGroups = async (): Promise<void> => {
    if (groupDirectory.loading) return
    groupDirectory.loading = true
    try {
      const rows = await loadDirectoryRows<OrgGroupOption>(
        params => orgGroupList(params, { skipErrorMessage: true, skipAuthRedirect: true }),
      )
      groups.value = rows
      groupDirectory.error = false
      groupErrorKey.value = ''
    } catch (error) {
      groups.value = []
      groupDirectory.error = true
      const key = orgErrorKey(error, orgStore.license)
      groupErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgUsersGroupDirectoryUnavailable' : key
    } finally {
      groupDirectory.loading = false
    }
  }

  const refreshAll = async (): Promise<void> => {
    await Promise.all([getList(), loadGroups()])
  }

  const handlerQuery = (): void => {
    if (listQuery.page === 1) {
      void getList()
    } else {
      listQuery.page = 1
    }
  }
  const changeSort = (event: SortEvent | null | undefined): void => {
    applyServerSort(listQuery, event, [...ORG_USER_SORT_FIELDS], handlerQuery, 'username')
  }

  onMounted(() => {
    void loadGroups()
    void getList()
  })
  watch(() => listQuery.page, () => { void getList() })
  watch(() => listQuery.page_size, handlerQuery)

  let openingForm = false
  const openForm = async (target: { name: string; query: OrgQuery; params?: Record<string, string | number> }): Promise<void> => {
    if (openingForm || router.currentRoute.value.name !== 'OrgUsers') return
    openingForm = true
    try {
      const listTarget = listLocation('OrgUsers')
      const expectedPath = router.resolve(listTarget).fullPath
      await router.replace(listTarget)
      if (router.currentRoute.value.fullPath !== expectedPath) return
      await router.push(target)
    } finally {
      openingForm = false
    }
  }
  const toAdd = (): Promise<void> | undefined => {
    if (!canAddMember.value) return undefined
    return openForm(addLocation.value)
  }
  const toEdit = (row: OrgUserRow): Promise<void> | undefined => {
    if (!canUpdateUsers.value) return undefined
    const id = parseOrgUserId(row.id)
    if (id === null) return undefined
    return openForm({
      ...orgLocation('OrgUserEdit', orgStore.isGlobalAdmin, orgStore.selectedOrgId, listRouteQuery()),
      params: { id },
    })
  }

  const pendingStatus = reactive(new Set<number>())
  const confirmingStatus = reactive(new Set<number>())
  const changeStatus = async (row: OrgUserRow): Promise<void> => {
    const id = parseOrgUserId(row.id)
    if (!canUpdateUsers.value || id === null || !canManage(row) || pendingStatus.has(id) || confirmingStatus.has(id)) return
    const next = row.status === ENABLE_STATUS ? DISABLE_STATUS : ENABLE_STATUS
    confirmingStatus.add(id)
    let failureKey = ''
    try {
      if (next === DISABLE_STATUS) {
        const confirmed = await ElMessageBox.confirm(
          T('OrgUserDisableConfirm', { username: row.username || `#${id}` }),
          {
            confirmButtonText: T('OrgUserDisable'),
            cancelButtonText: T('Cancel'),
            type: 'warning',
          },
        ).catch(() => false)
        if (!confirmed) return
      }
      if (!canManage(row)) return
      const ok = await requestStatusChange({ id, status: row.status }, next, pendingStatus, async (payload): Promise<{ code?: number } | null> => {
        try {
          const body: OrgUserStatusBody = { id: payload.id, status: typeof payload.status === 'number' ? payload.status : next }
          return await orgUserUpdateStatus(body, { skipErrorMessage: true, skipAuthRedirect: true })
        } catch (error) {
          const key = orgErrorKey(error, orgStore.license)
          failureKey = key
          throw error
        }
      })
      if (ok) {
        ElMessage.success(T('OperationSuccess'))
        orgStore.invalidateMutationCaches()
        await getList()
      } else {
        ElMessage.error(T(failureKey || ORG_ERROR_FALLBACK))
      }
    } finally {
      confirmingStatus.delete(id)
    }
  }

  const resetDialog = reactive({
    visible: false,
    userId: 0,
    username: '',
    password: '',
    validationError: '',
    errorKey: '',
    submitting: false,
  })
  const openResetPassword = (row: OrgUserRow): void => {
    if (!canResetPassword.value) return
    const id = parseOrgUserId(row.id)
    if (id === null) return
    resetDialog.userId = id
    resetDialog.username = row.username || `#${id}`
    resetDialog.password = ''
    resetDialog.validationError = ''
    resetDialog.errorKey = ''
    resetDialog.submitting = false
    resetDialog.visible = true
  }
  watch(() => resetDialog.visible, visible => {
    if (visible) return
    resetDialog.password = ''
    resetDialog.validationError = ''
    resetDialog.errorKey = ''
  })
  const submitResetPassword = async (): Promise<void> => {
    if (resetDialog.submitting) return
    resetDialog.validationError = ''
    resetDialog.errorKey = ''
    const id = parseOrgUserId(resetDialog.userId)
    if (id === null) return
    if (!isValidAccountPassword(resetDialog.password)) {
      resetDialog.validationError = T('AccountPasswordLength')
      return
    }
    resetDialog.submitting = true
    try {
      await orgUserChangePwd({ id, password: resetDialog.password }, {
        skipErrorMessage: true,
        skipAuthRedirect: true,
      })
      resetDialog.visible = false
      resetDialog.password = ''
      ElMessage.success(T('OperationSuccess'))
      orgStore.invalidateMutationCaches()
      await getList()
    } catch (error) {
      resetDialog.errorKey = orgErrorKey(error, orgStore.license)
    } finally {
      resetDialog.submitting = false
    }
  }

  const deleteDialog = reactive({
    visible: false,
    userId: 0,
    username: '',
    mode: DEFAULT_ORG_USER_DELETE_MODE as OrgUserDeleteMode,
    errorKey: '',
    submitting: false,
  })
  const deleteConfirmText = computed(() =>
    T(deleteDialog.mode === 'delete' ? 'OrgUserDeletePermanent' : 'OrgUserDeleteDisable'))
  const openDelete = (row: OrgUserRow): void => {
    if (!canDeleteUsers.value) return
    const id = parseOrgUserId(row.id)
    if (id === null) return
    deleteDialog.userId = id
    deleteDialog.username = row.username || `#${id}`
    deleteDialog.mode = DEFAULT_ORG_USER_DELETE_MODE
    deleteDialog.errorKey = ''
    deleteDialog.submitting = false
    deleteDialog.visible = true
  }
  const submitDelete = async (): Promise<void> => {
    if (deleteDialog.submitting) return
    deleteDialog.errorKey = ''
    const payload = buildOrgUserDeletePayload(deleteDialog.userId, deleteDialog.mode)
    if (!payload) return
    deleteDialog.submitting = true
    try {
      await orgUserDelete(payload, { skipErrorMessage: true, skipAuthRedirect: true })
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

  const userRowActions = (row: OrgUserRow) => {
    const manageable = canManage(row)
    const id = parseOrgUserId(row.id)
    return [
      { id: 'toEdit', label: T('Edit'), run: () => toEdit(row), visible: canUpdateUsers.value, disabled: id === null },
      {
        id: 'resetPassword',
        label: T('ResetPassword'),
        run: () => openResetPassword(row),
        visible: canResetPassword.value,
        disabled: id === null,
      },
      {
        id: 'changeStatus',
        label: T(row.status === ENABLE_STATUS ? 'OrgUserDisable' : 'OrgUserEnable'),
        run: () => changeStatus(row),
        visible: manageable && canUpdateUsers.value,
        disabled: id === null || pendingStatus.has(id) || confirmingStatus.has(id),
        danger: row.status === ENABLE_STATUS,
      },
      {
        id: 'delete',
        label: T('Delete'),
        run: () => openDelete(row),
        visible: manageable && canDeleteUsers.value,
        disabled: id === null,
        danger: true,
      },
    ]
  }
</script>

<style scoped lang="scss">
.org-users {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-users__alert {
  margin-bottom: var(--space-1);
}

.org-users__role {
  display: flex;
  align-items: center;
  gap: var(--space-1);
  min-width: 0;
}

.org-users__protections {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.org-users__protections-label {
  color: var(--color-text);
  font-weight: 600;
}

.org-users__directory {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  margin-bottom: var(--space-3);
  min-width: 0;
}

.org-users__hint {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.org-users__error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  color: var(--color-danger);
  overflow-wrap: anywhere;
}

.org-users__dialog-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  min-width: 0;
}

.org-users__dialog-text {
  margin: 0;
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-users__delete-modes {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-2);
  min-width: 0;
}

.org-users__delete-modes :deep(.el-radio) {
  height: auto;
  margin-right: 0;
  white-space: normal;
  overflow-wrap: anywhere;
}
</style>
