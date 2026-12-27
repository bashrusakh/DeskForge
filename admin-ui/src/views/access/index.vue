<template>
  <div class="access-page">
    <page-header :title="T('AccessControl')" :subtitle="T('AccessControlHelp')">
      <template #actions>
        <el-button @click="refreshAll">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>

    <!-- Policy -->
    <page-section class="mb-20" :title="T('AccessPolicy')" :subtitle="T('AccessPolicyHelp')">
      <div v-if="policyState.error" role="alert" class="inline-error">
        {{ T('FailedToLoad') }}
        <el-button text @click="loadPolicy">{{ T('Refresh') }}</el-button>
      </div>
      <el-form v-if="policyState.data || policyState.loading" v-loading="policyState.loading"
               label-position="top" :disabled="policyState.saving" @submit.prevent="savePolicy">
        <div class="policy-grid">
          <el-form-item :label="T('UnassignedMode')">
            <el-select v-model="policyForm.unassigned" class="mode-select" :placeholder="T('AccessPolicyUnset')">
              <el-option v-if="!policyForm.unassigned" :label="T('AccessPolicyUnset')" value="" disabled/>
              <el-option
                  v-for="mode in UNASSIGNED_MODES"
                  :key="mode"
                  :label="T(unassignedModeLabelKey(mode))"
                  :value="mode"
              />
            </el-select>
            <p class="field-hint">{{ T('UnassignedModeHelp') }}</p>
          </el-form-item>
          <el-form-item :label="T('RequireDeployment')">
            <el-switch v-model="policyForm.require_deployment"/>
            <p class="field-hint">{{ T('RequireDeploymentHelp') }}</p>
          </el-form-item>
          <el-form-item :label="T('SwitchBypass')">
            <el-switch :model-value="!!policyState.data?.switch_bypass" disabled/>
            <p class="field-hint">{{ T('SwitchBypassReadOnly') }}</p>
          </el-form-item>
        </div>
        <el-alert
            v-if="policyState.data && !policyState.data.configured"
            class="mb-10"
            type="warning"
            :closable="false"
            :title="T('AccessPolicyUnconfiguredWarning')"
        />
        <div class="policy-footer">
          <el-button type="primary" native-type="submit" :loading="policyState.saving">{{ T('Save') }}</el-button>
          <el-tag v-if="policyState.outcome && !policyDirty" :type="policyOutcomeTagType(policyState.outcome)">
            {{ T(policyOutcomeKey(policyState.outcome)) }}
          </el-tag>
        </div>
      </el-form>
    </page-section>

    <!-- User-group rules -->
    <page-section class="mb-20" :title="T('AccessUserGroupRules')" :subtitle="T('AccessUserGroupRulesHelp')">
      <div class="section-toolbar">
        <el-button type="primary" @click="openRuleDialog">{{ T('AccessAddRule') }}</el-button>
        <el-button @click="getRuleList">{{ T('Refresh') }}</el-button>
      </div>
      <div v-if="directoryError.groups" role="alert" class="inline-error">
        {{ T('Group') }}: {{ T('FailedToLoad') }}
        <el-button text @click="loadGroups">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          table-id="access.user-group-rules"
          :data="ruleListRes.list"
          :loading="ruleListRes.loading"
          :error="ruleListRes.error"
          row-key="id"
          :columns="ruleColumns"
          @retry="getRuleList"
      >
        <template #from="{ row }">
          <cell-text :text="groupName(row.from_group_id)" />
        </template>
        <template #to="{ row }">
          <cell-text :text="groupName(row.to_group_id)" />
        </template>
        <template #actions="{ row }">
          <row-actions :actions="[
            { id: 'delete', label: T('Delete'), danger: true, run: () => deleteRule(row) }
          ]"/>
        </template>
      </data-table>
      <template #footer>
        <el-pagination
            background
            layout="prev, pager, next, sizes, jumper"
            :page-sizes="[10, 20, 50, 100]"
            v-model:page-size="ruleQuery.page_size"
            v-model:current-page="ruleQuery.page"
            :total="ruleListRes.total"
        />
      </template>
    </page-section>

    <!-- Device-group grants -->
    <page-section class="mb-20" :title="T('AccessDeviceGroupGrants')" :subtitle="T('AccessDeviceGroupGrantsHelp')">
      <div class="section-toolbar">
        <el-button type="primary" @click="openGrantDialog">{{ T('AccessAddGrant') }}</el-button>
        <el-button @click="getGrantList">{{ T('Refresh') }}</el-button>
      </div>
      <div v-if="directoryError.deviceGroups" role="alert" class="inline-error">
        {{ T('DeviceGroup') }}: {{ T('FailedToLoad') }}
        <el-button text @click="loadDeviceGroups">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          table-id="access.device-group-grants"
          :data="grantListRes.list"
          :loading="grantListRes.loading"
          :error="grantListRes.error"
          row-key="id"
          :columns="grantColumns"
          @retry="getGrantList"
      >
        <template #deviceGroup="{ row }">
          <cell-text :text="deviceGroupName(row.device_group_id)" />
        </template>
        <template #granteeType="{ row }">
          <el-tag effect="plain">
            <cell-text :text="T(granteeLabelKey(row.grantee_type))" />
          </el-tag>
        </template>
        <template #grantee="{ row }">
          <cell-text :text="row.grantee_type === 'group' ? groupName(row.grantee_id) : userName(row.grantee_id)" />
        </template>
        <template #actions="{ row }">
          <row-actions :actions="[
            { id: 'delete', label: T('Delete'), danger: true, run: () => deleteGrant(row) }
          ]"/>
        </template>
      </data-table>
      <template #footer>
        <el-pagination
            background
            layout="prev, pager, next, sizes, jumper"
            :page-sizes="[10, 20, 50, 100]"
            v-model:page-size="grantQuery.page_size"
            v-model:current-page="grantQuery.page"
            :total="grantListRes.total"
        />
      </template>
    </page-section>

    <!-- Pre-activation report -->
    <page-section :title="T('AccessReport')" :subtitle="T('AccessReportHelp')">
      <div v-if="reportState.loading && !reportState.data" role="status">{{ T('TableLoading') }}</div>
      <div v-else-if="reportState.error" role="alert" class="inline-error inline-error--block">
        <strong>{{ reportState.hbbsUnavailable ? T('AccessReportUnavailable') : T('AccessReportFailed') }}</strong>
        <el-button text @click="getReport">{{ T('Refresh') }}</el-button>
      </div>
      <template v-else-if="reportState.data">
        <div class="report-summary">
          <div class="report-summary__item">
            <span class="report-summary__label">{{ T('MustLogin') }}</span>
            <el-tag :type="reportState.data.must_login ? 'warning' : 'info'">
              {{ T(mustLoginLabelKey(reportState.data.must_login)) }}
            </el-tag>
          </div>
          <div class="report-summary__item">
            <span class="report-summary__label">{{ T('UnassignedMode') }}</span>
            <el-tag>{{ T(reportModeState.key) }}</el-tag>
            <el-tag type="info" effect="plain">{{ T(reportModeState.labelKey) }}</el-tag>
          </div>
        </div>
        <div class="report-counts">
          <div v-for="row in reportCountRows(reportState.data.counts)" :key="row.field" class="report-count">
            <div class="report-count__value">{{ row.value }}</div>
            <div class="report-count__label">{{ T(row.key) }}</div>
          </div>
        </div>
        <div class="report-unverified" v-loading="reportState.loading" :aria-busy="reportState.loading">
          <div class="section-toolbar">
            <strong>{{ T('AccessUnverifiedList') }}</strong>
            <span class="field-hint">{{ T('RecordCount', { count: reportState.data.unverified?.total || 0 }) }}</span>
          </div>
          <data-table
              table-id="access.unverified-report"
              :data="reportState.data.unverified?.list || []"
              row-key="row_id"
              :empty-title="T('AccessNoUnverified')"
              :columns="unverifiedColumns"
          >
            <template #guid="{ row }">
              <cell-text :text="row.guid || '—'" />
            </template>
            <template #before="{ row }">
              <span v-if="row.before" class="consequence consequence--before">{{ row.before }}</span>
              <span v-else class="data-table__cell-meta">—</span>
            </template>
            <template #after="{ row }">
              <span v-if="row.after" class="consequence consequence--after">{{ row.after }}</span>
              <span v-else class="data-table__cell-meta">—</span>
            </template>
          </data-table>
          <div class="table-pagination">
            <el-pagination
                background
                layout="prev, pager, next, sizes"
                :page-sizes="[10, 20, 50, 100]"
                v-model:page-size="reportState.query.page_size"
                v-model:current-page="reportState.query.page"
                :total="reportState.data.unverified?.total || 0"
            />
          </div>
        </div>
      </template>
    </page-section>

    <!-- Rule create -->
    <app-dialog
        v-model="ruleDialog.visible"
        :title="T('AccessAddRule')"
        :loading="ruleDialog.submitting"
        :confirm-text="T('Create')"
        width="480"
        @confirm="submitRule"
    >
      <div v-if="directoryError.groups" role="alert" class="inline-error">
        {{ T('Group') }}: {{ T('FailedToLoad') }}
        <el-button text :disabled="ruleDialog.submitting" @click="loadGroups">{{ T('Refresh') }}</el-button>
      </div>
      <el-form label-position="top" :disabled="ruleDialog.submitting" @submit.prevent="submitRule">
        <el-form-item :label="T('FromGroup')" required>
          <el-select v-model="ruleDialog.from_group_id" filterable :disabled="directoryError.groups">
            <el-option v-for="group in groups" :key="group.id" :label="group.name" :value="group.id"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('ToGroup')" required>
          <el-select v-model="ruleDialog.to_group_id" filterable :disabled="directoryError.groups">
            <el-option v-for="group in groups" :key="group.id" :label="group.name" :value="group.id"/>
          </el-select>
        </el-form-item>
      </el-form>
    </app-dialog>

    <!-- Grant create -->
    <app-dialog
        v-model="grantDialog.visible"
        :title="T('AccessAddGrant')"
        :loading="grantDialog.submitting"
        :confirm-text="T('Create')"
        width="480"
        @confirm="submitGrant"
    >
      <div v-if="directoryError.deviceGroups" role="alert" class="inline-error">
        {{ T('DeviceGroup') }}: {{ T('FailedToLoad') }}
        <el-button text :disabled="grantDialog.submitting" @click="loadDeviceGroups">{{ T('Refresh') }}</el-button>
      </div>
      <div v-if="grantDialog.grantee_type === 'group' && directoryError.groups" role="alert" class="inline-error">
        {{ T('Group') }}: {{ T('FailedToLoad') }}
        <el-button text :disabled="grantDialog.submitting" @click="loadGroups">{{ T('Refresh') }}</el-button>
      </div>
      <el-form label-position="top" :disabled="grantDialog.submitting" @submit.prevent="submitGrant">
        <el-form-item :label="T('DeviceGroup')" required>
          <el-select v-model="grantDialog.device_group_id" filterable :disabled="directoryError.deviceGroups">
            <el-option v-for="group in deviceGroups" :key="group.id" :label="group.name" :value="group.id"/>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('GranteeType')" required>
          <el-select v-model="grantDialog.grantee_type">
            <el-option
                v-for="type in GRANTEE_TYPES"
                :key="type"
                :label="T(granteeLabelKey(type))"
                :value="type"
            />
          </el-select>
        </el-form-item>
        <el-form-item :label="T('Grantee')" required>
          <el-select v-model="grantDialog.grantee_id" filterable
                     :disabled="grantDialog.grantee_type === 'group' && directoryError.groups">
            <el-option
                v-for="item in granteeOptions"
                :key="item.id"
                :label="item.label"
                :value="item.id"
            />
          </el-select>
        </el-form-item>
      </el-form>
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
import CellText from '@/components/ui/CellText.vue'
import AppDialog from '@/components/ui/AppDialog.vue'
import RowActions from '@/components/ui/RowActions.vue'
import { createLatestListLoader, type ListState } from '@/utils/serverSort.ts'
import { loadAllUsers } from '@/global'
import {
  isAdminApiError,
  groupList,
  deviceGroupList,
  accessDeviceGroupGrantCreate as deviceGroupGrantCreate,
  accessDeviceGroupGrantDelete as deviceGroupGrantDelete,
  accessDeviceGroupGrantList as deviceGroupGrantList,
  accessPolicy as fetchPolicy,
  accessReport as fetchReport,
  accessPolicyUpdate as updatePolicy,
  accessUserGroupRuleCreate as userGroupRuleCreate,
  accessUserGroupRuleDelete as userGroupRuleDelete,
  accessUserGroupRuleList as userGroupRuleList,
} from '@/api/client'
import type { Schema } from '@/types/api'
import {
  GRANTEE_TYPES,
  POLICY_OUTCOME,
  UNASSIGNED_MODES,
  buildGrantPayload,
  buildRulePayload,
  granteeLabelKey,
  mustLoginLabelKey,
  normalizeReportPage,
  policyHasChanges,
  policyOutcomeKey,
  policyOutcomeTagType,
  policyPayload,
  policySaveOutcome,
  reportCountRows,
  reportMode,
  unassignedModeLabelKey,
  type GranteeType,
} from './accessAdmin.ts'

