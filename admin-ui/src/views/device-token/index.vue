<template>
  <div class="device-token-page">
    <page-header :title="T('DeviceTokens')" :subtitle="T('DeviceTokensHelp')">
      <template #actions>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
        <el-button type="primary" @click="openCreate">{{ T('DeviceTokenCreate') }}</el-button>
      </template>
    </page-header>

    <page-section :subtitle="listRes.error ? T('RecordCountUnknown') : T('RecordCount', { count: listRes.total })">
      <p class="device-token-order-note">{{ T('DeviceTokenNewestFirst') }}</p>
      <data-table
          table-id="device-tokens.admin"
          :data="listRes.list"
          :loading="listRes.loading"
          :error="listRes.error"
          row-key="id"
          :columns="columns"
          @retry="getList"
      >
        <template #scopes="{ row }">
          <div class="data-table__cell-tags">
            <el-tag v-for="scope in scopesOf(row.scopes)" :key="scope" effect="plain">
              <cell-text :text="T(scopeLabelKey(scope), { scope })" />
            </el-tag>
            <span v-if="!scopesOf(row.scopes).length" class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #createdBy="{ row }">
          <cell-text :text="userName(row.created_by_user_id)" />
        </template>
        <template #expiresAt="{ row }">
          <cell-text v-if="row.expires_at > 0" :text="formatUnix(row.expires_at)" />
          <cell-text v-else :text="T('DeviceTokenNever')" />
        </template>
        <template #state="{ row }">
          <el-tag :type="tokenStateTagType(stateOf(row))">{{ T(tokenStateKey(stateOf(row))) }}</el-tag>
        </template>
        <template #lastUsed="{ row }">
          <cell-text v-if="row.last_used_at > 0" :text="formatUnix(row.last_used_at)" />
          <cell-text v-else :text="T('DeviceTokenNever')" />
        </template>
        <template #actions="{ row }">
          <row-actions :actions="[
            { id: 'revoke', label: T('DeviceTokenRevoke'), danger: true, run: () => revokeRow(row), visible: !(row.revoked_at > 0) }
          ]"/>
        </template>
      </data-table>
      <template #footer>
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

    <!-- Create: the secret never leaves this local dialog state. -->
    <app-dialog
        v-model="createDialog.visible"
        :title="T('DeviceTokenCreate')"
        :loading="createDialog.submitting"
        :confirm-text="T('Create')"
        width="520"
        @confirm="submitCreate"
    >
      <el-form label-position="top" :disabled="createDialog.submitting" @submit.prevent="submitCreate">
        <el-form-item :label="T('DeviceTokenName')" required>
          <el-input v-model="createDialog.name" maxlength="128" show-word-limit/>
        </el-form-item>
        <el-form-item :label="T('DeviceTokenScopes')" required>
          <el-checkbox-group v-model="createDialog.scopes">
            <el-checkbox v-for="scope in DEVICE_TOKEN_SCOPES" :key="scope" :value="scope">
              {{ T(scopeLabelKey(scope)) }}
            </el-checkbox>
          </el-checkbox-group>
        </el-form-item>
        <el-form-item :label="T('DeviceTokenExpiry')">
          <el-date-picker v-model="createDialog.expiresAt" type="datetime" style="width: 100%"/>
          <p class="field-hint">{{ T('DeviceTokenExpiryHelp') }}</p>
        </el-form-item>
        <div v-if="createErrors.length" role="alert" class="inline-error">
          <div v-for="key in createErrors" :key="key">{{ T(key) }}</div>
        </div>
      </el-form>
    </app-dialog>

    <!-- One-time secret: closing clears it and it cannot be reopened. Escape
         and the header X are disabled so only the explicit Close button ends it. -->
    <app-dialog
        v-model="secretDialog.visible"
        :title="T('DeviceTokenSecretTitle')"
        :show-confirm="false"
        :cancel-text="T('Close')"
        :close-on-click-modal="false"
        :close-on-press-escape="false"
        :show-close="false"
        width="560"
        @close="clearSecret"
    >
      <el-alert :title="T('DeviceTokenSecretWarning')" type="warning" :closable="false" show-icon/>
      <div class="secret-value">
        <copyable-text :text="secretDialog.secret"/>
      </div>
      <p class="field-hint">{{ T('DeviceTokenSecretHelp') }}</p>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import DataTable from '@/components/ui/DataTable.vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import RowActions from '@/components/ui/RowActions.vue'
import CopyableText from '@/components/ui/CopyableText.vue'
import CellText from '@/components/ui/CellText.vue'
import { createLatestListLoader, type ListState } from '@/utils/serverSort.ts'
import { useReactiveNow } from '@/composables/useReactiveNow'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { loadAllUsers } from '@/global'
import { deviceTokenCreate as createToken, deviceTokenList as tokenList, deviceTokenRevoke as revokeToken } from '@/api/client'
import type { Schema } from '@/types/api'
import {
  DEVICE_TOKEN_SCOPES,
  buildTokenPayload,
  scopeLabelKey,
  scopesOf,
  tokenState,
  tokenStateKey,
  tokenStateTagType,
  validateTokenForm,
} from './deviceToken.ts'

