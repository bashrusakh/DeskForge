<template>
  <div class="security-page">
    <page-header
        :title="T('OAuthProvidersTitle')"
        :subtitle="T('OAuthProvidersHelp')"
    >
      <template #actions>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section>
      <actions-toolbar :selected="selectedRows" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="disabled || listRes.loading || listRes.error" @click="bulkDel">
            {{ T('DeleteSelected') }}
          </el-button>
        </template>
      </actions-toolbar>
      <data-table
          table-id="oauth.providers.admin"
          :data="listRes.list"
          :loading="listRes.loading"
          :error="listRes.error"
          @retry="getList"
          selectable
          row-key="id"
          :columns="[
            { prop: 'op', label: T('IdP'), type: 'text' },
            { prop: 'oauth_type', label: T('Type'), type: 'text' },
            { label: T('AutoRegister'), type: 'tag', slot: 'registration' },
            { label: T('OAuthPkce'), type: 'tag', slot: 'pkce' },
            { prop: 'pkce_method', label: T('PkceMethod'), type: 'text', slot: 'pkceMethod' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { prop: 'updated_at', label: T('UpdatedAt'), type: 'date' },
            { prop: 'id', label: T('Id'), type: 'text' },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' }
          ]"
          @selection-change="selectedRows = $event"
      >
        <template #registration="{ row }">
          <el-tag :type="row.auto_register ? 'success' : 'info'">
            <cell-text :text="T(row.auto_register ? 'Available' : 'NotAvailable')" />
          </el-tag>
        </template>
        <template #pkce="{ row }">
          <el-tag :type="row.pkce_enable ? 'success' : 'info'">
            <cell-text :text="T(row.pkce_enable ? 'Available' : 'NotAvailable')" />
          </el-tag>
        </template>
        <template #pkceMethod="{ row }">
          <cell-text :text="row.pkce_enable ? (row.pkce_method || '—') : '—'" />
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) }
          ]" />
        </template>
      </data-table>
      <template #footer>
        <span class="list-footer__count">{{ (listRes.loading && !listRes.refreshing) || listRes.error ? '—' : T('RecordCount', { count: listRes.total }) }}</span>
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
        :title="T(formData.id ? 'OAuthEditProvider' : 'OAuthCreateProvider')"
        :confirm-text="T(formData.id ? 'Save' : 'Create')"
        :loading="submitting"
        width="640"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" :rules="rules" label-position="top" :disabled="submitting">
        <el-form-item :label="T('OAuthProviderType')" prop="oauth_type">
          <el-radio-group v-model="formData.oauth_type" :disabled="!!formData.id">
            <el-radio v-for="item in types" :key="item.value" :value="item.value" style="display: block">
              {{ item.label }}
            </el-radio>
          </el-radio-group>
        </el-form-item>
        <el-form-item v-if="formData.oauth_type === 'oidc'" :label="T('OAuthProviderName')" prop="op">
          <el-input v-model="formData.op" :placeholder="T('Your IdP Name')"></el-input>
        </el-form-item>
        <el-form-item v-if="formData.oauth_type === 'oidc'" :label="T('OAuthIssuer')" prop="issuer">
          <el-input v-model="formData.issuer" :placeholder="`${T('Check your IdP docs, without')} '/.well-known/openid-configuration'`"></el-input>
        </el-form-item>
        <el-form-item v-show="formData.oauth_type === 'oidc'" :label="T('OAuthScopes')" prop="scopes">
          <el-input v-model="formData.scopes" :placeholder="`${T('Optional, default is')} 'openid,profile,email'`"></el-input>
        </el-form-item>
        <el-form-item :label="T('OAuthClientId')" prop="client_id">
          <el-input v-model="formData.client_id"></el-input>
        </el-form-item>
        <el-form-item :label="T('OAuthClientSecret')" prop="client_secret">
          <el-input
              v-model="formData.client_secret"
              type="password"
              show-password
              autocomplete="new-password"
              :placeholder="formData.id ? T('OAuthSecretKeep') : ''"
          >
          </el-input>
          <p v-if="formData.id" class="field-help">{{ T('OAuthSecretKeep') }}</p>
        </el-form-item>
        <el-form-item :label="T('OAuthCallback')" prop="redirect_url">
          <div style="font-size: 0.85em; color: var(--color-muted); margin-bottom: 4px;">{{ T('CopyThisUrlToProvider') }}</div>
          <code class="callback-url">{{ defaultRedirect() }}</code>
          <el-button :icon="CopyDocument" @click="copyRedirectUrl">{{ T('OAuthCopyCallback') }}</el-button>
        </el-form-item>
        <el-form-item :label="T('OAuthPkce')" prop="pkce_enable">
          <el-switch v-model="formData.pkce_enable"
                     :active-value="true"
                     :inactive-value="false">
          </el-switch>
        </el-form-item>

        <el-form-item v-if="formData.pkce_enable" :label="T('OAuthPkceMethod')" prop="pkce_method">
          <el-select v-model="formData.pkce_method">
            <el-option :label="T('OAuthS256')" value="S256"></el-option>
            <el-option :label="T('OAuthPlain')" value="plain"></el-option>
          </el-select>
          <p class="field-help">{{ T('OAuthPkceHelp') }}</p>
        </el-form-item>
        <el-form-item :label="T('AutoRegister')" prop="auto_register">
          <el-switch v-model="formData.auto_register"
                     :active-value="true"
                     :inactive-value="false"
          ></el-switch>
          <div style="display: block;margin-left: 10px">{{ T('AutoRegisterNote') }}</div>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { onMounted, reactive, watch, ref, onActivated } from 'vue'
  import { oauthList as list, oauthCreate as create, oauthUpdate as update, oauthRemove as remove } from '@/api/client'
  import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { handleClipboard } from '@/utils/clipboard'
  import { useAppStore } from '@/store/app'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { createLatestListLoader, type ListState } from '@/utils/serverSort.ts'
  import { CopyDocument } from '@element-plus/icons-vue'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'

  const app = useAppStore()

  interface OauthRow {
    id: number
    op: string
    oauth_type: string
    issuer: string
    client_id: string
    scopes: string
    auto_register?: unknown
    pkce_enable?: unknown
    pkce_method?: string
  }

  const copyRedirectUrl = (e: Event) => {
    handleClipboard(defaultRedirect(), e)
  }

  const listRes = reactive<ListState<Record<string, unknown>>>({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
  })
  const types = [
    { value: 'github', label: 'GitHub' },
    { value: 'google', label: 'Google' },
    { value: 'linuxdo', label: 'LinuxDo' },
    { value: 'oidc', label: 'OIDC' },
  ]
  const getList = createLatestListLoader(listQuery, listRes, list)
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const selectedRows = ref<Record<string, unknown>[]>([])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi: remove,
    getList,
    label: T('Oauth'),
    selectionRef: selectedRows,
    onAfterRemove: undefined,
    getRemovePayload: undefined,
    warningMessage: undefined,
  })

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const formVisible = ref(false)
  const formData = reactive({
    id: 0,
    op: '',
    oauth_type: '',
    issuer: '',
    client_id: '',
    client_secret: '',
    redirect_url: '',
    scopes: '',
    auto_register: false,
    pkce_enable: false,
    pkce_method: 'S256' as 'S256' | 'plain',
  })
  const rules: FormRules = {
    client_id: [{ required: true, message: T('ParamRequired', { param: 'client_id' }), trigger: 'blur' }],
    client_secret: [{ validator: (_rule, value, callback) => {
      if (!formData.id && !value) callback(new Error(T('ParamRequired', { param: T('OAuthClientSecret') })))
      else callback()
    }, trigger: 'blur' }],
    // redirect_url: [{ required: true, message: T('ParamRequired', { param: 'redirect_url' }), trigger: 'blur' }],
    oauth_type: [{ required: true, message: T('ParamRequired', { param: 'oauth_type' }), trigger: 'blur' }],
    issuer: [{ required: true, message: T('ParamRequired', { param: 'issuer' }), trigger: 'blur' }],
    pkce_method: [
      {
        validator: (rule, value, callback) => {
          // pkce_method is only meaningful when PKCE is enabled. The
          // form field is hidden via v-if when pkce_enable is false,
          // so skip validation in that case to allow saving non-PKCE
          // configs even if the stored method is empty.
          if (!formData.pkce_enable) {
            callback()
            return
          }
          if (!value) {
            callback(new Error(T('ParamRequired', { param: 'pkce_method' })))
            return
          }
          const allowedValues = ['S256', 'plain']
          if (!allowedValues.includes(value)) {
            callback(new Error(T('InvalidParam', { param: 'pkce_method' })))
            return
          }
          callback()
        },
        trigger: ['blur', 'change'],
      },
    ],
  }

  const defaultRedirect = (): string => {
    return `${app.setting.rustdeskConfig.api_server || window.location.origin}/api/oidc/callback`
  }

  const toEdit = (row: OauthRow) => {
    formVisible.value = true
    formData.id = row.id
    formData.op = row.op
    formData.oauth_type = row.oauth_type
    formData.issuer = row.issuer
    formData.client_id = row.client_id
    formData.client_secret = ''
    // formData.redirect_url = row.redirect_url || defaultRedirect()
    formData.scopes = row.scopes
    formData.auto_register = !!row.auto_register
    formData.pkce_enable = !!row.pkce_enable
    formData.pkce_method = row.pkce_method as 'S256' | 'plain'
  }
  const toAdd = () => {
    formVisible.value = true
    formData.id = 0
    formData.op = ''
    formData.oauth_type = ''
    formData.issuer = ''
    formData.client_id = ''
    formData.client_secret = ''
    // formData.redirect_url = defaultRedirect()
    formData.scopes = ''
    formData.auto_register = false
    formData.pkce_enable = false
    formData.pkce_method = 'S256'
  }
  const form = ref<FormInstance | null>(null)
  const submitting = ref(false)
  const submit = async () => {
    if (submitting.value) return
    submitting.value = true
    try {
      if (!await form.value!.validate().catch(() => false)) return
      const api = formData.id ? update : create
      const res = await api({ ...formData }).catch((): false => false)
      if (res && res.code === 0) {
        formData.client_secret = ''
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      submitting.value = false
    }
  }
  watch(formVisible, visible => { if (!visible) formData.client_secret = '' })

</script>

<style scoped lang="scss">
.field-help { margin: 4px 0 0; width: 100%; color: var(--color-muted); font-size: 13px; }
.callback-url { overflow-wrap: anywhere; width: 100%; margin-bottom: 8px; }
</style>