type GroupRow = Schema<'model.Group'>
type DeviceGroupRow = Schema<'model.DeviceGroup'>
type RuleRow = Schema<'model.UserGroupRule'>
type GrantRow = Schema<'model.DeviceGroupGrant'>
type PolicyView = Schema<'service.AccessPolicyView'>
type ReportData = Schema<'service.AccessReport'>

// Option sources for the id columns and the two create dialogs.
const groups = ref<GroupRow[]>([])
const deviceGroups = ref<DeviceGroupRow[]>([])
const directoryError = reactive({ groups: false, deviceGroups: false })
const { allUsers, getAllUsers } = loadAllUsers()

const loadGroups = async (): Promise<void> => {
  directoryError.groups = false
  const res = await groupList({ page_size: 9999 }).catch(() => null)
  if (res?.data) groups.value = res.data.list || []
  else directoryError.groups = true
}

const loadDeviceGroups = async (): Promise<void> => {
  directoryError.deviceGroups = false
  const res = await deviceGroupList({ page_size: 9999 }).catch(() => null)
  if (res?.data) deviceGroups.value = res.data.list || []
  else directoryError.deviceGroups = true
}

const groupName = (id: unknown): string => groups.value.find(group => group.id === Number(id))?.name || '#' + id
const deviceGroupName = (id: unknown): string => deviceGroups.value.find(group => group.id === Number(id))?.name || '#' + id
const userName = (id: unknown): string => allUsers.value.find(user => user.id === Number(id))?.username || '#' + id

