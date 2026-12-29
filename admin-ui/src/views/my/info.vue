<template>
  <div class="profile-page">
    <page-header :title="T('ProfileSettings')" />
    <page-section :title="T('ProfileDetails')">
      <el-form class="info-form" label-position="top" :disabled="saving" @submit.prevent="saveProfile">
        <el-form-item :label="T('Username')">
          <span class="profile-username">{{ userStore.username }}</span>
        </el-form-item>
        <div class="profile-fields">
          <el-form-item :label="T('ProfileDisplayName')">
            <el-input v-model="profileForm.nickname" maxlength="128" />
          </el-form-item>
          <el-form-item :label="T('ProfileEmail')">
            <el-input v-model="profileForm.email" maxlength="128" autocomplete="email" />
          </el-form-item>
        </div>
        <div class="profile-actions">
          <el-button type="primary" native-type="submit" :loading="saving" :disabled="!dirty">{{ T('Save') }}</el-button>
        </div>
      </el-form>
    </page-section>

    <page-section :title="T('Password')" :subtitle="T(userStore.has_local_password === false ? 'ProfileFirstPasswordHelp' : 'ProfilePasswordHelp')">
      <el-button @click="showChangePwd">{{ T(userStore.has_local_password === false ? 'AccountSetPassword' : 'ChangePassword') }}</el-button>
    </page-section>

    <mfa-settings />

    <page-section :title="T('ProfileSignInMethods')" :subtitle="T('ProfileSignInMethodsHelp')">
      <template #actions>
        <el-button :loading="oidcLoading" :disabled="busyProvider !== null" @click="refreshProviders">{{ T('Refresh') }}</el-button>
      </template>
      <p class="profile-help">{{ T('ProfileProviderRecentLogin') }}</p>
      <p v-if="!oidcInitialized || oidcLoading" role="status" class="profile-help">{{ T('ProfileProvidersLoading') }}</p>
      <div v-else-if="oidcError" role="alert" class="profile-help">{{ T('ProfileProvidersError') }}</div>
      <data-table v-else table-id="profile.identity-providers" :data="oidcData" row-key="op"
                  :empty-title="T('ProfileNoProviders')" :empty-description="T('ProfileNoProvidersHelp')"
                  :columns="[
                    { prop: 'op', label: T('IdP'), type: 'text' },
                    { label: T('Status'), type: 'status', slot: 'status' },
                    { label: T('Actions'), type: 'actions', slot: 'actions' }
                  ]">
        <template #status="{ row }">
          <el-tag :type="row.status === 1 ? 'success' : 'info'">
            <cell-text :text="T(row.status === 1 ? 'ProfileProviderConnected' : 'ProfileProviderDisconnected')" />
          </el-tag>
        </template>
        <template #actions="{ row }">
          <row-actions :actions="[
            {
              id: 'connect',
              label: T('ProfileConnectProvider'),
              run: () => toBind(row),
              visible: row.status !== 1,
              disabled: busyProvider !== null,
              loading: busyProvider === row.op
            },
            {
              id: 'disconnect',
              label: T('ProfileDisconnectProvider'),
              run: () => toUnBind(row),
              visible: row.status === 1,
              danger: true,
              disabled: busyProvider !== null,
              loading: busyProvider === row.op
            }
          ]" />
        </template>
      </data-table>
    </page-section>
    <changePwdDialog v-model:visible="changePwdVisible" />
  </div>
</template>

<script setup lang="ts">
import changePwdDialog from '@/components/changePwdDialog.vue'
import MfaSettings from '@/components/MfaSettings.vue'
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useUserStore } from '@/store/user'
import { oauthBind as bind, oauthUnbind as unbind } from '@/api/client'
import { userMyOauth as myOauth, userUpdateCurrent as updateCurrent } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import DataTable from '@/components/ui/DataTable.vue'
import CellText from '@/components/ui/CellText.vue'
import RowActions from '@/components/ui/RowActions.vue'

interface OauthProvider {
  op: string
  status: number
}

const userStore = useUserStore()
const changePwdVisible = ref(false)
const showChangePwd = () => { changePwdVisible.value = true }

