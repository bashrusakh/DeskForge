<template>
  <div class="org-user-form-page" :aria-busy="detailLoading">
    <page-header :title="pageTitle" :subtitle="T('OrgUserFormHelp')" />

    <page-section v-if="!validRoute || notFound">
      <div class="org-user-form__state" role="alert">
        <p class="org-user-form__state-text">{{ T('OrgUserNotFound') }}</p>
        <el-button @click="backToList">{{ T('BackToOrgUsers') }}</el-button>
      </div>
    </page-section>

    <page-section v-else-if="isEditing && detailLoading && !ready">
      <div class="org-user-form__state" role="status" aria-live="polite">
        <loading-state :title="T('OrgUserLoading')" />
      </div>
    </page-section>

    <page-section v-else-if="isEditing && detailErrorKey && !ready">
      <div class="org-user-form__state">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrgUserLoadFailed')"
            :description="T(detailErrorKey)"
        />
        <div class="org-user-form__state-actions">
          <el-button @click="backToList">{{ T('Cancel') }}</el-button>
          <el-button type="primary" :loading="detailLoading" @click="loadDetail">{{ T('Retry') }}</el-button>
        </div>
      </div>
    </page-section>

    <page-section v-else-if="ready">
      <el-alert
          v-if="submitErrorKey"
          class="org-user-form__alert"
          type="error"
          :closable="false"
          show-icon
          role="alert"
          :title="T(submitErrorKey)"
      />
      <el-alert
          v-if="saved"
          class="org-user-form__alert"
          type="success"
          :closable="false"
          show-icon
          role="status"
          :title="T('OperationSuccess')"
      />

      <el-form
          ref="root"
          class="org-user-form"
          :model="form"
          :rules="rules"
          label-position="top"
          :disabled="submitting || saved"
          @submit.prevent="submit"
      >
        <form-section :title="T('AccountIdentity')">
          <div class="org-user-form__fields">
            <el-form-item :label="T('Username')" prop="username">
              <el-input v-model="form.username" autocomplete="username" />
            </el-form-item>
            <el-form-item :label="T('Nickname')" prop="nickname">
              <el-input v-model="form.nickname" />
            </el-form-item>
            <el-form-item :label="T('Email')" prop="email" class="org-user-form__field-wide">
              <el-input v-model="form.email" autocomplete="email" />
            </el-form-item>
          </div>
        </form-section>

        <form-section v-if="!isEditing" :title="T('AccountCredentials')">
          <div>
            <el-checkbox v-model="form.withoutLocalPassword" @change="clearLocalPassword">
              {{ T('AccountWithoutLocalPassword') }}
            </el-checkbox>
            <p v-if="form.withoutLocalPassword" class="org-user-form__help">{{ T('AccountWithoutLocalPasswordHelp') }}</p>
          </div>
          <div v-if="!form.withoutLocalPassword" class="org-user-form__fields">
            <el-form-item :label="T('Password')" prop="password">
              <el-input
                  v-model="form.password"
                  type="password"
                  show-password
                  autocomplete="new-password"
              />
              <p class="org-user-form__help">{{ T('AccountPasswordLength') }}</p>
            </el-form-item>
            <el-form-item :label="T('ConfirmPassword')" prop="confirmPassword">
              <el-input
                  v-model="form.confirmPassword"
                  type="password"
                  show-password
                  autocomplete="new-password"
              />
            </el-form-item>
          </div>
        </form-section>

        <form-section :title="T('AccountAccess')">
          <div class="org-user-form__fields">
            <el-form-item :label="T('OrgUserRoleColumn')" prop="org_role">
              <el-select v-if="canAssignRole" v-model="form.org_role" :disabled="isSelfEdit">
                <el-option
                    v-for="role in assignableRoleOptions"
                    :key="role"
                    :label="orgRoleLabel(role)"
                    :value="role"
                />
              </el-select>
              <span v-else class="org-user-form__role-value">{{ orgRoleLabel(form.org_role) }}</span>
              <p v-if="isSelfEdit" class="org-user-form__help">{{ T('OrgUserSelfRoleHint') }}</p>
              <p v-else-if="roleHelpKey" class="org-user-form__help">{{ T(roleHelpKey) }}</p>
              <p v-else class="org-user-form__help">{{ T('OrgRoleUnknown') }}</p>
            </el-form-item>
            <el-form-item :label="T('Group')" prop="group_id" :error="groupErrorText || undefined">
              <el-select
                  v-model="form.group_id"
                  filterable
                  :loading="groupDirectory.loading"
                  :placeholder="T('AccountChooseGroup')"
                  :disabled="groupDirectory.error"
              >
                <el-option
                    v-for="option in groupSelectOptions"
                    :key="option.id"
                    :label="option.label"
                    :value="option.id"
                />
              </el-select>
              <p class="org-user-form__help">{{ T('OrgUserGroupHelp') }}</p>
            </el-form-item>
          </div>

          <div v-if="groupDirectory.error" class="org-user-form__group-fallback">
            <el-alert
                type="warning"
                :closable="false"
                show-icon
                role="alert"
                :title="groupErrorDisplay"
                :description="T('OrgUsersGroupDirectoryFallback')"
            />
            <directory-feedback :state="groupDirectory" @retry="loadGroups" />
            <el-form-item
                :label="T('OrgUserGroupIdFallback')"
                prop="fallbackGroupId"
                :error="fallbackErrorText || undefined"
            >
              <el-input v-model="form.fallbackGroupId" inputmode="numeric" autocomplete="off" />
              <p class="org-user-form__help">{{ T('OrgUserGroupIdFallbackHelp') }}</p>
            </el-form-item>
          </div>

          <div v-if="isEditing" class="org-user-form__status">
            <span class="org-user-form__status-label">{{ T('Status') }}</span>
            <el-tag :type="orgUserStatusTagType(originalStatus)">
              {{ T(orgUserStatusLabelKey(originalStatus)) }}
            </el-tag>
            <info-hint :label="T('OrgUserStatusChangeInList')">
              <span>{{ T('OrgUserStatusChangeInList') }}</span>
            </info-hint>
          </div>
          <p v-else class="org-user-form__help">{{ T('AccountActiveOnCreate') }}</p>
        </form-section>

        <details class="org-user-form__notes" :open="isEditing && !!form.remark">
          <summary>{{ T('AccountAdditionalOptions') }}</summary>
          <el-form-item :label="T('Remark')" prop="remark">
            <el-input v-model="form.remark" type="textarea" :rows="3" />
          </el-form-item>
        </details>

        <div class="org-user-form__footer">
          <el-button native-type="submit" type="primary" :loading="submitting" :disabled="saved">
            {{ T('Save') }}
          </el-button>
          <el-button :disabled="submitting" @click="cancel">{{ T('Cancel') }}</el-button>
        </div>
      </el-form>
    </page-section>

    <page-section v-else>
      <div class="org-user-form__state" role="status" aria-live="polite">
        <loading-state :title="T('OrgUserLoading')" />
      </div>
    </page-section>
  </div>