// Policy ------------------------------------------------------------------
interface PolicyState {
  data: PolicyView | null
  loading: boolean
  error: boolean
  saving: boolean
  outcome: string
}

interface PolicyForm {
  unassigned: string
  require_deployment: boolean
}

const policyState = reactive<PolicyState>({
  data: null, loading: false, error: false, saving: false, outcome: '',
})
const policyForm = reactive<PolicyForm>({ unassigned: '', require_deployment: false })
// The values the form last agreed with the server on (initially the empty
// form). The save outcome describes that baseline and is hidden as soon as
// the form differs from it.
const policyBaseline = ref<PolicyForm>({ ...policyForm })
const policyDirty = computed(() => policyHasChanges(policyForm, policyBaseline.value))
// A read that started before a save or a newer read must not publish.
let policyGeneration = 0

const loadPolicy = async (): Promise<void> => {
  // One read at a time, and never while a save/readback owns the form.
  if (policyState.loading || policyState.saving) return
  const current = ++policyGeneration
  policyState.loading = true
  policyState.error = false
  policyState.outcome = ''
  try {
    const res = await fetchPolicy().catch(() => null)
    if (current !== policyGeneration) return
    if (!res?.data) {
      policyState.error = true
      return
    }
    policyState.data = res.data
    // A refresh never discards edits newer than the last server read.
    if (policyDirty.value) return
    policyForm.unassigned = res.data.unassigned || ''
    policyForm.require_deployment = !!res.data.require_deployment
    policyBaseline.value = { ...policyForm }
  } finally {
    policyState.loading = false
  }
}