const profilePayload = (profile: { nickname?: string | null, email?: string | null }) => ({
  nickname: (profile.nickname || '').trim(),
  email: (profile.email || '').trim(),
})
const savedProfile = ref(profilePayload(userStore))
const profileForm = reactive({ ...savedProfile.value })
const dirty = computed(() => {
  const payload = profilePayload(profileForm)
  return payload.nickname !== savedProfile.value.nickname || payload.email !== savedProfile.value.email
})
const saving = ref(false)
const saveProfile = async () => {
  if (saving.value || !dirty.value) return
  saving.value = true
  try {
    const payload = profilePayload(profileForm)
    const res = await updateCurrent(payload).catch(() => null)
    if (!res || res.code !== 0) return
    // The update is confirmed even if the subsequent account refresh fails.
    savedProfile.value = payload
    Object.assign(profileForm, payload)
    ElMessage.success(T('OperationSuccess'))
    const refreshed = await userStore.info().catch(() => false)
    if (refreshed) {
      savedProfile.value = profilePayload(userStore)
      Object.assign(profileForm, savedProfile.value)
    }
  } finally {
    saving.value = false
  }
}

const oidcData = ref<OauthProvider[]>([])
const oidcInitialized = ref(false)
const oidcLoading = ref(false)
const oidcError = ref(false)
const busyProvider = ref<string | null>(null)
let refreshQueued = false
let disposed = false
const getMyOauth = async () => {
  if (disposed) return
  if (oidcLoading.value) {
    refreshQueued = true
    return
  }
  oidcLoading.value = true
  oidcError.value = false
  try {
    const res = await myOauth().catch(() => null)
    const rows = res?.data
    if (res?.code !== 0 || !Array.isArray(rows)) {
      oidcData.value = []
      oidcError.value = true
      return
    }
    const providers = rows.filter((row): row is OauthProvider =>
      typeof row?.op === 'string' && row.op.length > 0 && (row.status === 0 || row.status === 1))
    if (providers.length !== rows.length || new Set(providers.map(row => row.op)).size !== rows.length) {
      oidcData.value = []
      oidcError.value = true
      return
    }
    oidcData.value = providers
  } finally {
    oidcInitialized.value = true
    oidcLoading.value = false
    if (refreshQueued && !disposed) {
      refreshQueued = false
      await getMyOauth()
    }
  }
}
const refreshProviders = () => {
  if (busyProvider.value === null) return getMyOauth()
}
// The OAuth callback runs in a separate window. Read authoritative state
// again when the user returns; do not infer success from the popup closing.
onMounted(() => {
  window.addEventListener('focus', refreshProviders)
  return getMyOauth()
})
onBeforeUnmount(() => {
  disposed = true
  refreshQueued = false
  window.removeEventListener('focus', refreshProviders)
})

const providerActionsBlocked = () => oidcLoading.value || oidcError.value || busyProvider.value !== null
const toBind = async (row: OauthProvider) => {
  if (providerActionsBlocked() || row.status !== 0) return
  busyProvider.value = row.op
  let popup: Window | null = null
  let redirected = false
  try {
    // Open within the click gesture; opening after awaiting the API can be blocked.
    popup = window.open('about:blank', '_blank')
    if (!popup) {
      ElMessage.error(T('ProfilePopupBlocked'))
      return
    }
    popup.opener = null
    const res = await bind({ op: row.op }).catch(() => null)
    if (res?.code !== 0 || popup.closed) return
    const urlText = res.data?.url
    if (!urlText) throw new Error('Invalid provider URL')
    const url = new URL(urlText)
    if (!['https:', 'http:'].includes(url.protocol)) throw new Error('Invalid provider URL')
    popup.location.replace(url.href)
    redirected = true
  } catch (_) {
    ElMessage.error(T('OperationFailed'))
  } finally {
    if (popup && !popup.closed && !redirected) popup.close()
    busyProvider.value = null
  }
}
const toUnBind = async (row: OauthProvider) => {
  if (providerActionsBlocked() || row.status !== 1) return
  busyProvider.value = row.op
  try {
    const confirmed = await ElMessageBox.confirm(T('ProfileDisconnectConfirm', { provider: row.op }), {
      confirmButtonText: T('ProfileDisconnectProvider'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!confirmed) return
    const res = await unbind({ op: row.op }).catch(() => null)
    if (res?.code === 0) await getMyOauth()
  } finally {
    busyProvider.value = null
  }
}
</script>

<style scoped lang="scss">
.profile-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
  max-width: 760px;
}
.profile-page :deep(.page-header) { margin-bottom: 0; }
.profile-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 20px;
}
.profile-username { color: var(--color-text); font-weight: 600; }
.profile-help { margin: 8px 0; color: var(--color-muted); font-size: 13px; }
.profile-actions { display: flex; justify-content: flex-end; }
@media (max-width: 560px) {
  .profile-fields { grid-template-columns: minmax(0, 1fr); }
}
</style>