</template>

<script setup lang="ts">
  import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
  import { onBeforeRouteLeave, onBeforeRouteUpdate, useRoute, useRouter } from 'vue-router'
  import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { useUserStore } from '@/store/user'
  import { getToken } from '@/utils/auth'
  import { orgGroupList, orgUserCreate, orgUserDetail, orgUserUpdate } from '@/api/client'
  import type { OrgUser } from '@/types/api'
  import { loadDirectoryRows } from '@/utils/directoryRows.ts'
  import { orgLocation } from '@/utils/orgContext.ts'
  import { ORG_PERMISSION } from '@/utils/orgPermissions'
  import {
    isValidOrgRole,
    orgRoleDisplayLabel,
    orgRoleHelpKey,
  } from '@/utils/orgRoles'
  import { DISABLE_STATUS, ENABLE_STATUS } from '@/utils/common_options'
  import { isValidAccountPassword } from '@/views/user/composables/accountActions'
  import { useUnsavedChanges } from '@/composables/useUnsavedChanges'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import {
    buildOrgUserCreatePayload,
    buildOrgUserUpdatePayload,
    createDefaultOrgUserForm,
    isOrgUserNotFoundError,
    isOrgUserSelf,
    nonNegativeOrgGroupId,
    orgUserFormSnapshot,
    orgUserGroupErrorKey,
    orgUserListRouteQuery,
    orgUserStatusLabelKey,
    orgUserStatusTagType,
    orgUserRoleFromDetail,
    parseOrgGroupFallbackId,
    parseOrgUserId,
    resolveOrgUserGroupSelection,
    type OrgGroupOption,
    type OrgUserFormState,
    type OrgUserUpdateBaseline,
    type OrgUserUpdateDraft,
  } from './orgUsers'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FormSection from '@/components/ui/FormSection.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import InfoHint from '@/components/ui/InfoHint.vue'

  const route = useRoute()
  const router = useRouter()
  const orgStore = useOrgStore()
  const userStore = useUserStore()

  const isEditRoute = computed(() => route.name === 'OrgUserEdit')
  const isAddRoute = computed(() => route.name === 'OrgUserAdd')
  const editingId = computed<number | null>(() =>
    isEditRoute.value ? parseOrgUserId(route.params.id) : null)
  const validRoute = computed(() => isAddRoute.value || (isEditRoute.value && editingId.value !== null))
  const isEditing = computed(() => isEditRoute.value && validRoute.value)
  const pageTitle = computed(() => T(route.name === 'OrgUserAdd' ? 'OrgUserAdd' : 'OrgUserEdit'))

  const form = reactive<OrgUserFormState>(createDefaultOrgUserForm())
  const baselineSnapshot = ref(orgUserFormSnapshot(form))
  const original = ref<OrgUserUpdateBaseline | null>(null)
  const originalStatus = ref<number | null>(null)
  const ready = ref(!isEditing.value && validRoute.value)
  const detailLoading = ref(false)
  const detailErrorKey = ref('')
  const notFound = ref(false)
  const submitErrorKey = ref('')
  const submitting = ref(false)
  const saved = ref(false)
  const root = ref<FormInstance | null>(null)

  const groups = ref<OrgGroupOption[]>([])
  const groupDirectory = reactive({ loading: false, error: false })
  const groupErrorKey = ref('')

  const groupErrorDisplay = computed(() =>
    T(groupErrorKey.value || 'OrgUsersGroupDirectoryUnavailable'))

  const isSelfEdit = computed(() =>
    isEditing.value && editingId.value !== null &&
    isOrgUserSelf({ id: editingId.value }, userStore.id))
  const canAssignRole = computed(() =>
    orgStore.can(ORG_PERMISSION.rolesAssign) && orgStore.orgAssignableRoles.length > 0)
  const assignableRoleOptions = computed(() => orgStore.orgAssignableRoles)
  const orgRoleLabel = (role: unknown): string => orgRoleDisplayLabel(role, T)
  const roleHelpKey = computed(() => orgRoleHelpKey(form.org_role))

  const dirty = computed(() => orgUserFormSnapshot(form) !== baselineSnapshot.value)
  const markClean = (): void => { baselineSnapshot.value = orgUserFormSnapshot(form) }
  const { allowLeave } = useUnsavedChanges(dirty, computed(() => submitting.value && !saved.value))
  onBeforeRouteLeave(allowLeave)
  onBeforeRouteUpdate((to, from) => {
    if (to.name === from.name && to.params.id === from.params.id) return true
    return allowLeave(to)
  })

  const rules = reactive<FormRules>({
    username: [{ required: true, message: T('ParamRequired', { param: T('Username') }) }],
    password: [{
      required: true,
      validator: (_rule, value, callback) => {
        if (isEditing.value || form.withoutLocalPassword || isValidAccountPassword(value)) callback()
        else callback(new Error(T('AccountPasswordLength')))
      },
      trigger: 'blur',
    }],
    confirmPassword: [{
      required: true,
      validator: (_rule, value, callback) => {
        if (isEditing.value || form.withoutLocalPassword || (value && value === form.password)) callback()
        else callback(new Error(T('PasswordNotMatchConfirmPassword')))
      },
      trigger: 'blur',
    }],
    org_role: [{
      validator: (_rule, value, callback) => {
        if (!canAssignRole.value || isValidOrgRole(value)) {
          callback()
          return
        }
        if (isEditing.value && original.value && value === original.value.org_role) {
          callback()
          return
        }
        callback(new Error(T('ParamRequired', { param: T('OrgUserRoleColumn') })))
      },
      trigger: 'change',
    }],
  })

  const clearLocalPassword = (): void => {
    form.password = ''
    form.confirmPassword = ''
    root.value?.clearValidate(['password', 'confirmPassword'])
  }

  const groupSelectOptions = computed(() => {
    const options: Array<{ id: number; label: string }> = []
    if (!isEditing.value) options.push({ id: 0, label: T('OrgUserGroupDefault') })
    for (const group of groups.value) {
      options.push({ id: group.id, label: group.name || `#${group.id}` })
    }
    const current = form.group_id
    if (typeof current === 'number' && Number.isSafeInteger(current) && current >= 0 &&
        !options.some(option => option.id === current)) {
      options.push({
        id: current,
        label: current === 0 ? T('OrgUserGroupDefault') : `#${current}`,
      })
    }
    return options
  })

  const groupResolution = computed(() => resolveOrgUserGroupSelection({
    isEditing: isEditing.value,
    selectedGroupId: form.group_id,
    originalGroupId: original.value?.group_id ?? null,
    directoryFailed: groupDirectory.error,
    fallbackGroupId: form.fallbackGroupId,
  }))
  const fallbackErrorText = computed(() => {
    if (!groupDirectory.error || !form.fallbackGroupId.trim()) return ''
    return parseOrgGroupFallbackId(form.fallbackGroupId) === null ? T('OrgUserGroupIdInvalid') : ''
  })
  const groupErrorText = computed(() => {
    const resolution = groupResolution.value
    if (resolution.ok || resolution.reason === 'invalid_fallback') return ''
    return T(orgUserGroupErrorKey(resolution.reason))
  })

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
      const fallback = parseOrgGroupFallbackId(form.fallbackGroupId)
      if (fallback !== null) form.group_id = fallback
      form.fallbackGroupId = ''
    } catch (error) {
      groups.value = []
      groupDirectory.error = true
      const key = orgErrorKey(error, orgStore.license)
      groupErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgUsersGroupDirectoryUnavailable' : key
    } finally {
      groupDirectory.loading = false
    }
  }

  const backToList = (): Promise<unknown> => router.replace(
    orgLocation('OrgUsers', orgStore.isGlobalAdmin, orgStore.selectedOrgId, orgUserListRouteQuery(route.query)),
  )

  let detailGeneration = 0
  let mounted = false
  onBeforeUnmount(() => {
    mounted = false
    detailGeneration += 1
  })

  const applyDetail = (user: OrgUser): void => {
    const groupId = nonNegativeOrgGroupId(user.group_id)
    const orgRole = orgUserRoleFromDetail(user.org_role)
    const nextBaseline: OrgUserUpdateBaseline = {
      username: user.username ?? '',
      email: user.email ?? '',
      nickname: user.nickname ?? '',
      remark: user.remark ?? '',
      group_id: groupId,
      org_role: orgRole,
    }
    Object.assign(form, {
      ...nextBaseline,
      fallbackGroupId: '',
      password: '',
      confirmPassword: '',
      withoutLocalPassword: false,
    })
    original.value = nextBaseline
    originalStatus.value = user.status === ENABLE_STATUS ? ENABLE_STATUS : DISABLE_STATUS
    markClean()
    ready.value = true
  }

  const loadDetail = async (): Promise<void> => {
    const id = editingId.value
    if (!isEditing.value || id === null || detailLoading.value) return
    detailLoading.value = true
    detailErrorKey.value = ''
    notFound.value = false
    const generation = detailGeneration
    try {
      const res = await orgUserDetail(id, { skipErrorMessage: true, skipAuthRedirect: true })
      if (generation !== detailGeneration) return
      const user = res?.data
      if (!user || user.id !== id) {
        detailErrorKey.value = ORG_ERROR_FALLBACK
        ready.value = false
        return
      }
      applyDetail(user)
    } catch (error) {
      if (generation !== detailGeneration) return
      if (isOrgUserNotFoundError(error)) {
        notFound.value = true
        ready.value = false
        return
      }
      detailErrorKey.value = orgErrorKey(error, orgStore.license)
      ready.value = false
    } finally {
      if (generation === detailGeneration) detailLoading.value = false
    }
  }

  const initialize = (): void => {
    detailGeneration += 1
    submitErrorKey.value = ''
    detailErrorKey.value = ''
    notFound.value = false
    original.value = null
    originalStatus.value = null
    saved.value = false
    submitting.value = false
    detailLoading.value = false
    Object.assign(form, createDefaultOrgUserForm())
    markClean()
    ready.value = false
    if (!validRoute.value) return
    void loadGroups()
    if (isEditing.value) {
      void loadDetail()
    } else {
      ready.value = true
    }
  }

  onMounted(() => {
    mounted = true
    initialize()
  })
  watch(() => [route.name, route.params.id], () => {
    initialize()
  })

  const finishSave = async (sessionToken: string | null): Promise<void> => {
    if (!mounted || !sessionToken || getToken() !== sessionToken) return
    saved.value = true
    form.password = ''
    form.confirmPassword = ''
    markClean()
    orgStore.invalidateMutationCaches()
    ElMessage.success(T('OperationSuccess'))
    await backToList().catch(() => false)
  }

  const submit = async (): Promise<void> => {
    if (submitting.value || saved.value || !ready.value || !validRoute.value) return
    submitting.value = true
    submitErrorKey.value = ''
    const sessionToken = getToken()
    try {
      if (!await root.value?.validate().catch(() => false)) return
      if (!mounted || !sessionToken || getToken() !== sessionToken) return
      const resolution = groupResolution.value
      if (!resolution.ok) {
        ElMessage.warning(T(orgUserGroupErrorKey(resolution.reason)))
        return
      }
      if (isEditing.value) {
        const id = editingId.value
        const baseline = original.value
        if (id === null || baseline === null) return
        const draft: OrgUserUpdateDraft = {
          username: form.username,
          email: form.email,
          nickname: form.nickname,
          remark: form.remark,
          org_role: canAssignRole.value ? form.org_role : baseline.org_role,
          ...(resolution.groupId !== null ? { group_id: resolution.groupId } : {}),
        }
        const payload = buildOrgUserUpdatePayload(id, baseline, draft, {
          includeRole: canAssignRole.value,
        })
        if (!payload) {
          ElMessage.info(T('OrgUserNoChanges'))
          return
        }
        const res = await orgUserUpdate(payload, { skipErrorMessage: true, skipAuthRedirect: true })
        if (res?.code !== 0) {
          submitErrorKey.value = ORG_ERROR_FALLBACK
          return
        }
        await finishSave(sessionToken)
      } else {
        const payload = buildOrgUserCreatePayload(form, resolution.groupId, {
          includeRole: canAssignRole.value,
        })
        if (!payload) {
          ElMessage.warning(T('OrgUserFormInvalid'))
          return
        }
        const res = await orgUserCreate(payload, { skipErrorMessage: true, skipAuthRedirect: true })
        if (res?.code !== 0) {
          submitErrorKey.value = ORG_ERROR_FALLBACK
          return
        }
        await finishSave(sessionToken)
      }
    } catch (error) {
      if (mounted && getToken() === sessionToken) {
        submitErrorKey.value = orgErrorKey(error, orgStore.license)
      }
    } finally {
      submitting.value = false
    }
  }

  const cancel = (): void => {
    if (!submitting.value) void backToList()
  }