const savePolicy = async (): Promise<void> => {
  if (policyState.saving) return
  // An in-flight read predates this write, so its answer is no longer usable.
  policyGeneration++
  const payload = policyPayload(policyForm.unassigned, policyForm.require_deployment)
  if (!payload) {
    ElMessage.warning(T('AccessPolicyModeRequired'))
    return
  }
  policyState.saving = true
  policyState.outcome = ''
  try {
    const res = await updatePolicy(payload).catch(() => null)
    if (!res) {
      policyState.outcome = POLICY_OUTCOME.ERROR
      // The outcome describes the attempted values, so keep it visible until
      // the operator edits the form again.
      policyBaseline.value = { ...policyForm }
      return
    }
    // A POST success alone does not prove the stored value: re-read it and
    // report saved / not applied / error from the actual server state.
    const view = await fetchPolicy().then(answer => answer?.data || null).catch(() => null)
    if (view) {
      policyState.data = view
      policyState.error = false
      policyForm.unassigned = view.unassigned || ''
      policyForm.require_deployment = !!view.require_deployment
    }
    policyState.outcome = policySaveOutcome(view, payload.unassigned, payload.require_deployment)
    // The outcome describes the re-read view when it arrived, otherwise the
    // attempted values; a later edit hides it.
    policyBaseline.value = { ...policyForm }
    // The saved mode is an input of the report's would-be mode.
    if (policyState.outcome === POLICY_OUTCOME.SAVED) getReport()
  } finally {
    policyState.saving = false
  }
}

