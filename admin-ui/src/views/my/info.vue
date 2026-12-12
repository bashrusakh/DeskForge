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

    <page-section :title="T('Password')" :subtitle="T('ProfilePasswordHelp')">
      <el-button @click="showChangePwd">{{ T('ChangePassword') }}</el-button>
    </page-section>

    <mfa-settings />

    <page-section :title="T('ProfileSignInMethods')" :subtitle="T('ProfileSignInMethodsHelp')">
      <template #actions>
        <el-button :loading="oidcLoading" @click="getMyOauth">{{ T('Refresh') }}</el-button>
      </template>
      <p v-if="oidcLoading" role="status" class="profile-help">{{ T('ProfileProvidersLoading') }}</p>
      <div v-else-if="oidcError" role="alert" class="profile-help">{{ T('ProfileProvidersError') }}</div>
      <data-table v-else :data="oidcData" row-key="op"
                  :empty-title="T('ProfileNoProviders')" :empty-description="T('ProfileNoProvidersHelp')"
                  :columns="[
                    { prop: 'op', label: T('IdP'), align: 'left' },
                    { label: T('Status'), align: 'left', slot: 'status' },
                    { label: T('Actions'), align: 'right', minWidth: 140, slot: 'actions' }
                  ]">
        <template #status="{ row }">
          <el-tag :type="row.status === 1 ? 'success' : 'info'">
            {{ T(row.status === 1 ? 'ProfileProviderConnected' : 'ProfileProviderDisconnected') }}
          </el-tag>
        </template>
        <template #actions="{ row }">
          <el-button v-if="row.status === 1" type="danger" link :loading="busyProviders.has(row.op)" @click="toUnBind(row)">
            {{ T('ProfileDisconnectProvider') }}
          </el-button>
          <el-button v-else type="primary" link :loading="busyProviders.has(row.op)" @click="toBind(row)">
            {{ T('ProfileConnectProvider') }}
          </el-button>
        </template>
      </data-table>
    </page-section>
    <changePwdDialog v-model:visible="changePwdVisible" />
  </div>
</template>

<script setup>
import changePwdDialog from '@/components/changePwdDialog.vue'
import MfaSettings from '@/components/MfaSettings.vue'
import { computed, onMounted, reactive, ref } from 'vue'
import { useUserStore } from '@/store/user'
import { bind, unbind } from '@/api/oauth'
import { myOauth, updateCurrent } from '@/api/user'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import DataTable from '@/components/ui/DataTable.vue'

const userStore = useUserStore()
const changePwdVisible = ref(false)
const showChangePwd = () => { changePwdVisible.value = true }

const savedProfile = ref({ nickname: userStore.nickname || '', email: userStore.email || '' })
const profileForm = reactive({ ...savedProfile.value })
const dirty = computed(() => profileForm.nickname !== savedProfile.value.nickname ||
  profileForm.email !== savedProfile.value.email)
const saving = ref(false)
const saveProfile = async () => {
  if (saving.value || !dirty.value) return
  saving.value = true
  try {
    const res = await updateCurrent({ ...profileForm }).catch(() => false)
    if (!res || res.code !== 0) return
    // Do not turn a rejected request or a failed follow-up refresh into a save success.
    savedProfile.value = { ...profileForm }
    ElMessage.success(T('OperationSuccess'))
    const refreshed = await userStore.info()
    if (refreshed) {
      savedProfile.value = { nickname: userStore.nickname || '', email: userStore.email || '' }
      Object.assign(profileForm, savedProfile.value)
    }
  } finally {
    saving.value = false
  }
}

const oidcData = ref([])
const oidcLoading = ref(true)
const oidcError = ref(false)
const busyProviders = reactive(new Set())
const getMyOauth = async () => {
  oidcLoading.value = true
  oidcError.value = false
  try {
    const res = await myOauth().catch(() => false)
    if (!res || res.code !== 0) {
      oidcError.value = true
      return
    }
    oidcData.value = Array.isArray(res.data) ? res.data : []
  } finally {
    oidcLoading.value = false
  }
}
onMounted(getMyOauth)

const toBind = async (row) => {
  if (busyProviders.has(row.op)) return
  busyProviders.add(row.op)
  try {
    const res = await bind({ op: row.op }).catch(() => false)
    if (res?.data?.url) window.open(res.data.url)
  } finally {
    busyProviders.delete(row.op)
  }
}
const toUnBind = async (row) => {
  if (busyProviders.has(row.op)) return
  busyProviders.add(row.op)
  try {
    const confirmed = await ElMessageBox.confirm(T('ProfileDisconnectConfirm', { provider: row.op }), {
      confirmButtonText: T('ProfileDisconnectProvider'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!confirmed) return
    const res = await unbind({ op: row.op }).catch(() => false)
    if (res?.code === 0) await getMyOauth()
  } finally {
    busyProviders.delete(row.op)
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