</script>

<style scoped lang="scss">
.org-user-form-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-user-form {
  width: 100%;
  max-width: var(--measure-form);
  min-width: 0;
}

.org-user-form__alert {
  margin-bottom: var(--space-2);
}

.org-user-form__fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 var(--space-4);
  min-width: 0;
}

.org-user-form__field-wide {
  grid-column: 1 / -1;
}

.org-user-form__fields :deep(.el-input),
.org-user-form__fields :deep(.el-select) {
  max-width: var(--measure-form-control);
}

.org-user-form__help {
  width: 100%;
  margin: var(--space-1) 0 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.org-user-form__role-value {
  display: inline-block;
  max-width: var(--measure-form-control);
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-user-form__notes {
  padding: var(--space-4) 0;
  border-bottom: 1px solid var(--color-border);
}

.org-user-form__notes summary {
  cursor: pointer;
  color: var(--color-text);
  font-weight: 600;
}

.org-user-form__notes :deep(.el-form-item) {
  margin-top: var(--space-4);
}

.org-user-form__footer {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-start;
  gap: var(--space-2);
  padding-top: var(--space-4);
}

.org-user-form__footer :deep(.el-button + .el-button) {
  margin-left: 0;
}

.org-user-form__group-fallback {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.org-user-form__group-fallback :deep(.el-input) {
  max-width: var(--measure-form-control);
}

.org-user-form__status {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
  color: var(--color-text);
}

.org-user-form__status-label {
  font-weight: 600;
}

.org-user-form__state {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-3);
  min-width: 0;
}

.org-user-form__state-text {
  margin: 0;
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-user-form__state-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

@media (max-width: 560px) {
  .org-user-form__fields {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