// User-group rules --------------------------------------------------------
const ruleListRes = reactive<ListState<RuleRow>>({ list: [], total: 0, loading: false, error: false })
const ruleQuery = reactive({ page: 1, page_size: 10 })
const getRuleList = createLatestListLoader(ruleQuery, ruleListRes, userGroupRuleList)
const ruleColumns = computed(() => [
  { label: T('FromGroup'), slot: 'from', minWidth: 160 },
  { label: T('ToGroup'), slot: 'to', minWidth: 160 },
  { prop: 'created_at', label: T('CreatedAt'), type: 'date', width: 190 },
  { label: T('Actions'), slot: 'actions', width: 120 },
])
const ruleDialog = reactive({
  visible: false, submitting: false, from_group_id: null as number | null, to_group_id: null as number | null,
})

const openRuleDialog = (): void => {
  ruleDialog.from_group_id = null
  ruleDialog.to_group_id = null
  ruleDialog.visible = true
}

const submitRule = async (): Promise<void> => {
  if (ruleDialog.submitting) return
  const payload = buildRulePayload(ruleDialog.from_group_id, ruleDialog.to_group_id)
  if (!payload) {
    ElMessage.warning(T('AccessRuleSelectGroups'))
    return
  }
  ruleDialog.submitting = true
  try {
    const res = await userGroupRuleCreate(payload).catch(() => null)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      ruleDialog.visible = false
      getRuleList()
    }
  } finally {
    ruleDialog.submitting = false
  }
}