type TokenRow = Schema<'model.DeviceApiTokenSafe'>

interface CreateDialog {
  visible: boolean
  submitting: boolean
  name: string
  scopes: string[]
  expiresAt: Date | null
}

const { allUsers, getAllUsers } = loadAllUsers()
const userName = (id: unknown): string =>
  allUsers.value.find(user => user.id === Number(id))?.username || '#' + id

// Expiry is a live local clock: a row turns expired without a reload.
const now = useReactiveNow(30000)
const display = useDisplayTime()
const stateOf = (row: TokenRow) => tokenState(row, now.value)
const formatUnix = (value: number): string => display.formatDateTime(value, { fallback: '—' })

const listRes = reactive<ListState<TokenRow>>({ list: [], total: 0, loading: false, error: false })
const listQuery = reactive({ page: 1, page_size: 10 })
const getList = createLatestListLoader(listQuery, listRes, tokenList)

const columns = computed(() => [
  { prop: 'name', label: T('Name'), minWidth: 160 },
  { label: T('Status'), type: 'status', slot: 'state', width: 120 },
  { label: T('DeviceTokenScopes'), slot: 'scopes', wrap: true, minWidth: 180 },
  { label: T('DeviceTokenCreatedBy'), slot: 'createdBy', minWidth: 140 },
  { label: T('DeviceTokenLastUsed'), type: 'date', slot: 'lastUsed', minWidth: 170 },
  { label: T('DeviceTokenExpiresAt'), type: 'date', slot: 'expiresAt', minWidth: 170 },
  { label: T('Actions'), type: 'actions', slot: 'actions', width: 150 },
])

const createDialog = reactive<CreateDialog>({
  visible: false, submitting: false, name: '', scopes: [], expiresAt: null,
})
const createErrors = ref<string[]>([])

const openCreate = (): void => {
  createDialog.name = ''
  createDialog.scopes = []
  createDialog.expiresAt = null
  createErrors.value = []
  createDialog.visible = true
}

const submitCreate = async (): Promise<void> => {
  if (createDialog.submitting) return
  createErrors.value = validateTokenForm(createDialog)
  if (createErrors.value.length) return
  const payload = buildTokenPayload(createDialog)
  if (!payload) return
  createDialog.submitting = true
  try {
    const res = await createToken(payload).catch(() => null)
    if (!res) return
    const secret = res.data?.secret
    if (!secret) {
      // A success without the one-time secret is not a usable result.
      ElMessage.error(T('OperationFailed'))
      return
    }
    createDialog.visible = false
    ElMessage.success(T('DeviceTokenCreated'))
    // Keep the secret only in this dialog's local state and show it once.
    secretDialog.secret = secret
    secretDialog.visible = true
    getList()
  } finally {
    createDialog.submitting = false
  }
}

const secretDialog = reactive({ visible: false, secret: '' })
const clearSecret = (): void => {
  secretDialog.secret = ''
}

const revokeRow = async (row: TokenRow): Promise<void> => {
  if ((row.revoked_at ?? 0) > 0) return
  const confirmed = await ElMessageBox.confirm(
    T('DeviceTokenRevokeConfirm', { name: row.name || '#' + row.id }),
    { confirmButtonText: T('DeviceTokenRevoke'), cancelButtonText: T('Cancel'), type: 'warning' },
  ).catch(() => false)
  if (!confirmed) return
  if (row.id === undefined) return
  const res = await revokeToken(row.id).catch(() => null)
  if (res) {
    ElMessage.success(T('DeviceTokenRevokedSuccess'))
    getList()
  }
}

watch(() => listQuery.page, getList)
watch(() => listQuery.page_size, () => {
  if (listQuery.page === 1) getList()
  else listQuery.page = 1
})

// Server validation keys describe the last submitted form; drop them as soon
// as the operator edits it.
watch(
  () => [createDialog.name, createDialog.scopes, createDialog.expiresAt],
  () => { createErrors.value = [] },
  { deep: true },
)

onMounted(() => {
  getAllUsers()
  getList()
})
</script>

<style scoped lang="scss">
.device-token-page .table-pagination {
  display: flex;
  justify-content: flex-end;
  margin-top: var(--space-3);
}

.device-token-order-note {
  margin: 0 0 var(--space-2);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.field-hint {
  max-width: 560px;
  margin: var(--space-1) 0 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-body);
}

.inline-error {
  color: var(--color-danger);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-body);
}

.secret-value {
  margin: var(--space-3) 0;
  font-size: var(--font-size-body);
}
</style>
