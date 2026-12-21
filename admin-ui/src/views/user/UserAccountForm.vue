<template>
  <div class="account-page">
    <page-header :title="T(isEditing ? 'UserEdit' : 'UserAdd')" />
    <page-section class="account-card">
      <div v-if="isEditing && !ready" class="account-load">
        <p role="status">{{ T(detailLoading ? 'AccountLoading' : 'AccountLoadError') }}</p>
        <el-button @click="cancel">{{ T('Cancel') }}</el-button>
        <el-button v-if="!detailLoading" type="primary" @click="getDetail(accountId)">{{ T('Refresh') }}</el-button>
      </div>
      <div v-else-if="saved" class="account-load">
        <p role="status">{{ T('OperationSuccess') }}</p>
        <el-button type="primary" :disabled="submitting" @click="cancel">{{ T('Users') }}</el-button>
      </div>
      <el-form v-else ref="root" :model="form" :rules="rules" label-position="top"
               :disabled="submitting" @submit.prevent="submit">
        <form-section :title="T('AccountIdentity')">
          <div class="account-fields">
            <el-form-item :label="T('Username')" prop="username">
              <el-input v-model="form.username" autocomplete="username" />
            </el-form-item>
            <el-form-item :label="T('AccountDisplayName')" prop="nickname">
              <el-input v-model="form.nickname" />
            </el-form-item>
            <el-form-item :label="T('AccountEmailOptional')" prop="email" class="account-field-wide">
              <el-input v-model="form.email" autocomplete="email" />
            </el-form-item>
          </div>
        </form-section>
        <form-section v-if="!isEditing" :title="T('AccountCredentials')">
          <div>
            <el-checkbox v-model="form.withoutLocalPassword" @change="clearLocalPassword">
              {{ T('AccountWithoutLocalPassword') }}
            </el-checkbox>
            <p v-if="form.withoutLocalPassword" class="account-help">{{ T('AccountWithoutLocalPasswordHelp') }}</p>
          </div>
          <div v-if="!form.withoutLocalPassword" class="account-fields">
            <el-form-item :label="T('Password')" prop="password">
              <el-input v-model="form.password" type="password" show-password autocomplete="new-password" />
              <p class="account-help">{{ T('AccountPasswordLength') }}</p>
            </el-form-item>
            <el-form-item :label="T('ConfirmPassword')" prop="confirmPassword">
              <el-input v-model="form.confirmPassword" type="password" show-password autocomplete="new-password" />
            </el-form-item>
          </div>
        </form-section>
        <form-section :title="T('AccountAccess')">
          <el-form-item :label="T('AccountRole')" prop="is_admin">
            <el-radio-group v-model="form.is_admin" :disabled="!canManageAccess">
              <el-radio :value="false">{{ T('User') }}</el-radio>
              <el-radio :value="true">{{ T('AccountAdministrator') }}</el-radio>
            </el-radio-group>
            <p class="account-help">{{ T(form.is_admin ? 'AccountAdminRoleHelp' : 'AccountUserRoleHelp') }}</p>
          </el-form-item>
          <el-form-item :label="T('Group')" prop="group_id">
            <el-select v-model="form.group_id" filterable :loading="groupsLoading" :placeholder="T('AccountChooseGroup')" :disabled="groupsFailed">
              <el-option v-for="group in groupsList" :key="group.id" :label="group.name" :value="group.id" />
            </el-select>
            <div v-if="groupsFailed" class="account-help" role="status">
              {{ T('AccountGroupsLoadError') }}
              <el-button link type="primary" @click="getGroups">{{ T('Refresh') }}</el-button>
            </div>
          </el-form-item>
          <div v-if="isEditing" class="account-status">
            <span>{{ T('Status') }}</span>
            <el-tag :type="form.status === ENABLE_STATUS ? 'success' : 'info'">
              {{ T(form.status === ENABLE_STATUS ? 'AccountActive' : 'AccountBlocked') }}
            </el-tag>
            <span class="account-help">{{ T(canManageAccess ? 'AccountManageStatusInList' : 'AccountSelfProtection') }}</span>
          </div>
          <p v-else class="account-help">{{ T('AccountActiveOnCreate') }}</p>
        </form-section>
        <details class="account-notes" :open="isEditing && !!item.remark">
          <summary>{{ T('AccountAdditionalOptions') }}</summary>
          <el-form-item :label="T('Remark')" prop="remark">
            <el-input v-model="form.remark" type="textarea" :rows="3" />
          </el-form-item>
        </details>
        <div class="account-footer">
          <el-button :disabled="submitting" @click="cancel">{{ T('Cancel') }}</el-button>
          <el-button native-type="submit" type="primary" :loading="submitting"
                     :disabled="groupsLoading || groupsFailed || saved">
            {{ T(isEditing ? 'Save' : 'UserAdd') }}
          </el-button>
        </div>
      </el-form>
    </page-section>
  </div>
</template>

<script setup lang="ts">
import { computed, type Ref } from 'vue'
import { onBeforeRouteLeave, onBeforeRouteUpdate } from 'vue-router'
import { useUnsavedChanges } from '@/composables/useUnsavedChanges'
import { useUserStore } from '@/store/user'
import { T } from '@/utils/i18n'
import { ENABLE_STATUS } from '@/utils/common_options'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import FormSection from '@/components/ui/FormSection.vue'
import { canManageAccount } from './composables/accountActions.ts'
import { useGetDetail, useSubmit } from './composables/edit'

const props = defineProps<{ accountId: number }>()
const isEditing = props.accountId > 0
const userStore = useUserStore()
const { form, dirty, markClean, item: detailItem, getDetail, groupsList, getGroups, groupsLoading, groupsFailed, ready, detailLoading } = useGetDetail(props.accountId)
const item: Ref<Record<string, unknown>> = detailItem
const canManageAccess = computed(() => !isEditing || canManageAccount(item.value, userStore.id))
const { root, rules, submit, submitting, saved, cancel } = useSubmit(form, props.accountId, ready, groupsLoading, groupsFailed, markClean)
const { allowLeave } = useUnsavedChanges(dirty, computed(() => submitting.value && !saved.value))
onBeforeRouteLeave(allowLeave)
onBeforeRouteUpdate((to, from) => {
  if (to.name === from.name && to.params.id === from.params.id) return true
  return allowLeave(to)
})
const clearLocalPassword = (): void => {
  form.value.password = ''
  form.value.confirmPassword = ''
  root.value?.clearValidate(['password', 'confirmPassword'])
}
</script>

<style scoped lang="scss">
.account-page { max-width: 760px; }
.account-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 20px;
}
.account-field-wide { grid-column: 1 / -1; }
.account-help {
  width: 100%;
  margin: 4px 0 0;
  color: var(--color-muted);
  font-size: 13px;
  line-height: 1.5;
}
.account-status {
  display: flex;
  gap: 8px;
  align-items: center;
  flex-wrap: wrap;
  color: var(--color-text);
}
.account-notes {
  padding: 18px 0;
  border-bottom: 1px solid var(--color-border);
}
.account-notes summary {
  cursor: pointer;
  color: var(--color-text);
  font-weight: 600;
}
.account-notes .el-form-item { margin-top: 16px; }
.account-footer {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
  padding-top: 20px;
}
.account-footer .el-button + .el-button { margin-left: 0; }
@media (max-width: 560px) {
  .account-fields { grid-template-columns: minmax(0, 1fr); }
}
</style>