const deleteRule = async (row: RuleRow): Promise<void> => {
  const confirmed = await ElMessageBox.confirm(
    T('AccessDeleteRuleConfirm', { from: groupName(row.from_group_id), to: groupName(row.to_group_id) }),
    { confirmButtonText: T('Delete'), cancelButtonText: T('Cancel'), type: 'warning' },
  ).catch(() => false)
  if (!confirmed || row.id === undefined) return
  const res = await userGroupRuleDelete(row.id).catch(() => null)
  if (res) {
    ElMessage.success(T('OperationSuccess'))
    getRuleList()
  }
}

// Device-group grants -----------------------------------------------------
const grantListRes = reactive<ListState<GrantRow>>({ list: [], total: 0, loading: false, error: false })
const grantQuery = reactive({ page: 1, page_size: 10 })
const getGrantList = createLatestListLoader(grantQuery, grantListRes, deviceGroupGrantList)
const grantColumns = computed(() => [
  { label: T('DeviceGroup'), slot: 'deviceGroup', minWidth: 160 },
  { label: T('GranteeType'), slot: 'granteeType', width: 140 },
  { label: T('Grantee'), slot: 'grantee', minWidth: 160 },
  { prop: 'created_at', label: T('CreatedAt'), type: 'date', width: 190 },
  { label: T('Actions'), slot: 'actions', width: 120 },
])
const grantDialog = reactive({
  visible: false,
  submitting: false,
  device_group_id: null as number | null,
  grantee_type: 'user' as GranteeType,
  grantee_id: null as number | null,
})
// One option shape for both directories so the select renders either source.
const granteeOptions = computed<Array<{ id?: number, label?: string }>>(() =>
  grantDialog.grantee_type === 'group'
    ? groups.value.map(group => ({ id: group.id, label: group.name }))
    : allUsers.value.map(user => ({ id: user.id, label: user.username })),
)

const openGrantDialog = (): void => {
  grantDialog.device_group_id = null
  grantDialog.grantee_type = 'user'
  grantDialog.grantee_id = null
  grantDialog.visible = true
}

watch(() => grantDialog.grantee_type, () => { grantDialog.grantee_id = null })

const submitGrant = async (): Promise<void> => {
  if (grantDialog.submitting) return
  const payload = buildGrantPayload(grantDialog.device_group_id, grantDialog.grantee_type, grantDialog.grantee_id)
  if (!payload) {
    ElMessage.warning(T('AccessGrantSelect'))
    return
  }
  grantDialog.submitting = true
  try {
    const res = await deviceGroupGrantCreate(payload).catch(() => null)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      grantDialog.visible = false
      getGrantList()
    }
  } finally {
    grantDialog.submitting = false
  }
}

const grantLabel = (row: GrantRow): string => row.grantee_type === 'group'
  ? groupName(row.grantee_id)
  : userName(row.grantee_id)

const deleteGrant = async (row: GrantRow): Promise<void> => {
  const confirmed = await ElMessageBox.confirm(
    T('AccessDeleteGrantConfirm', {
      group: deviceGroupName(row.device_group_id),
      grantee: grantLabel(row),
    }),
    { confirmButtonText: T('Delete'), cancelButtonText: T('Cancel'), type: 'warning' },
  ).catch(() => false)
  if (!confirmed || row.id === undefined) return
  const res = await deviceGroupGrantDelete(row.id).catch(() => null)
  if (res) {
    ElMessage.success(T('OperationSuccess'))
    getGrantList()
  }
}

// Pre-activation report ---------------------------------------------------
interface ReportState {
  data: ReportData | null
  loading: boolean
  error: boolean
  hbbsUnavailable: boolean
  query: { page: number, page_size: number }
}

