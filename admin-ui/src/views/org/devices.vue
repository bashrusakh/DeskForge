<template>
  <div class="org-devices" :aria-busy="listRes.loading">
    <page-header :title="T('OrgDevices')" :subtitle="T('OrgDevicesHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="listRes.loading" :disabled="listRes.loading" @click="refreshAll">
          {{ T('Refresh') }}
        </el-button>
      </template>
    </page-header>

    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery" />

      <div
          v-if="ownerDirectory.loading || ownerDirectory.error || groupDirectory.loading || groupDirectory.error"
          class="org-devices__directories"
      >
        <div v-if="ownerDirectory.loading || ownerDirectory.error" class="org-devices__directory">
          <span class="org-devices__directory-label">{{ T('Owner') }}</span>
          <el-alert
              v-if="ownerDirectory.error"
              class="org-devices__alert"
              type="warning"
              :closable="false"
              show-icon
              role="alert"
              :title="ownerDirectoryErrorText"
              :description="T('OrgDevicesOwnerDirectoryFallback')"
          />
          <directory-feedback :state="ownerDirectory" @retry="loadUsers" />
        </div>
        <div v-if="groupDirectory.loading || groupDirectory.error" class="org-devices__directory">
          <span class="org-devices__directory-label">{{ T('DeviceGroup') }}</span>
          <el-alert
              v-if="groupDirectory.error"
              class="org-devices__alert"
              type="warning"
              :closable="false"
              show-icon
              role="alert"
              :title="groupDirectoryErrorText"
              :description="T('OrgDevicesGroupDirectoryFallback')"
          />
          <directory-feedback :state="groupDirectory" @retry="loadGroups" />
        </div>
      </div>

      <div v-if="listRes.error" class="org-devices__error" role="alert">
        <span>{{ T('OrgDevicesLoadFailed') }}</span>
        <span v-if="listErrorDetail">{{ listErrorDetail }}</span>
        <el-button text native-type="button" @click="getList">{{ T('Refresh') }}</el-button>
      </div>

      <div v-if="!listRes.error" class="org-devices__snapshot" role="status">
        <template v-if="snapshotAt">
          <template v-if="listRes.loading && !listRes.refreshing">
            <span>{{ T('DeviceSnapshotAt', { time: '—' }) }}</span>
          </template>
          <template v-else-if="snapshotShort && snapshotFull">
            <span class="org-devices__snapshot-time">
              <cell-text
                  :text="T('DeviceSnapshotAt', { time: snapshotShort })"
                  :detail="T('DeviceSnapshotAt', { time: snapshotFull })"
                  always-hint
              />
            </span>
          </template>
          <template v-else>
            <span>{{ T('DeviceSnapshotAt', { time: snapshotShort || '—' }) }}</span>
          </template>
          <span v-if="snapshotStale && (!listRes.loading || listRes.refreshing)" class="org-devices__snapshot-stale">
            · {{ T('DeviceSnapshotStale') }}
          </span>
        </template>
        <template v-else>{{ T('DashboardPresenceSnapshotUnavailable') }}</template>
      </div>

      <data-table
          v-show="!listRes.error"
          table-id="org.devices"
          :data="listRes.list"
          :loading="listRes.loading"
          :default-sort="defaultSort"
          row-key="row_id"
          :columns="columns"
          @sort-change="changeSort"
      >
        <template #id="{ row }">
          <copyable-text v-if="row.id" :text="row.id" />
          <span v-else class="data-table__cell-meta">—</span>
        </template>
        <template #status="{ row }">
          <peer-presence :status="presence(row)" />
        </template>
        <template #ownerGroup="{ row }">
          <div class="data-table__cell-stack">
            <div class="data-table__cell-inline">
              <el-tag v-if="row.user_id" :type="peerAssignmentStateTagType(row.assignment_state)">
                <cell-text :text="peerOwnerLabel(row.user_id, users) || '—'" />
              </el-tag>
              <span v-else class="data-table__cell-meta">—</span>
              <span v-if="row.user_id || row.assignment_state" class="data-table__cell-meta">
                {{ T(peerAssignmentStateKey(row.assignment_state)) }}
              </span>
            </div>
            <div class="data-table__cell-inline">
              <el-tag v-if="row.group_id">
                <cell-text :text="peerGroupLabel(row.group_id, deviceGroups) || '—'" />
              </el-tag>
              <span v-else class="data-table__cell-meta">—</span>
            </div>
          </div>
        </template>
        <template #registration="{ row }">
          <div class="data-table__cell-stack">
            <el-tag :type="orgDeviceMatchStateTagType(row.match_state)">
              {{ T(orgDeviceMatchStateKey(row.match_state)) }}
            </el-tag>
            <div v-if="row.quarantine_reason" class="data-table__cell-meta">
              <cell-text :text="row.quarantine_reason" />
            </div>
          </div>
        </template>
        <template #hbbsStatus="{ row }">
          <disclosure-tooltip
              :content="deviceStatusHint(row)"
              :label="deviceStatusLabel(row)"
              placement="top"
          >
            <el-tag :type="deviceStatusTagType(row)">
              {{ deviceStatusLabel(row) }}
            </el-tag>
          </disclosure-tooltip>
        </template>
        <template #lastOnlineTime="{ row }">
          <cell-text :text="lastSeenAbsolute(row) || '—'" />
        </template>
        <template #createdAt="{ row }">
          <cell-text :text="formatTime(row.created_at)" />
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="deviceRowActions(row)" />
        </template>
      </data-table>

      <template #footer>
        <span class="list-footer__count">
          {{ (listRes.loading && !listRes.refreshing) || listRes.error ? '—' : T('RecordCount', { count: listRes.total }) }}
        </span>
        <el-pagination
            background
            layout="prev, pager, next, sizes, jumper"
            :page-sizes="pageSizes"
            v-model:page-size="listQuery.page_size"
            v-model:current-page="listQuery.page"
            :total="listRes.total"
        />
      </template>
    </page-section>

    <org-device-detail-drawer
        v-model="detailDrawerVisible"
        :row-id="detailRowId"
        :users="users"
        :groups="deviceGroups"
    />

    <app-dialog
        v-if="canAssignDevices"
        v-model="assignDialog.visible"
        :title="T('PeerAssignTitle')"
        :loading="assignDialog.submitting"
        width="640"
        @confirm="submitAssign"
    >
      <el-form
          class="org-devices__dialog-form"
          label-position="top"
          :disabled="assignDialog.submitting"
          @submit.prevent="submitAssign"
      >
        <el-form-item :label="T('Id')">
          <el-input :model-value="assignDialog.deviceLabel" readonly />
        </el-form-item>
        <el-form-item :label="T('PeerAssignState')">
          <el-tag :type="peerAssignmentStateTagType(assignDialog.assignmentState)">
            {{ T(peerAssignmentStateKey(assignDialog.assignmentState)) }}
          </el-tag>
        </el-form-item>
        <p class="org-devices__hint">{{ T('PeerAssignmentStateHint') }}</p>

        <el-form-item :label="T('PeerAssignUser')">
          <el-select v-model="assignDialog.userId" filterable :loading="ownerDirectory.loading">
            <el-option :value="0" :label="T('PeerAssignUnassignUser')" />
            <el-option
                v-for="option in ownerSelectOptions"
                :key="option.id"
                :value="option.id"
                :label="ownerOptionLabel(option)"
                :disabled="option.disabled"
            />
          </el-select>
          <directory-feedback
              v-if="ownerDirectory.loading || ownerDirectory.error"
              :state="ownerDirectory"
              @retry="loadUsers"
          />
          <el-alert
              v-if="ownerDirectory.error"
              class="org-devices__alert"
              type="warning"
              :closable="false"
              show-icon
              role="alert"
              :title="ownerDirectoryErrorText"
              :description="T('OrgDevicesOwnerDirectoryFallback')"
          />
        </el-form-item>
        <el-form-item
            v-if="ownerDirectory.error"
            :label="T('OrgDeviceOwnerIdFallback')"
            :error="ownerFallbackErrorText || undefined"
        >
          <el-input v-model="assignDialog.ownerFallbackId" inputmode="numeric" autocomplete="off" />
          <p class="org-devices__hint">{{ T('OrgDeviceOwnerIdFallbackHelp') }}</p>
        </el-form-item>

        <el-form-item :label="T('PeerAssignGroup')">
          <el-select v-model="assignDialog.groupId" filterable :loading="groupDirectory.loading">
            <el-option :value="0" :label="T('PeerAssignClearGroup')" />
            <el-option
                v-for="option in groupSelectOptions"
                :key="option.id"
                :value="option.id"
                :label="option.label"
            />
          </el-select>
          <directory-feedback
              v-if="groupDirectory.loading || groupDirectory.error"
              :state="groupDirectory"
              @retry="loadGroups"
          />
          <el-alert
              v-if="groupDirectory.error"
              class="org-devices__alert"
              type="warning"
              :closable="false"
              show-icon
              role="alert"
              :title="groupDirectoryErrorText"
              :description="T('OrgDevicesGroupDirectoryFallback')"
          />
        </el-form-item>
        <el-form-item
            v-if="groupDirectory.error"
            :label="T('OrgDeviceGroupIdFallback')"
            :error="groupFallbackErrorText || undefined"
        >
          <el-input v-model="assignDialog.groupFallbackId" inputmode="numeric" autocomplete="off" />
          <p class="org-devices__hint">{{ T('OrgDeviceGroupIdFallbackHelp') }}</p>
        </el-form-item>

        <el-form-item v-if="assignCanVerifyOwner">
          <el-checkbox v-model="assignDialog.verifyOwner">{{ T('PeerAssignVerifyOwner') }}</el-checkbox>
          <p class="org-devices__hint">{{ T('PeerAssignVerifyOwnerHint') }}</p>
        </el-form-item>

        <el-alert
            v-if="assignDialog.errorKey"
            class="org-devices__alert"
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T(assignDialog.errorKey)"
        />
      </el-form>
    </app-dialog>

    <app-dialog
        v-if="canDeleteDevices"
        v-model="deleteDialog.visible"
        :title="T('OrgDeviceDeleteTitle')"
        :loading="deleteDialog.submitting"
        danger
        :confirm-text="T('Delete')"
        @confirm="submitDelete"
    >
      <div class="org-devices__dialog-body">
        <p class="org-devices__dialog-text">
          {{ T('PeerDeleteConfirm', { id: deleteDialog.deviceLabel }) }}
        </p>
        <el-alert
            v-if="deleteDialog.errorKey"
            class="org-devices__alert"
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
  import { ElMessage, ElMessageBox } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { orgDeviceGroupList, orgPeerAssign, orgPeerDelete, orgPeerList, orgPeerStatus, orgUsers as fetchOrgUsers } from '@/api/client'
  import type { OrgPeerAssignBody } from '@/types/api'
  import { loadOrgUserDirectoryRows } from '@/utils/orgDirectory.ts'
  import { loadDirectoryRows } from '@/utils/directoryRows.ts'
  import { normalizeDeviceId } from '@/utils/deviceConnection.ts'
  import { peerInstant, peerMatchStateKey } from '@/utils/peerPresence.ts'
  import {
    applyServerSort,
    sortableColumn,
    type ListState,
    type SortEvent,
  } from '@/utils/serverSort.ts'
  import { useDisplayTime } from '@/composables/useDisplayTime.ts'
  import { usePeerSnapshot } from '@/composables/usePeerSnapshot.ts'
  import PeerPresence from '@/components/ui/PeerPresence.vue'
  import CellText from '@/components/ui/CellText.vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import DisclosureTooltip from '@/components/ui/DisclosureTooltip.vue'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import OrgDeviceDetailDrawer from './components/OrgDeviceDetailDrawer.vue'
  import {
    peerAssignmentStateKey,
    peerAssignmentStateTagType,
    peerGroupLabel,
    peerHbbsStatus,
    peerHbbsStatusKey,
    peerHbbsStatusTagType,
    peerOwnerLabel,
    peerAssignPayload,
    deleteOutcomeMessageKey,
    PEER_STATUS_DISABLED,
    PEER_STATUS_ENABLED,
    type PeerManagementRow,
  } from '@/views/peer/peerManagement'
  import { ORG_PERMISSION } from '@/utils/orgPermissions'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import {
    ORG_DEVICE_PAGE_SIZES,
    ORG_DEVICE_SORT_FIELDS,
    buildOrgPeerDeletePayload,
    buildOrgPeerStatusPayload,
    nonNegativeOrgDeviceId,
    orgDeviceActionState,
    orgDeviceGroupOptions,
    orgDeviceListQuery,
    orgDeviceMatchStateKey,
    orgDeviceMatchStateTagType,
    orgDeviceOwnerOptions,
    orgDeviceStatusHint,
    orgPeerAssignErrorKey,
    parseOrgDeviceIdFallback,
    parseOrgDeviceRowId,
    resolveOrgPeerAssignSelection,
    type OrgDeviceDirectoryGroup,
    type OrgDeviceDirectoryUser,
    type OrgDeviceGroupOption,
    type OrgDeviceOwnerOption,
  } from './orgDevices'

  interface OrgDeviceRow extends PeerManagementRow {
    id?: string
    hostname?: string
    alias?: string
    username?: string
    uuid?: string
    last_online_ip?: string
    last_online_time?: number
    last_hbbs_seen?: number
    last_sysinfo_at?: number
    created_at?: string
    updated_at?: string
    presence?: string
    quarantine_reason?: string
    user_id?: number | null
    group_id?: number | null
    assignment_state?: number | null
    match_state?: number | null
    hbbs_status?: number | null
    hbbs_status_at?: number | null
    [key: string]: unknown
  }

  type DeviceUserRow = OrgDeviceDirectoryUser & { id: number }
  type DeviceGroupRow = OrgDeviceDirectoryGroup & { id: number }

  const orgStore = useOrgStore()
  const display = useDisplayTime()

  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: '',
    sort_order: '',
    id: '',
    hostname: '',
    alias: '',
    username: '',
    ip: '',
    presence: null as string | null,
    match_state: null as number | null,
    assignment_state: null as number | null,
    group_id: null as number | null,
    time_ago: null as number | null,
    uuids: '',
  })
  const pageSizes = [...ORG_DEVICE_PAGE_SIZES]
  const listRes = reactive<ListState<OrgDeviceRow>>({
    list: [],
    total: 0,
    loading: false,
    error: false,
  })
  const listErrorKey = ref('')
  const users = ref<DeviceUserRow[]>([])
  const deviceGroups = ref<DeviceGroupRow[]>([])
  const ownerDirectory = reactive({ loading: false, error: false })
  const groupDirectory = reactive({ loading: false, error: false })
  const ownerErrorKey = ref('')
  const groupErrorKey = ref('')

  const fetchList = async (params: Record<string, unknown>) => {
    try {
      const res = await orgPeerList(orgDeviceListQuery(params), {
        skipErrorMessage: true,
        skipAuthRedirect: true,
      })
      listErrorKey.value = ''
      return res
    } catch (error) {
      const key = orgErrorKey(error, orgStore.license)
      listErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgDevicesLoadFailed' : key
      throw error
    }
  }

  const {
    getList,
    presence,
    snapshotAt,
    snapshotStale,
    lastSeenAbsolute,
  } = usePeerSnapshot(listQuery, listRes, fetchList)

  const snapshotShort = computed(() => snapshotAt.value
    ? display.formatDateTime(snapshotAt.value, { fallback: '—' })
    : null)
  const snapshotFull = computed(() => snapshotAt.value
    ? display.formatDateTime(snapshotAt.value, { withTimeZone: true, fallback: '—' })
    : null)
  const defaultSort = computed<{ prop?: string; order?: 'ascending' | 'descending' }>(() =>
    listQuery.sort_by
      ? { prop: listQuery.sort_by, order: listQuery.sort_order === 'desc' ? 'descending' : 'ascending' }
      : {})

  const listErrorDetail = computed(() =>
    listErrorKey.value && listErrorKey.value !== 'OrgDevicesLoadFailed' ? T(listErrorKey.value) : '')
  const ownerDirectoryErrorText = computed(() =>
    T(ownerErrorKey.value || 'OrgDevicesOwnerDirectoryUnavailable'))
  const groupDirectoryErrorText = computed(() =>
    T(groupErrorKey.value || 'OrgDevicesGroupDirectoryUnavailable'))
  const formatTime = (value: unknown): string => display.formatDateTime(value, { fallback: '—' })

  const loadUsers = async (): Promise<void> => {
    if (ownerDirectory.loading) return
    ownerDirectory.loading = true
    try {
      const rows = await loadOrgUserDirectoryRows(params => fetchOrgUsers(params, {
        skipErrorMessage: true,
        skipAuthRedirect: true,
      }))
      users.value = rows.map(row => ({
        id: row.id,
        username: row.username,
        status: row.status,
      }))
      ownerDirectory.error = false
      ownerErrorKey.value = ''
      if (assignDialog.visible && assignDialog.ownerFallbackId.trim()) {
        const parsed = parseOrgDeviceIdFallback(assignDialog.ownerFallbackId)
        if (parsed !== null) {
          assignDialog.userId = parsed
          assignDialog.ownerFallbackId = ''
        }
      }
    } catch (error) {
      users.value = []
      ownerDirectory.error = true
      const key = orgErrorKey(error, orgStore.license)
      ownerErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgDevicesOwnerDirectoryUnavailable' : key
    } finally {
      ownerDirectory.loading = false
    }
  }

  const loadGroups = async (): Promise<void> => {
    if (groupDirectory.loading) return
    groupDirectory.loading = true
    try {
      const rows = await loadDirectoryRows<DeviceGroupRow>(
        params => orgDeviceGroupList(params, {
          skipErrorMessage: true,
          skipAuthRedirect: true,
        }),
      )
      deviceGroups.value = rows
      groupDirectory.error = false
      groupErrorKey.value = ''
      if (assignDialog.visible && assignDialog.groupFallbackId.trim()) {
        const parsed = parseOrgDeviceIdFallback(assignDialog.groupFallbackId)
        if (parsed !== null) {
          assignDialog.groupId = parsed
          assignDialog.groupFallbackId = ''
        }
      }
    } catch (error) {
      deviceGroups.value = []
      groupDirectory.error = true
      const key = orgErrorKey(error, orgStore.license)
      groupErrorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgDevicesGroupDirectoryUnavailable' : key
    } finally {
      groupDirectory.loading = false
    }
  }

  const refreshAll = async (): Promise<void> => {
    await Promise.all([getList(), loadUsers(), loadGroups()])
  }

  const handlerQuery = (): void => {
    listQuery.id = normalizeDeviceId(listQuery.id)
    if (listQuery.page === 1) {
      void getList()
    } else {
      listQuery.page = 1
    }
  }
  const changeSort = (event: SortEvent | null | undefined): void => {
    applyServerSort(listQuery, event, [...ORG_DEVICE_SORT_FIELDS], handlerQuery, '')
  }

  const timeFilters = computed(() => [
    { text: T('MinutesLess', { param: 1 }), value: -60 },
    { text: T('HoursLess', { param: 1 }), value: -3600 },
    { text: T('DaysLess', { param: 1 }), value: -86400 },
    { text: T('MinutesAgo', { param: 1 }), value: 60 },
    { text: T('HoursAgo', { param: 1 }), value: 3600 },
    { text: T('DaysAgo', { param: 1 }), value: 86400 },
    { text: T('MonthsAgo', { param: 1 }), value: 2592000 },
  ])
  const groupFilterOptions = computed(() => [
    { value: 0, label: T('UngroupedDevices') },
    ...orgDeviceGroupOptions(deviceGroups.value, listQuery.group_id).map(option => ({
      value: option.id,
      label: option.label,
    })),
  ])
  const filterFields = computed(() => [
    { key: 'id', label: T('Id'), component: 'el-input' },
    { key: 'hostname', label: T('Hostname'), component: 'el-input' },
    { key: 'alias', label: T('Alias'), component: 'el-input' },
    { key: 'username', label: T('Username'), component: 'el-input' },
    {
      key: 'group_id',
      label: T('DeviceGroup'),
      component: 'el-select',
      props: {
        filterable: true,
        valueOnClear: null,
        loading: groupDirectory.loading,
      },
      options: groupFilterOptions.value,
    },
    {
      key: 'presence',
      label: T('Status'),
      component: 'el-select',
      props: { valueOnClear: null },
      options: [
        { value: 'online', label: T('DeviceOnline') },
        { value: 'offline', label: T('DeviceOffline') },
        { value: 'unknown', label: T('DashboardUnknown') },
      ],
    },
    {
      key: 'match_state',
      label: T('DeviceRegistrationState'),
      component: 'el-select',
      props: { valueOnClear: null },
      options: [0, 1, 2, 3].map(value => ({ value, label: T(peerMatchStateKey(value)) })),
    },
    { key: 'ip', label: T('LastOnlineIp'), component: 'el-input', advanced: true },
    {
      key: 'assignment_state',
      label: T('PeerAssignState'),
      component: 'el-select',
      advanced: true,
      props: { valueOnClear: null },
      options: [0, 1, 2].map(value => ({ value, label: T(peerAssignmentStateKey(value)) })),
    },
    { key: 'uuids', label: T('Uuid'), component: 'el-input', advanced: true },
    {
      key: 'time_ago',
      label: T('DeviceLastOnline'),
      component: 'el-select',
      advanced: true,
      options: timeFilters.value.map(item => ({
        value: item.value,
        label: item.text,
      })),
    },
  ])

  const columns = computed(() => [
    { prop: 'id', label: T('Id'), type: 'text', slot: 'id' },
    { label: T('Status'), type: 'status', slot: 'status' },
    { prop: 'hostname', label: T('Hostname'), type: 'text' },
    { prop: 'alias', label: T('Alias'), type: 'text' },
    { label: T('OwnerGroup'), type: 'tag', slot: 'ownerGroup' },
    { prop: 'match_state', label: T('DeviceRegistrationState'), type: 'tag', slot: 'registration' },
    { prop: 'hbbs_status', label: T('DeviceStatus'), type: 'status', slot: 'hbbsStatus' },
    { prop: 'username', label: T('Username'), type: 'text' },
    { prop: 'last_online_time', label: T('LastOnlineTime'), type: 'date', slot: 'lastOnlineTime' },
    { prop: 'created_at', label: T('CreatedAt'), type: 'date', slot: 'createdAt' },
    { label: T('Actions'), type: 'actions', slot: 'rowActions' },
  ].map(column => sortableColumn(column, [...ORG_DEVICE_SORT_FIELDS])))

  const deviceStatusLabel = (row: PeerManagementRow): string =>
    T(peerHbbsStatusKey(peerHbbsStatus(row)))
  const deviceStatusTagType = (row: PeerManagementRow): string =>
    peerHbbsStatusTagType(peerHbbsStatus(row))
  const deviceStatusHint = (row: PeerManagementRow): string => {
    const confirmedAt = peerInstant(row.hbbs_status_at, {
      locale: display.locale.value,
      timeZone: display.timeZone.value,
      withTimeZone: true,
    })
    return orgDeviceStatusHint(row, confirmedAt, (key, params) => T(key, params))
  }

  const detailDrawerVisible = ref(false)
  const detailRowId = ref<number | null>(null)
  const openDetail = (row: OrgDeviceRow): void => {
    const id = parseOrgDeviceRowId(row.row_id)
    if (id === null) return
    detailRowId.value = id
    detailDrawerVisible.value = true
  }

  const canUpdateDevices = computed(() => orgStore.can(ORG_PERMISSION.devicesUpdate))
  const canAssignDevices = computed(() => orgStore.can(ORG_PERMISSION.devicesAssign))
  const canDeleteDevices = computed(() => orgStore.can(ORG_PERMISSION.devicesDelete))

  const pendingStatus = reactive(new Set<number>())
  const changeStatus = async (row: OrgDeviceRow, status: number): Promise<void> => {
    if (!canUpdateDevices.value) return
    const state = orgDeviceActionState(row)
    const id = parseOrgDeviceRowId(row.row_id)
    if (id === null || !state.matched || pendingStatus.has(id)) return
    if ((status === PEER_STATUS_ENABLED && state.enableDisabled) ||
        (status === PEER_STATUS_DISABLED && state.disableDisabled)) return
    const payload = buildOrgPeerStatusPayload(id, status)
    if (!payload) return
    pendingStatus.add(id)
    try {
      const confirmed = await ElMessageBox.confirm(
        T(status === PEER_STATUS_DISABLED ? 'PeerDisableConfirm' : 'PeerEnableConfirm', {
          id: row.id || `#${id}`,
          current: T(peerHbbsStatusKey(peerHbbsStatus(row))),
        }),
        {
          confirmButtonText: T('Confirm'),
          cancelButtonText: T('Cancel'),
          type: 'warning',
        },
      ).catch(() => false)
      if (!confirmed) return
      const res = await orgPeerStatus(payload, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        ElMessage.error(T(ORG_ERROR_FALLBACK))
        return
      }
      ElMessage.success(T(status === PEER_STATUS_DISABLED ? 'PeerDisabled' : 'PeerEnabled'))
      orgStore.invalidateMutationCaches()
      await getList()
    } catch (error) {
      ElMessage.error(T(orgErrorKey(error, orgStore.license)))
    } finally {
      pendingStatus.delete(id)
    }
  }

  const assignDialog = reactive({
    visible: false,
    row: null as OrgDeviceRow | null,
    deviceLabel: '',
    assignmentState: 0,
    userId: 0,
    groupId: 0,
    ownerFallbackId: '',
    groupFallbackId: '',
    verifyOwner: false,
    errorKey: '',
    submitting: false,
  })
  watch(() => assignDialog.visible, visible => {
    if (visible) return
    assignDialog.row = null
    assignDialog.ownerFallbackId = ''
    assignDialog.groupFallbackId = ''
    assignDialog.errorKey = ''
  })
  const ownerSelectOptions = computed<OrgDeviceOwnerOption[]>(() =>
    orgDeviceOwnerOptions(users.value, assignDialog.userId))
  const groupSelectOptions = computed<OrgDeviceGroupOption[]>(() =>
    orgDeviceGroupOptions(deviceGroups.value, assignDialog.groupId))
  const ownerOptionLabel = (option: OrgDeviceOwnerOption): string =>
    option.blocked ? T('OrgDeviceOwnerBlockedOption', { username: option.label }) : option.label
  const assignCanVerifyOwner = computed(() =>
    assignDialog.assignmentState === 1 && Number(assignDialog.row?.user_id) > 0)
  const ownerFallbackErrorText = computed(() => {
    if (!ownerDirectory.error || !assignDialog.ownerFallbackId.trim()) return ''
    return parseOrgDeviceIdFallback(assignDialog.ownerFallbackId) === null
      ? T('OrgDeviceOwnerIdInvalid')
      : ''
  })
  const groupFallbackErrorText = computed(() => {
    if (!groupDirectory.error || !assignDialog.groupFallbackId.trim()) return ''
    return parseOrgDeviceIdFallback(assignDialog.groupFallbackId) === null
      ? T('OrgDeviceGroupIdInvalid')
      : ''
  })

  const openAssign = (row: OrgDeviceRow): void => {
    if (!canAssignDevices.value || !orgDeviceActionState(row).matched) return
    const id = parseOrgDeviceRowId(row.row_id)
    if (id === null) return
    assignDialog.row = row
    assignDialog.deviceLabel = row.id || `#${id}`
    assignDialog.assignmentState = nonNegativeOrgDeviceId(row.assignment_state) ?? 0
    assignDialog.userId = nonNegativeOrgDeviceId(row.user_id) ?? 0
    assignDialog.groupId = nonNegativeOrgDeviceId(row.group_id) ?? 0
    assignDialog.ownerFallbackId = ''
    assignDialog.groupFallbackId = ''
    assignDialog.verifyOwner = false
    assignDialog.errorKey = ''
    assignDialog.submitting = false
    assignDialog.visible = true
  }

  const submitAssign = async (): Promise<void> => {
    if (!canAssignDevices.value || assignDialog.submitting || !assignDialog.row) return
    assignDialog.errorKey = ''
    const rowId = parseOrgDeviceRowId(assignDialog.row.row_id)
    if (rowId === null) return
    const resolution = resolveOrgPeerAssignSelection({
      row: assignDialog.row,
      userId: assignDialog.userId,
      groupId: assignDialog.groupId,
      userDirectoryFailed: ownerDirectory.error,
      groupDirectoryFailed: groupDirectory.error,
      userFallbackId: assignDialog.ownerFallbackId,
      groupFallbackId: assignDialog.groupFallbackId,
    })
    if (!resolution.ok) {
      assignDialog.errorKey = orgPeerAssignErrorKey(resolution.reason)
      return
    }
    const payload = peerAssignPayload(
      assignDialog.row,
      resolution.userId,
      resolution.groupId,
      assignDialog.verifyOwner,
    )
    if (Object.keys(payload).length === 1) {
      ElMessage.info(T('PeerAssignNoChanges'))
      return
    }
    const body: OrgPeerAssignBody = { ...payload, row_id: rowId }
    assignDialog.submitting = true
    try {
      const res = await orgPeerAssign(body, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        assignDialog.errorKey = ORG_ERROR_FALLBACK
        return
      }
      assignDialog.visible = false
      orgStore.invalidateMutationCaches()
      await getList()
      if (res.data?.assignment_state === 1) {
        ElMessage.warning(T('PeerAssignStillUnverified'))
      } else {
        ElMessage.success(T('OperationSuccess'))
      }
    } catch (error) {
      assignDialog.errorKey = orgErrorKey(error, orgStore.license)
    } finally {
      assignDialog.submitting = false
    }
  }

  const deleteDialog = reactive({
    visible: false,
    rowId: 0,
    deviceLabel: '',
    submitting: false,
    errorKey: '',
  })
  watch(() => deleteDialog.visible, visible => {
    if (visible) return
    deleteDialog.errorKey = ''
  })
  const openDelete = (row: OrgDeviceRow): void => {
    if (!canDeleteDevices.value || !orgDeviceActionState(row).matched) return
    const id = parseOrgDeviceRowId(row.row_id)
    if (id === null) return
    deleteDialog.rowId = id
    deleteDialog.deviceLabel = row.id || `#${id}`
    deleteDialog.errorKey = ''
    deleteDialog.submitting = false
    deleteDialog.visible = true
  }
  const submitDelete = async (): Promise<void> => {
    if (!canDeleteDevices.value || deleteDialog.submitting) return
    deleteDialog.errorKey = ''
    const payload = buildOrgPeerDeletePayload(deleteDialog.rowId)
    if (!payload) return
    deleteDialog.submitting = true
    try {
      const res = await orgPeerDelete(payload, { skipErrorMessage: true, skipAuthRedirect: true })
      if (res?.code !== 0) {
        deleteDialog.errorKey = ORG_ERROR_FALLBACK
        return
      }
      deleteDialog.visible = false
      const outcome = res.data
      ElMessage[outcome?.result === 'deleted' ? 'success' : 'warning'](
        T(deleteOutcomeMessageKey(outcome)),
      )
      orgStore.invalidateMutationCaches()
      await getList()
    } catch (error) {
      deleteDialog.errorKey = orgErrorKey(error, orgStore.license)
    } finally {
      deleteDialog.submitting = false
    }
  }

  const deviceRowActions = (row: OrgDeviceRow) => {
    const state = orgDeviceActionState(row)
    const id = parseOrgDeviceRowId(row.row_id)
    const busy = id !== null && pendingStatus.has(id)
    return [
      { id: 'details', label: T('OrgDeviceDetails'), run: () => openDetail(row), disabled: id === null },
      {
        id: 'enableDevice',
        label: T('EnableDevice'),
        run: () => changeStatus(row, PEER_STATUS_ENABLED),
        visible: state.matched && canUpdateDevices.value,
        disabled: id === null || state.enableDisabled || busy,
        loading: busy,
      },
      {
        id: 'disableDevice',
        label: T('DisableDevice'),
        run: () => changeStatus(row, PEER_STATUS_DISABLED),
        visible: state.matched && canUpdateDevices.value,
        disabled: id === null || state.disableDisabled || busy,
        loading: busy,
      },
      {
        id: 'assign',
        label: T('Assign'),
        run: () => openAssign(row),
        visible: state.matched && canAssignDevices.value,
        disabled: id === null || busy,
      },
      {
        id: 'delete',
        label: T('Delete'),
        danger: true,
        run: () => openDelete(row),
        visible: state.matched && canDeleteDevices.value,
        disabled: id === null || busy,
      },
    ]
  }

  onMounted(() => {
    void loadUsers()
    void loadGroups()
    void getList()
  })
  watch(() => listQuery.page, () => { void getList() })
  watch(() => listQuery.page_size, handlerQuery)
</script>

<style scoped lang="scss">
.org-devices {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-devices__directories {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  min-width: 0;
}

.org-devices__directory {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
}

.org-devices__directory-label {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
  line-height: var(--line-height-secondary);
}

.org-devices__alert {
  margin-bottom: var(--space-1);
}

.org-devices__error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  color: var(--color-danger);
  overflow-wrap: anywhere;
}

.org-devices__snapshot {
  min-width: 0;
  margin-bottom: var(--space-3);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.org-devices__snapshot-time {
  display: inline-block;
  min-width: 0;
  vertical-align: bottom;
}

.org-devices__snapshot-stale {
  margin-left: var(--space-1);
}

.org-devices__dialog-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.org-devices__dialog-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  min-width: 0;
}

.org-devices__dialog-text {
  margin: 0;
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-devices__hint {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}
</style>
