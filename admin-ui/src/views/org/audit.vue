<template>
  <div class="org-audit" :aria-busy="activeLoading">
    <page-header :title="T('OrgAudit')" :subtitle="T('OrgAuditHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="activeLoading" :disabled="activeLoading" @click="refreshActive">
          {{ T('Refresh') }}
        </el-button>
      </template>
    </page-header>

    <el-alert
        class="org-audit__notice"
        type="info"
        :closable="false"
        show-icon
        :title="T('OrgAuditReadOnlyNotice')"
    />

    <app-tabs :model-value="activeTab" :label="T('OrgAuditTabsLabel')" @update:model-value="changeTab">
      <el-tab-pane :label="T('OrgAuditTabLogin')" name="login" lazy>
        <page-section>
          <filter-bar :fields="loginFilterFields" :filters="loginQuery" @filter="loginHandlerQuery">
            <template #field-user_id_fallback>
              <p
                  v-if="loginFallbackErrorText"
                  id="org-audit-user-id-fallback-error"
                  class="org-audit__field-error"
                  role="alert"
              >
                {{ loginFallbackErrorText }}
              </p>
            </template>
          </filter-bar>

          <div v-if="userDirectory.loading || userDirectory.error" class="org-audit__directory">
            <el-alert
                v-if="userDirectory.error"
                class="org-audit__alert"
                type="warning"
                :closable="false"
                show-icon
                role="alert"
                :title="userDirectoryErrorText"
                :description="T('OrgAuditUserDirectoryFallback')"
            />
            <directory-feedback :state="userDirectory" @retry="loadLoginUsers" />
          </div>

          <div v-if="loginRes.error" class="org-audit__error">
            <el-alert
                :type="loginRes.list.length ? 'warning' : 'error'"
                :closable="false"
                show-icon
                role="alert"
                :title="loginErrorTitle"
                :description="loginErrorDetail"
            />
            <el-button text native-type="button" @click="getLoginList">{{ T('Refresh') }}</el-button>
          </div>
          <p v-if="loginRes.loading" class="org-audit__status" role="status" aria-live="polite">
            {{ loginRes.refreshing ? T('OrgRefreshing') : T('OrgAuditLoading') }}
          </p>

          <data-table
              v-show="!loginRes.error || loginRes.list.length > 0"
              table-id="org.audit.login"
              :data="loginRes.list"
              :loading="loginRes.loading"
              :default-sort="loginDefaultSort"
              row-key="id"
              :columns="loginColumns"
              :empty-title="T('OrgAuditEmptyTitle')"
              :empty-description="T('OrgAuditEmptyHelp')"
              @sort-change="changeLoginSort"
          >
            <template #peer="{ row }">
              <cell-text :text="orgAuditLoginPeerLabel(row)" />
            </template>
            <template #owner="{ row }">
              <div class="data-table__cell-inline">
                <el-tag v-if="row.user_id">
                  <cell-text :text="orgAuditUserLabel(row.user_id, loginUsers)" />
                </el-tag>
                <span v-else class="data-table__cell-meta">—</span>
              </div>
            </template>
          </data-table>

          <template #footer>
            <span class="list-footer__count">
              {{ (loginRes.loading && !loginRes.refreshing) || (loginRes.error && !loginRes.list.length) ? '—' : T('RecordCount', { count: loginRes.total }) }}
            </span>
            <el-pagination
                background
                layout="prev, pager, next, sizes, jumper"
                :page-sizes="pageSizes"
                v-model:page-size="loginQuery.page_size"
                v-model:current-page="loginQuery.page"
                :total="loginRes.total"
            />
          </template>
        </page-section>
      </el-tab-pane>

      <el-tab-pane :label="T('OrgAuditTabConnections')" name="connections" lazy>
        <page-section>
          <filter-bar :fields="connFilterFields" :filters="connQuery" @filter="connHandlerQuery" />

          <div v-if="connRes.error" class="org-audit__error">
            <el-alert
                :type="connRes.list.length ? 'warning' : 'error'"
                :closable="false"
                show-icon
                role="alert"
                :title="connErrorTitle"
                :description="connErrorDetail"
            />
            <el-button text native-type="button" @click="getConnList">{{ T('Refresh') }}</el-button>
          </div>
          <p v-if="connRes.loading" class="org-audit__status" role="status" aria-live="polite">
            {{ connRes.refreshing ? T('OrgRefreshing') : T('OrgAuditLoading') }}
          </p>

          <data-table
              v-show="!connRes.error || connRes.list.length > 0"
              table-id="org.audit.connections"
              :data="connDisplayList"
              :loading="connRes.loading"
              :default-sort="connDefaultSort"
              row-key="id"
              :columns="connColumns"
              :empty-title="T('OrgAuditEmptyTitle')"
              :empty-description="T('OrgAuditEmptyHelp')"
              @sort-change="changeConnSort"
          >
            <template #type="{ row }">
              <el-tag v-if="row.type === 1" type="warning"><cell-text :text="T('File')" /></el-tag>
              <el-tag v-else><cell-text :text="T('Common')" /></el-tag>
            </template>
            <template #createdAt="{ row }"><cell-text :text="row.created_at" /></template>
            <template #closeTime="{ row }"><cell-text :text="row.close_time" /></template>
          </data-table>

          <template #footer>
            <span class="list-footer__count">
              {{ (connRes.loading && !connRes.refreshing) || (connRes.error && !connRes.list.length) ? '—' : T('RecordCount', { count: connRes.total }) }}
            </span>
            <el-pagination
                background
                layout="prev, pager, next, sizes, jumper"
                :page-sizes="pageSizes"
                v-model:page-size="connQuery.page_size"
                v-model:current-page="connQuery.page"
                :total="connRes.total"
            />
          </template>
        </page-section>
      </el-tab-pane>

      <el-tab-pane :label="T('OrgAuditTabFiles')" name="files" lazy>
        <page-section>
          <filter-bar :fields="fileFilterFields" :filters="fileQuery" @filter="fileHandlerQuery" />

          <div v-if="fileRes.error" class="org-audit__error">
            <el-alert
                :type="fileRes.list.length ? 'warning' : 'error'"
                :closable="false"
                show-icon
                role="alert"
                :title="fileErrorTitle"
                :description="fileErrorDetail"
            />
            <el-button text native-type="button" @click="getFileList">{{ T('Refresh') }}</el-button>
          </div>
          <p v-if="fileRes.loading" class="org-audit__status" role="status" aria-live="polite">
            {{ fileRes.refreshing ? T('OrgRefreshing') : T('OrgAuditLoading') }}
          </p>

          <data-table
              v-show="!fileRes.error || fileRes.list.length > 0"
              table-id="org.audit.files"
              :data="fileDisplayList"
              :loading="fileRes.loading"
              :default-sort="fileDefaultSort"
              row-key="id"
              :columns="fileColumns"
              :empty-title="T('OrgAuditEmptyTitle')"
              :empty-description="T('OrgAuditEmptyHelp')"
              @sort-change="changeFileSort"
          >
            <template #type="{ row }">
              <disclosure-tooltip :content="transferLabel(row)" :label="transferLabel(row)">
                <el-tag v-if="row.type === 1" type="warning">
                  {{ T('ToRemote') }}: <el-icon aria-hidden="true"><Right /></el-icon> {{ row.peer_id }}
                </el-tag>
                <el-tag v-else>
                  {{ T('ToLocal') }}: <el-icon aria-hidden="true"><Right /></el-icon> {{ row.from_peer }}
                </el-tag>
              </disclosure-tooltip>
            </template>
            <template #createdAt="{ row }"><cell-text :text="row.created_at" /></template>
            <template #fileInfo="{ row }">
              <div v-if="row.fileInfo.invalid" role="status">
                <el-tag type="warning"><cell-text :text="T('InvalidParam', { param: T('FileInfo') })" /></el-tag>
              </div>
              <div v-else-if="row.fileInfo.missing">{{ T('DashboardUnknown') }}</div>
              <template v-if="!row.is_file && row.fileInfo.files.length">
                <div class="org-audit__file-list">
                  <div
                      v-for="(file, index) in row.fileInfo.files.slice(0, showDirFileNum)"
                      :key="`${row.id}-${index}`"
                      class="org-audit__file-item"
                  >
                    <div class="org-audit__file-name">
                      <cell-text :text="file[0]" />
                    </div>
                    <span class="org-audit__file-size">{{ sizeFormat(file[1]) }}</span>
                  </div>
                </div>
                <el-button
                    v-if="row.fileInfo.files.length > showDirFileNum"
                    class="org-audit__more-files"
                    text
                    type="primary"
                    @click="showAllFiles(row.fileInfo.files)"
                >
                  {{ T('More') }} ({{ row.fileInfo.files.length - showDirFileNum }})
                </el-button>
              </template>
              <div v-else-if="row.is_file && row.fileInfo.files.length">
                {{ sizeFormat(row.fileInfo.files[0][1]) }}
              </div>
              <div v-else-if="!row.fileInfo.invalid && !row.fileInfo.missing">—</div>
            </template>
          </data-table>

          <template #footer>
            <span class="list-footer__count">
              {{ (fileRes.loading && !fileRes.refreshing) || (fileRes.error && !fileRes.list.length) ? '—' : T('RecordCount', { count: fileRes.total }) }}
            </span>
            <el-pagination
                background
                layout="prev, pager, next, sizes, jumper"
                :page-sizes="pageSizes"
                v-model:page-size="fileQuery.page_size"
                v-model:current-page="fileQuery.page"
                :total="fileRes.total"
            />
          </template>
        </page-section>
      </el-tab-pane>

      <el-tab-pane :label="T('OrgAuditTabServer')" name="server" lazy>
        <page-section>
          <filter-bar :fields="serverFilterFields" :filters="serverQuery" @filter="serverHandlerQuery" />

          <div v-if="serverRes.error" class="org-audit__error">
            <el-alert
                :type="serverRes.list.length ? 'warning' : 'error'"
                :closable="false"
                show-icon
                role="alert"
                :title="serverErrorTitle"
                :description="serverErrorDetail"
            />
            <el-button text native-type="button" @click="getServerList">{{ T('Refresh') }}</el-button>
          </div>
          <p v-if="serverRes.loading" class="org-audit__status" role="status" aria-live="polite">
            {{ serverRes.refreshing ? T('OrgRefreshing') : T('OrgAuditLoading') }}
          </p>

          <data-table
              v-show="!serverRes.error || serverRes.list.length > 0"
              table-id="org.audit.server"
              :data="serverRes.list"
              :loading="serverRes.loading"
              row-key="id"
              :columns="serverColumns"
              :empty-title="T('OrgAuditEmptyTitle')"
              :empty-description="T('OrgAuditEmptyHelp')"
          >
            <template #createdAt="{ row }">
              <cell-text :text="formatTime(row.created_at)" />
            </template>
            <template #action="{ row }">
              <cell-text :text="serverAuditActionLabel(row.action, T)" />
            </template>
            <template #operator="{ row }">
              <cell-text :text="serverAuditOperatorLabel(row, T('OrgAuditOperatorSystem'))" />
            </template>
            <template #object="{ row }">
              <div class="data-table__cell-stack">
                <cell-text :text="row.object_id || '—'" />
                <div v-if="row.object_guid" class="data-table__cell-meta">
                  <cell-text :text="row.object_guid" />
                </div>
              </div>
            </template>
            <template #result="{ row }">
              <el-tag :type="serverAuditResultTagType(row.result)">
                <cell-text :text="serverAuditResultLabel(row.result, T)" />
              </el-tag>
            </template>
            <template #context="{ row }">
              <cell-text :text="row.context || '—'" :detail="row.context || ''" />
            </template>
          </data-table>

          <template #footer>
            <span class="list-footer__count">
              {{ (serverRes.loading && !serverRes.refreshing) || (serverRes.error && !serverRes.list.length) ? '—' : T('RecordCount', { count: serverRes.total }) }}
            </span>
            <el-pagination
                background
                layout="prev, pager, next, sizes, jumper"
                :page-sizes="pageSizes"
                v-model:page-size="serverQuery.page_size"
                v-model:current-page="serverQuery.page"
                :total="serverRes.total"
            />
          </template>
        </page-section>
      </el-tab-pane>
    </app-tabs>

    <app-dialog
        v-model="allFilesVisible"
        :title="T('File')"
        :show-confirm="false"
        :hide-footer="true"
    >
      <ol v-if="allFiles.length" class="org-audit__file-dialog-list">
        <li v-for="(file, index) in allFiles" :key="index" class="org-audit__file-item">
          <div class="org-audit__file-name">
            <cell-text :text="file[0]" />
          </div>
          <span class="org-audit__file-size">{{ sizeFormat(file[1]) }}</span>
        </li>
      </ol>
      <el-button class="org-audit__file-dialog-close" @click="allFilesVisible = false">{{ T('Close') }}</el-button>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">
  import { computed, onMounted, reactive, ref, watch } from 'vue'
  import { useRoute, useRouter } from 'vue-router'
  import { Refresh, Right } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { historyRangeField } from '@/utils/historyRange'
  import { sizeFormat } from '@/utils/file'
  import {
    applyServerSort,
    createLatestListLoader,
    sortableColumn,
    type ListState,
    type SortEvent,
  } from '@/utils/serverSort.ts'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import { formatAuditConnRow } from '@/views/audit/auditTime'
  import { normalizeFileAuditRow, type FileAuditInfo } from '@/views/audit/fileAuditInfo'
  import {
    orgAuditConnList,
    orgAuditFileList,
    orgLoginLogList,
    orgServerAuditList,
  } from '@/api/client'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import { useOrgAuditUserDirectory } from './composables/useOrgAuditUserDirectory'
  import {
    ORG_AUDIT_CONN_SORT_FIELDS,
    ORG_AUDIT_FILE_SORT_FIELDS,
    ORG_AUDIT_LOGIN_SORT_FIELDS,
    ORG_AUDIT_PAGE_SIZES,
    parseOrgAuditTab,
    parseOrgAuditUserIdFallback,
    orgAuditConnQuery,
    orgAuditFileQuery,
    orgAuditLoginPeerLabel,
    orgAuditTabLocation,
    orgAuditUserFilterErrorKey,
    orgAuditUserLabel,
    orgAuditUserOptions,
    orgLoginLogQuery,
    orgServerAuditQuery,
    type OrgAuditTab,
  } from './orgAudit'
  import {
    serverAuditActionLabel,
    serverAuditActionOptions,
    serverAuditOperatorLabel,
    serverAuditResultLabel,
    serverAuditResultOptions,
    serverAuditResultTagType,
  } from './orgAuditActions'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import DisclosureTooltip from '@/components/ui/DisclosureTooltip.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import AppTabs from '@/components/ui/AppTabs.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'

  interface LoginRow {
    id?: number
    user_id?: number
    client?: string
    device_id?: string
    type?: string
    created_at?: string
    platform?: string
    ip?: string
    uuid?: string
    [key: string]: unknown
  }

  interface ConnRow {
    id?: number
    peer_id?: string
    from_peer?: string
    from_name?: string
    type?: number
    created_at?: string
    created_at_unix?: number
    close_time?: number
    ip?: string
    uuid?: string
    [key: string]: unknown
  }

  interface FileRow extends Record<string, unknown> {
    id?: number
    type?: number
    created_at?: string
    num?: number
    path?: string
    ip?: string
    uuid?: string
    peer_id?: string
    from_peer?: string
    from_name?: string
    is_file?: boolean
    info?: string
    fileInfo: FileAuditInfo
  }

  interface ServerRow extends Record<string, unknown> {
    id?: number
    created_at?: string
    action?: string
    result?: string
    context?: string
    object_id?: string
    object_guid?: string
    operator_user_id?: number
    operator_name?: string
  }

  const route = useRoute()
  const router = useRouter()
  const orgStore = useOrgStore()
  const display = useDisplayTime()
  const pageSizes = [...ORG_AUDIT_PAGE_SIZES]
  const activeTab = ref<OrgAuditTab>(parseOrgAuditTab(route.query.tab))
  const loadedTabs = reactive<Record<OrgAuditTab, boolean>>({
    login: false,
    connections: false,
    files: false,
    server: false,
  })

  const {
    users: loginUsers,
    directory: userDirectory,
    errorKey: userDirectoryErrorKey,
    loadUsers: loadLoginUsers,
  } = useOrgAuditUserDirectory()
  const userDirectoryErrorText = computed(() =>
    T(userDirectoryErrorKey.value || 'OrgAuditUserDirectoryUnavailable'))

  const loginQuery = reactive({
    page: 1,
    page_size: 10,
    createdRange: null as unknown,
    user_id: null as number | null,
    user_id_fallback: '',
    sort_by: 'created_at',
    sort_order: 'desc',
  })
  const loginFallbackErrorKey = computed(() => userDirectory.error
    ? orgAuditUserFilterErrorKey(loginQuery.user_id, loginQuery.user_id_fallback)
    : '')
  const loginFallbackErrorText = computed(() =>
    loginFallbackErrorKey.value ? T(loginFallbackErrorKey.value) : '')
  const connQuery = reactive({
    page: 1,
    page_size: 10,
    createdRange: null as unknown,
    peer_id: '',
    from_peer: '',
    sort_by: 'created_at',
    sort_order: 'desc',
  })
  const fileQuery = reactive({
    page: 1,
    page_size: 10,
    createdRange: null as unknown,
    peer_id: '',
    from_peer: '',
    sort_by: 'created_at',
    sort_order: 'desc',
  })
  const serverQuery = reactive({
    page: 1,
    page_size: 10,
    createdRange: null as unknown,
    action: null as string | null,
    result: null as string | null,
    object_id: '',
    object_guid: '',
    sort_order: 'desc',
  })

  const loginRes = reactive<ListState<LoginRow>>({ list: [], total: 0, loading: false, error: false })
  const connRes = reactive<ListState<ConnRow>>({ list: [], total: 0, loading: false, error: false })
  const fileRes = reactive<ListState<FileRow>>({ list: [], total: 0, loading: false, error: false })
  const serverRes = reactive<ListState<ServerRow>>({ list: [], total: 0, loading: false, error: false })

  const loginErrorKey = ref('')
  const connErrorKey = ref('')
  const fileErrorKey = ref('')
  const serverErrorKey = ref('')

  const loadLoginList = createLatestListLoader<LoginRow, LoginRow>(
    loginQuery,
    loginRes,
    async params => {
      try {
        const res = await orgLoginLogList(orgLoginLogQuery(params), {
          skipErrorMessage: true,
          skipAuthRedirect: true,
        })
        loginErrorKey.value = ''
        return res
      } catch (error) {
        const key = orgErrorKey(error, orgStore.license)
        loginErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgAuditLoadFailed' : key
        throw error
      }
    },
    rows => rows.map(row => ({ ...row })),
  )
  const getLoginList = async (): Promise<void> => {
    if (loginFallbackErrorKey.value) return
    await loadLoginList()
  }

  const getConnList = createLatestListLoader<ConnRow, ConnRow>(
    connQuery,
    connRes,
    async params => {
      try {
        const res = await orgAuditConnList(orgAuditConnQuery(params), {
          skipErrorMessage: true,
          skipAuthRedirect: true,
        })
        connErrorKey.value = ''
        return res
      } catch (error) {
        const key = orgErrorKey(error, orgStore.license)
        connErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgAuditLoadFailed' : key
        throw error
      }
    },
    rows => rows.map(row => ({ ...row })),
  )

  const getFileList = createLatestListLoader<Record<string, unknown>, FileRow>(
    fileQuery,
    fileRes,
    async params => {
      try {
        const res = await orgAuditFileList(orgAuditFileQuery(params), {
          skipErrorMessage: true,
          skipAuthRedirect: true,
        })
        fileErrorKey.value = ''
        return res
      } catch (error) {
        const key = orgErrorKey(error, orgStore.license)
        fileErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgAuditLoadFailed' : key
        throw error
      }
    },
    rows => rows.map(row => normalizeFileAuditRow(row)),
  )

  const getServerList = createLatestListLoader<ServerRow, ServerRow>(
    serverQuery,
    serverRes,
    async params => {
      try {
        const res = await orgServerAuditList(orgServerAuditQuery(params), {
          skipErrorMessage: true,
          skipAuthRedirect: true,
        })
        serverErrorKey.value = ''
        return res
      } catch (error) {
        const key = orgErrorKey(error, orgStore.license)
        serverErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgAuditLoadFailed' : key
        throw error
      }
    },
    rows => rows.map(row => ({ ...row })),
  )

  const connDisplayList = computed(() =>
    connRes.list.map(row => formatAuditConnRow(row, T('AuditUnknownTimezone'), {
      locale: display.locale.value,
      timeZone: display.timeZone.value,
    })))
  const fileDisplayList = computed(() =>
    fileRes.list.map(row => ({
      ...row,
      created_at: display.formatDateTime(row.created_at, { withTimeZone: true, fallback: '-' }),
    })))

  const activeLoading = computed(() => {
    switch (activeTab.value) {
      case 'login': return loginRes.loading
      case 'connections': return connRes.loading
      case 'files': return fileRes.loading
      default: return serverRes.loading
    }
  })

  const formatTime = (value: unknown): string => display.formatDateTime(value, { fallback: '—' })

  const transferLabel = (row: Record<string, unknown>): string =>
    `${T(row.type === 1 ? 'ToRemote' : 'ToLocal')}: ${row.type === 1 ? row.peer_id : row.from_peer}`

  const showDirFileNum = 3
  const allFilesVisible = ref(false)
  const allFiles = ref<Array<[string, number]>>([])
  const showAllFiles = (files: Array<[string, number]>): void => {
    allFiles.value = files.map(file => [file[0], file[1]] as [string, number])
    allFilesVisible.value = true
  }

  const loginDefaultSort = computed(() => ({
    prop: loginQuery.sort_by,
    order: loginQuery.sort_order === 'asc' ? 'ascending' as const : 'descending' as const,
  }))
  const connDefaultSort = computed(() => ({
    prop: connQuery.sort_by,
    order: connQuery.sort_order === 'asc' ? 'ascending' as const : 'descending' as const,
  }))
  const fileDefaultSort = computed(() => ({
    prop: fileQuery.sort_by,
    order: fileQuery.sort_order === 'asc' ? 'ascending' as const : 'descending' as const,
  }))

  const loginFilterFields = computed(() => [
    historyRangeField(T),
    {
      key: 'user_id',
      label: T('User'),
      component: 'el-select',
      clearable: true,
      props: {
        filterable: true,
        valueOnClear: null,
        loading: userDirectory.loading,
      },
      options: orgAuditUserOptions(loginUsers.value, loginQuery.user_id),
    },
    ...(userDirectory.error
      ? [{
          key: 'user_id_fallback',
          label: T('OrgAuditUserIdFallback'),
          component: 'el-input',
          clearable: true,
          placeholder: T('OrgAuditUserIdFallbackPlaceholder'),
          props: {
            inputmode: 'numeric',
            autocomplete: 'off',
            'aria-invalid': loginFallbackErrorKey.value ? 'true' : undefined,
            'aria-describedby': loginFallbackErrorKey.value
              ? 'org-audit-user-id-fallback-error'
              : undefined,
          },
        }]
      : []),
  ])

  const connFilterFields = computed(() => [
    historyRangeField(T),
    {
      key: 'peer_id',
      label: T('Peer'),
      component: 'el-input',
      clearable: true,
      placeholder: T('PeerId'),
    },
    {
      key: 'from_peer',
      label: T('FromPeer'),
      component: 'el-input',
      clearable: true,
      placeholder: T('FromPeerId'),
    },
  ])

  const fileFilterFields = computed(() => [
    historyRangeField(T),
    {
      key: 'peer_id',
      label: T('Peer'),
      component: 'el-input',
      clearable: true,
      placeholder: T('PeerId'),
    },
    {
      key: 'from_peer',
      label: T('FromPeer'),
      component: 'el-input',
      clearable: true,
      placeholder: T('FromPeerId'),
    },
  ])

  const serverFilterFields = computed(() => [
    historyRangeField(T),
    {
      key: 'action',
      label: T('OrgAuditColumnAction'),
      component: 'el-select',
      clearable: true,
      props: { filterable: true, valueOnClear: null },
      options: serverAuditActionOptions(T, serverQuery.action),
    },
    {
      key: 'result',
      label: T('OrgAuditColumnResult'),
      component: 'el-select',
      clearable: true,
      props: { valueOnClear: null },
      options: serverAuditResultOptions(T, serverQuery.result),
    },
    {
      key: 'object_id',
      label: T('OrgAuditFilterObjectId'),
      component: 'el-input',
      clearable: true,
    },
    {
      key: 'object_guid',
      label: T('OrgAuditFilterObjectGuid'),
      component: 'el-input',
      clearable: true,
    },
  ])

  const loginColumns = computed(() => [
    { prop: 'client', label: T('LoginClient'), type: 'text' },
    { label: T('Peer'), type: 'text', slot: 'peer' },
    { label: T('Owner'), type: 'tag', slot: 'owner' },
    { prop: 'type', label: T('LoginMethod'), type: 'text' },
    { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
    { prop: 'platform', label: T('LoginPlatform'), type: 'text' },
    { prop: 'ip', label: T('Ip'), type: 'text' },
    { prop: 'uuid', label: T('Uuid'), type: 'text' },
    { prop: 'id', label: T('Id'), type: 'text' },
  ].map(column => sortableColumn(column, [...ORG_AUDIT_LOGIN_SORT_FIELDS])))

  const connColumns = computed(() => [
    { prop: 'peer_id', label: T('Peer'), type: 'text' },
    { prop: 'from_peer', label: T('FromPeer'), type: 'text' },
    { prop: 'from_name', label: T('FromName'), type: 'text' },
    { label: T('Type'), type: 'tag', slot: 'type' },
    { prop: 'created_at', label: T('CreatedAt'), type: 'date', minWidth: 330, slot: 'createdAt' },
    { prop: 'close_time', label: T('CloseTime'), type: 'date', minWidth: 190, slot: 'closeTime' },
    { prop: 'ip', label: T('Ip'), type: 'text' },
    { prop: 'uuid', label: T('Uuid'), type: 'text' },
    { prop: 'id', label: T('Id'), type: 'text' },
  ].map(column => sortableColumn(column, [...ORG_AUDIT_CONN_SORT_FIELDS])))

  const fileColumns = computed(() => [
    { label: T('Peer'), prop: 'peer_id', type: 'text' },
    { label: T('FromPeer'), prop: 'from_peer', type: 'text' },
    { label: T('FromName'), prop: 'from_name', type: 'text' },
    { label: T('Type'), type: 'tag', slot: 'type' },
    { label: T('CreatedAt'), prop: 'created_at', type: 'date', minWidth: 330, slot: 'createdAt' },
    { label: T('Num'), prop: 'num', type: 'number' },
    { label: T('FileInfo'), type: 'text', slot: 'fileInfo', wrap: true, minWidth: 300 },
    { label: T('Path'), prop: 'path', type: 'text' },
    { label: T('Ip'), prop: 'ip', type: 'text' },
    { label: T('Uuid'), prop: 'uuid', type: 'text' },
    { label: T('Id'), prop: 'id', type: 'text' },
  ].map(column => sortableColumn(column, [...ORG_AUDIT_FILE_SORT_FIELDS])))

  const serverColumns = computed(() => [
    { prop: 'created_at', label: T('OrgAuditColumnTime'), type: 'date', slot: 'createdAt', minWidth: 210 },
    { prop: 'action', label: T('OrgAuditColumnAction'), type: 'text', slot: 'action' },
    { prop: 'operator_user_id', label: T('OrgAuditColumnOperator'), type: 'text', slot: 'operator' },
    { prop: 'object_id', label: T('OrgAuditColumnObject'), type: 'text', slot: 'object' },
    { prop: 'result', label: T('OrgAuditColumnResult'), type: 'tag', slot: 'result' },
    { prop: 'context', label: T('OrgAuditColumnContext'), type: 'text', slot: 'context', minWidth: 260 },
  ])

  const loginErrorTitle = computed(() =>
    loginRes.list.length ? T('OrgRefreshFailedPrevious') : T('OrgAuditLoadFailed'))
  const loginErrorDetail = computed(() => {
    const key = loginErrorKey.value
    return key && key !== 'OrgAuditLoadFailed' ? T(key) : ''
  })
  const connErrorTitle = computed(() =>
    connRes.list.length ? T('OrgRefreshFailedPrevious') : T('OrgAuditLoadFailed'))
  const connErrorDetail = computed(() => {
    const key = connErrorKey.value
    return key && key !== 'OrgAuditLoadFailed' ? T(key) : ''
  })
  const fileErrorTitle = computed(() =>
    fileRes.list.length ? T('OrgRefreshFailedPrevious') : T('OrgAuditLoadFailed'))
  const fileErrorDetail = computed(() => {
    const key = fileErrorKey.value
    return key && key !== 'OrgAuditLoadFailed' ? T(key) : ''
  })
  const serverErrorTitle = computed(() =>
    serverRes.list.length ? T('OrgRefreshFailedPrevious') : T('OrgAuditLoadFailed'))
  const serverErrorDetail = computed(() => {
    const key = serverErrorKey.value
    return key && key !== 'OrgAuditLoadFailed' ? T(key) : ''
  })

  const loginHandlerQuery = (): void => {
    if (loginFallbackErrorKey.value) return
    if (loginQuery.page === 1) {
      void getLoginList()
    } else {
      loginQuery.page = 1
    }
  }
  const connHandlerQuery = (): void => {
    if (connQuery.page === 1) {
      void getConnList()
    } else {
      connQuery.page = 1
    }
  }
  const fileHandlerQuery = (): void => {
    if (fileQuery.page === 1) {
      void getFileList()
    } else {
      fileQuery.page = 1
    }
  }
  const serverHandlerQuery = (): void => {
    if (serverQuery.page === 1) {
      void getServerList()
    } else {
      serverQuery.page = 1
    }
  }

  const changeLoginSort = (event: SortEvent | null | undefined): void => {
    applyServerSort(loginQuery, event, [...ORG_AUDIT_LOGIN_SORT_FIELDS], loginHandlerQuery, 'created_at', 'desc')
  }
  const changeConnSort = (event: SortEvent | null | undefined): void => {
    applyServerSort(connQuery, event, [...ORG_AUDIT_CONN_SORT_FIELDS], connHandlerQuery, 'created_at', 'desc')
  }
  const changeFileSort = (event: SortEvent | null | undefined): void => {
    applyServerSort(fileQuery, event, [...ORG_AUDIT_FILE_SORT_FIELDS], fileHandlerQuery, 'created_at', 'desc')
  }

  const ensureTabLoaded = (tab: OrgAuditTab): void => {
    if (loadedTabs[tab]) return
    loadedTabs[tab] = true
    if (tab === 'login') {
      void loadLoginUsers()
      void getLoginList()
    } else if (tab === 'connections') {
      void getConnList()
    } else if (tab === 'files') {
      void getFileList()
    } else {
      void getServerList()
    }
  }

  const changeTab = (value: string | number | undefined): void => {
    const next = parseOrgAuditTab(value)
    if (next === activeTab.value) return
    activeTab.value = next
    ensureTabLoaded(next)
    const target = orgAuditTabLocation(next, orgStore.isGlobalAdmin, orgStore.selectedOrgId)
    if (router.resolve(target).fullPath !== route.fullPath) void router.replace(target)
  }

  const refreshActive = async (): Promise<void> => {
    if (activeTab.value === 'login') {
      await Promise.all([getLoginList(), loadLoginUsers()])
    } else if (activeTab.value === 'connections') {
      await getConnList()
    } else if (activeTab.value === 'files') {
      await getFileList()
    } else {
      await getServerList()
    }
  }

  watch(() => route.query.tab, value => {
    if (route.name !== 'OrgAudit') return
    const next = parseOrgAuditTab(value)
    if (next === activeTab.value) return
    activeTab.value = next
    ensureTabLoaded(next)
  })

  watch(() => userDirectory.error, error => {
    if (error) return
    const fallback = loginQuery.user_id_fallback
    if (typeof fallback !== 'string' || !fallback.trim()) return
    const parsed = parseOrgAuditUserIdFallback(fallback)
    if (parsed !== null) loginQuery.user_id = parsed
    loginQuery.user_id_fallback = ''
  })

  watch(() => loginQuery.page, () => { if (loadedTabs.login) void getLoginList() })
  watch(() => loginQuery.page_size, () => { if (loadedTabs.login) loginHandlerQuery() })
  watch(() => connQuery.page, () => { if (loadedTabs.connections) void getConnList() })
  watch(() => connQuery.page_size, () => { if (loadedTabs.connections) connHandlerQuery() })
  watch(() => fileQuery.page, () => { if (loadedTabs.files) void getFileList() })
  watch(() => fileQuery.page_size, () => { if (loadedTabs.files) fileHandlerQuery() })
  watch(() => serverQuery.page, () => { if (loadedTabs.server) void getServerList() })
  watch(() => serverQuery.page_size, () => { if (loadedTabs.server) serverHandlerQuery() })

  onMounted(() => {
    ensureTabLoaded(activeTab.value)
  })
</script>

<style scoped lang="scss">
.org-audit {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-audit__notice {
  margin-bottom: var(--space-1);
}

.org-audit__directory {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  margin-bottom: var(--space-3);
  min-width: 0;
}

.org-audit__alert {
  margin-bottom: var(--space-1);
}

.org-audit__error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  color: var(--color-danger);
  overflow-wrap: anywhere;
}

.org-audit__status {
  margin: 0 0 var(--space-2);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.org-audit__field-error {
  margin: var(--space-1) 0 0;
  color: var(--color-danger);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.org-audit__file-list,
.org-audit__file-dialog-list {
  display: grid;
  gap: var(--space-1);
  margin: 0;
  padding: 0;
  list-style: none;
}

.org-audit__file-item {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  gap: var(--space-2);
  align-items: center;
  padding: var(--space-1) var(--space-2);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
  font-size: var(--font-size-secondary);
}

.org-audit__file-name {
  min-width: 0;
}

.org-audit__file-size {
  color: var(--color-muted);
  font-variant-numeric: tabular-nums;
}

.org-audit__more-files {
  margin-top: var(--space-1);
}

.org-audit__file-dialog-close {
  width: 100%;
  margin-top: var(--space-4);
}
</style>