const reportState = reactive<ReportState>({
  data: null, loading: false, error: false, hbbsUnavailable: false,
  query: { page: 1, page_size: 20 },
})
const reportModeState = computed(() => reportMode(reportState.data))
const unverifiedColumns = computed(() => [
  { prop: 'id', label: T('DeviceId'), minWidth: 150 },
  { prop: 'user_id', label: T('UserId'), width: 100 },
  { label: T('AccessUnverifiedBefore'), slot: 'before', wrap: true, minWidth: 220 },
  { label: T('AccessUnverifiedAfter'), slot: 'after', wrap: true, minWidth: 260 },
  { label: T('Guid'), slot: 'guid', minWidth: 150 },
])
let reportGeneration = 0

const getReport = async (): Promise<void> => {
  const current = ++reportGeneration
  const params = normalizeReportPage(reportState.query.page, reportState.query.page_size)
  reportState.loading = true
  reportState.error = false
  reportState.hbbsUnavailable = false
  try {
    const res = await fetchReport(params)
    if (current !== reportGeneration) return
    if (!res?.data) throw new Error('Invalid report response')
    reportState.data = res.data
  } catch (error) {
    if (current !== reportGeneration) return
    // An unreachable HBBS is an error state, never a zero-filled report.
    reportState.data = null
    reportState.error = true
    const status = isAdminApiError(error) ? error.response?.status : undefined
    const message = error instanceof Error ? error.message : ''
    reportState.hbbsUnavailable = status === 503 || message.includes('MUST_LOGIN')
  } finally {
    if (current === reportGeneration) reportState.loading = false
  }
}

const refreshAll = (): void => {
  loadPolicy()
  loadGroups()
  loadDeviceGroups()
  getRuleList()
  getGrantList()
  getReport()
}

watch(() => ruleQuery.page, getRuleList)
watch(() => ruleQuery.page_size, () => {
  if (ruleQuery.page === 1) getRuleList()
  else ruleQuery.page = 1
})
watch(() => grantQuery.page, getGrantList)
watch(() => grantQuery.page_size, () => {
  if (grantQuery.page === 1) getGrantList()
  else grantQuery.page = 1
})
watch(() => reportState.query.page, getReport)
watch(() => reportState.query.page_size, () => {
  if (reportState.query.page === 1) getReport()
  else reportState.query.page = 1
})

onMounted(() => {
  getAllUsers()
  refreshAll()
})
</script>

<style scoped lang="scss">
.access-page {
  .mb-20 {
    margin-bottom: var(--space-6);
  }

  .mb-10 {
    margin-bottom: var(--space-2);
  }

  .mode-select {
    --el-select-width: 280px;
  }
}

.policy-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
  gap: var(--space-2) var(--space-6);
}

.policy-footer,
.section-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.section-toolbar {
  margin-bottom: var(--space-3);
}

.field-hint {
  max-width: 560px;
  margin: var(--space-1) 0 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-body);
}

.inline-error {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: var(--space-3);
  color: var(--color-danger);
  font-size: var(--font-size-secondary);
}

.inline-error--block {
  flex-direction: column;
  align-items: flex-start;
}

.table-pagination {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: var(--space-2);
  margin-top: var(--space-3);
}

// Match the shared section footer so a long paginator wraps inside the body
// instead of overflowing it.
.table-pagination :deep(.el-pagination) {
  max-width: 100%;
  flex-wrap: wrap;
  row-gap: var(--space-2);
}

.report-summary {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-3) var(--space-6);
  margin-bottom: var(--space-4);
}

.report-summary__item {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.report-summary__label {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
}

.report-counts {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
  gap: var(--space-2);
  margin-bottom: var(--space-6);
}

.report-count {
  padding: var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface);
}

.report-count__value {
  color: var(--color-text);
  font-size: var(--font-size-h1);
  font-weight: 700;
}

.report-count__label {
  margin-top: var(--space-1);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
}

.report-unverified {
  margin-top: var(--space-2);
}

.consequence {
  display: inline-block;
  max-width: 100%;
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-body);
}

.consequence--before {
  color: var(--color-muted);
}

.consequence--after {
  color: var(--semantic-warning-ink);
  font-weight: 600;
}
</style>
