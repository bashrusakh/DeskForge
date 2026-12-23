<template>
  <div class="license-page" :aria-busy="loading">
    <page-header
        :title="T('License')"
        :subtitle="T('LicensePageHelp')"
    >
      <template #actions>
        <el-button :icon="Refresh" :loading="loading" :disabled="loading" @click="loadStatus">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>

    <div v-if="loading && !loaded" role="status" aria-live="polite">
      <loading-state :title="T('DashboardLoading')" />
    </div>
    <el-alert
        v-else-if="loadError && !loaded"
        type="error"
        :closable="false"
        show-icon
        :title="T('FailedToLoad')"
    />

    <template v-else-if="loaded">
      <el-alert
          v-if="loadError"
          class="license-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('DashboardRefreshFailedPrevious')"
      />
      <el-alert
          v-if="!status.enforced"
          class="license-alert"
          type="success"
          :closable="false"
          show-icon
          :title="T('LicenseOffNotice')"
      />
      <el-alert
          v-for="(warning, index) in status.warnings"
          :key="warning.code + '-' + index"
          class="license-alert"
          :type="warningType(warning)"
          :closable="false"
          show-icon
          :title="warningText(warning)"
      />
      <el-alert
          v-if="overQuotaEntries.length"
          class="license-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('LicenseOverQuotaTitle')"
      >
        <div>{{ T('LicenseOverQuotaHelp') }}</div>
        <div v-for="entry in overQuotaEntries" :key="entry.name">{{ entry.text }}</div>
      </el-alert>

      <page-section :title="T('LicenseStatusTitle')" :subtitle="T('LicenseStatusHelp')">
        <el-descriptions :column="1" border label-width="36%">
          <el-descriptions-item :label="T('LicenseProfile')">
            <el-tag :type="profileTagType(status.profile)">{{ profileLabel(status.profile) }}</el-tag>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseState')">
            <el-tag :type="stateTagType(status.state)">{{ stateLabel(status.state) }}</el-tag>
            <span v-if="status.state_reason" class="license-hint">{{ stateReasonLabel(status.state_reason) }}</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseSource')">
            {{ sourceLabel(status.source) }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseFeatures')">
            <template v-if="status.features.length">
              <el-tag v-for="id in status.features" :key="id" class="license-chip" type="success">{{ featureLabel(id) }}</el-tag>
            </template>
            <span v-else class="license-hint">{{ T('LicenseNoFeatures') }}</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseQuotas')">
            <template v-if="quotaEntries.length">
              <el-tag
                  v-for="[name, value] in quotaEntries"
                  :key="name"
                  class="license-chip"
                  :type="status.over_quota.includes(name) ? 'warning' : 'info'"
              >
                {{ quotaLabel(name) }}: {{ quotaText(name, value) }}
              </el-tag>
            </template>
            <span v-else class="license-hint">{{ T('LicenseQuotasUnset') }}</span>
          </el-descriptions-item>
          <el-descriptions-item v-if="status.relay_caps" :label="T('LicenseRelayCaps')">
            <div>{{ T('LicenseRelayFreeCaps', { channels: capOrNone(status.relay_caps.free_channels), bandwidth: capOrNone(status.relay_caps.free_bandwidth_mbps) }) }}</div>
            <div>{{ T('LicenseRelayProCaps', { bandwidth: capOrNone(status.relay_caps.pro_bandwidth_mbps) }) }}</div>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseDeniedFeatures')">
            <template v-if="status.denied_features.length">
              <el-tag v-for="id in status.denied_features" :key="id" class="license-chip" type="info">
                {{ featureLabel(id) }}
              </el-tag>
            </template>
            <span v-else class="license-hint">{{ T('LicenseNoDeniedFeatures') }}</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseExpiresAt')">
            <div class="license-date">
              <cell-text :text="formatLicenseTime(status.expires_at)" />
              <span v-if="daysLeft !== null && status.state !== 'grace'" class="license-hint">
                ({{ T('LicenseDaysLeft', { count: daysLeft }, daysLeft) }})
              </span>
            </div>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseIssuedAt')">
            <cell-text :text="formatLicenseTime(status.issued_at)" />
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseNotBefore')">
            <cell-text :text="formatLicenseTime(status.not_before)" />
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseGraceUntil')">
            <div class="license-date">
              <cell-text :text="formatLicenseTime(status.grace_until)" />
              <template v-if="status.grace_until">
                <span v-if="daysLeft !== null && status.state === 'grace'" class="license-hint">
                  ({{ T('LicenseDaysLeft', { count: daysLeft }, daysLeft) }})
                </span>
                <span class="license-hint">({{ T('LicenseGracePeriod', { days: Math.round((status.grace_period_seconds || 0) / 86400) }) }})</span>
              </template>
            </div>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseScope')">
            <template v-if="status.scope_type">
              {{ status.scope_type }} / <code>{{ status.scope_identifier }}</code>
            </template>
            <span v-else class="license-hint">—</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseId')">
            <code v-if="status.license_id">{{ status.license_id }}</code>
            <span v-else class="license-hint">—</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicensePolicyVersion')">
            {{ status.policy_version || '—' }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseArtifactHash')">
            <code v-if="status.artifact_hash">{{ status.artifact_hash }}</code>
            <span v-else class="license-hint">—</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseImportedAt')">
            <cell-text :text="formatLicenseTime(status.imported_at)" />
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseLastSeenAt')">
            <cell-text :text="formatLicenseTime(status.last_seen_at)" />
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseServerTime')">
            <cell-text :text="formatLicenseTime(status.now)" />
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicensePublicKeys')">
            {{ T('LicensePublicKeysConfigured', { count: status.public_keys_configured }) }}
          </el-descriptions-item>
        </el-descriptions>
      </page-section>

      <page-section :title="T('LicenseImportTitle')">
        <div class="license-import">
          <el-upload
              :auto-upload="false"
              :show-file-list="false"
              :disabled="importing"
              accept=".license,.json,application/json"
              :on-change="onFileChange"
          >
            <el-button :disabled="importing">{{ T('LicenseChooseFile') }}</el-button>
          </el-upload>
          <div class="license-field">
            <label for="license-artifact">{{ T('LicenseArtifactLabel') }}</label>
            <info-hint :label="T('LicenseArtifactLabel') + ': ' + T('ProductFieldDetails')">
              <span>{{ T('LicenseImportHelp') }}</span>
            </info-hint>
          </div>
          <el-input
              id="license-artifact"
              v-model="artifact"
              type="textarea"
              :rows="6"
              spellcheck="false"
              :disabled="importing"
              :placeholder="T('LicenseArtifactPlaceholder')"
          />
          <div class="license-actions">
            <el-button type="primary" :loading="importing" :disabled="!artifact.trim() || importing" @click="doImport">
              {{ T('LicenseImportAction') }}
            </el-button>
            <el-button :disabled="!artifact || importing" @click="artifact = ''">{{ T('Cancel') }}</el-button>
          </div>
        </div>
      </page-section>

      <page-section :title="T('LicenseProfileTitle')" :subtitle="T('LicenseProfileHelp')">
        <div class="license-profile">
          <el-radio-group v-model="profileDraft" :aria-label="T('LicenseProfile')">
            <el-radio-button value="off">{{ T('LicenseProfileOff') }}</el-radio-button>
            <el-radio-button value="self_hosted">{{ T('LicenseProfileSelfHosted') }}</el-radio-button>
            <el-radio-button value="cloud">{{ T('LicenseProfileCloud') }}</el-radio-button>
          </el-radio-group>
          <el-button
              type="primary"
              :loading="savingProfile"
              :disabled="profileDraft === status.profile || savingProfile"
              @click="saveProfile"
          >
            {{ T('Save') }}
          </el-button>
        </div>
      </page-section>

      <page-section :title="T('LicenseResetClockTitle')" :subtitle="T('LicenseResetClockHelp')">
        <el-button :loading="resettingClock" :disabled="!status.license_id || resettingClock" @click="doResetClock">
          {{ T('LicenseResetClockAction') }}
        </el-button>
      </page-section>

      <danger-zone :title="T('LicenseRevokeTitle')" :subtitle="T('LicenseRevokeHelp')">
        <el-button
            type="danger"
            plain
            :loading="revoking"
            :disabled="!status.license_id || status.state === 'revoked' || revoking"
            @click="doRevoke"
        >
          {{ T('LicenseRevokeAction') }}
        </el-button>
      </danger-zone>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { licenseStatus as getStatus, licenseImport as importLicense, licenseProfileUpdate as updateProfile, licenseRevoke as revokeLicense, licenseResetClock as resetClock } from '@/api/client'
import type { Schema } from '@/types/api'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import DangerZone from '@/components/ui/DangerZone.vue'
import InfoHint from '@/components/ui/InfoHint.vue'
import LoadingState from '@/components/ui/LoadingState.vue'
import CellText from '@/components/ui/CellText.vue'

type ApiLicenseStatus = Schema<'service.LicenseStatus'>

interface LicenseWarning {
  code: string
  severity: string
  days_left?: number
}

interface LicenseRelayCaps {
  free_channels: number
  free_bandwidth_mbps: number
  pro_bandwidth_mbps: number
}

// The view's normalized shape: every field the template reads is present,
// whatever the (all-optional) API payload omitted.
interface LicenseStatus {
  profile: string
  enforced: boolean
  state: string
  state_reason: string
  pro: boolean
  features: string[]
  denied_features: string[]
  quotas: Record<string, number>
  usage: Record<string, number>
  over_quota: string[]
  scope_type: string
  scope_identifier: string
  license_id: string
  issued_at: number
  not_before: number
  expires_at: number
  grace_until: number
  policy_version: string
  source: string
  artifact_hash: string
  imported_at: number
  last_seen_at: number
  warnings: LicenseWarning[]
  public_keys_configured: number
  grace_period_seconds: number
  now: number
  relay_caps: LicenseRelayCaps | null
}

interface ArtifactPayload {
  expires_at?: number
  not_before?: number
  scope?: { type?: string }
}

interface UploadFileLike {
  raw?: File
}

// Mirrors service.MaxLicenseArtifactBytes: the server is authoritative, this is
// only an early, friendlier client-side bound.
const MAX_ARTIFACT_BYTES = 64 * 1024

const STATUS_DEFAULTS: LicenseStatus = {
  profile: 'off',
  enforced: false,
  state: 'not_activated',
  state_reason: '',
  pro: false,
  features: [],
  denied_features: [],
  quotas: {},
  usage: {},
  over_quota: [],
  scope_type: '',
  scope_identifier: '',
  license_id: '',
  issued_at: 0,
  not_before: 0,
  expires_at: 0,
  grace_until: 0,
  policy_version: '',
  source: '',
  artifact_hash: '',
  imported_at: 0,
  last_seen_at: 0,
  warnings: [],
  public_keys_configured: 0,
  grace_period_seconds: 14 * 86400,
  now: 0,
  relay_caps: null,
}

const FEATURE_LABELS: Record<string, string> = {
  sso: 'LicenseFeatureSSO',
  ldap: 'LicenseFeatureLDAP',
  audit: 'LicenseFeatureAudit',
  web_client: 'LicenseFeatureWebClient',
  custom_client_builder: 'LicenseFeatureCustomClientBuilder',
  address_book: 'LicenseFeatureAddressBook',
  device_groups: 'LicenseFeatureDeviceGroups',
  api_tokens: 'LicenseFeatureAPITokens',
  multi_user: 'LicenseFeatureMultiUser',
  concurrent_relay_limit: 'LicenseFeatureConcurrentRelayLimit',
  relay_bandwidth_limit: 'LicenseFeatureRelayBandwidthLimit',
}

const QUOTA_LABELS: Record<string, string> = {
  users: 'LicenseQuotaUsers',
  managed_devices: 'LicenseQuotaManagedDevices',
  relay_channels: 'LicenseQuotaRelayChannels',
  address_book_entries: 'LicenseQuotaAddressBookEntries',
  assignments: 'LicenseQuotaAssignments',
}

const STATE_LABELS: Record<string, string> = {
  not_activated: 'LicenseStateNotActivated',
  valid: 'LicenseStateValid',
  grace: 'LicenseStateGrace',
  expired: 'LicenseStateExpired',
  invalid: 'LicenseStateInvalid',
  revoked: 'LicenseStateRevoked',
  clock_rollback: 'LicenseStateClockRollback',
}

// Bounded reasons produced by the server evaluator; an unknown reason is
// shown verbatim so a newer server never renders blank.
const STATE_REASON_LABELS: Record<string, string> = {
  no_license: 'LicenseStateReasonNoLicense',
  license_valid: 'LicenseStateReasonValid',
  grace_period: 'LicenseStateReasonGrace',
  license_expired: 'LicenseStateReasonExpired',
  revoked: 'LicenseStateReasonRevoked',
  clock_rollback: 'LicenseStateReasonClockRollback',
  scope_mismatch: 'LicenseStateReasonScopeMismatch',
  invalid_claims: 'LicenseStateReasonInvalidClaims',
  not_yet_valid: 'LicenseStateReasonNotYetValid',
  unknown_profile: 'LicenseStateReasonUnknownProfile',
  invalid_quotas: 'LicenseStateReasonInvalidQuotas',
}

const SOURCE_LABELS: Record<string, string> = {
  offline_file: 'LicenseSourceOfflineFile',
  cloud: 'LicenseSourceCloud',
}

const display = useDisplayTime()
const status = ref<LicenseStatus>({ ...STATUS_DEFAULTS })
const profileDraft = ref<string>('off')
const artifact = ref<string>('')
const loading = ref(false)
const loaded = ref(false)
const loadError = ref(false)
const importing = ref(false)
const savingProfile = ref(false)
const revoking = ref(false)
const resettingClock = ref(false)

const quotaEntries = computed(() => Object.entries(status.value.quotas || {}))
const overQuotaEntries = computed(() =>
  (status.value.over_quota || []).map(name => ({
    name,
    text: T('LicenseOverQuotaEntry', {
      name: quotaLabel(name),
      used: status.value.usage?.[name] ?? '—',
      limit: status.value.quotas?.[name] ?? 0,
    }),
  })),
)
const daysLeft = computed(() => {
  if (!status.value.expires_at) return null
  const target = status.value.state === 'grace' ? status.value.grace_until : status.value.expires_at
  if (!target) return null
  // The server clock is authoritative; the browser clock is only a fallback
  // when an older server omits it. An expired target never shows negative
  // days.
  const now = status.value.now || Math.floor(Date.now() / 1000)
  return Math.max(0, Math.ceil((target - now) / 86400))
})

// Normalizes the all-optional API payload into the view's complete shape.
const applyStatus = (data: ApiLicenseStatus | null | undefined, preserveDraft = false): void => {
  const relay = data?.relay_caps
  const next: LicenseStatus = {
    profile: data?.profile ?? STATUS_DEFAULTS.profile,
    enforced: data?.enforced ?? STATUS_DEFAULTS.enforced,
    state: data?.state ?? STATUS_DEFAULTS.state,
    state_reason: data?.state_reason ?? STATUS_DEFAULTS.state_reason,
    pro: data?.pro ?? STATUS_DEFAULTS.pro,
    features: Array.isArray(data?.features) ? data.features : [],
    denied_features: Array.isArray(data?.denied_features) ? data.denied_features : [],
    quotas: data?.quotas && typeof data.quotas === 'object' ? data.quotas : {},
    usage: data?.usage && typeof data.usage === 'object' ? data.usage : {},
    over_quota: Array.isArray(data?.over_quota) ? data.over_quota : [],
    scope_type: data?.scope_type ?? STATUS_DEFAULTS.scope_type,
    scope_identifier: data?.scope_identifier ?? STATUS_DEFAULTS.scope_identifier,
    license_id: data?.license_id ?? STATUS_DEFAULTS.license_id,
    issued_at: data?.issued_at ?? STATUS_DEFAULTS.issued_at,
    not_before: data?.not_before ?? STATUS_DEFAULTS.not_before,
    expires_at: data?.expires_at ?? STATUS_DEFAULTS.expires_at,
    grace_until: data?.grace_until ?? STATUS_DEFAULTS.grace_until,
    policy_version: data?.policy_version ?? STATUS_DEFAULTS.policy_version,
    source: data?.source ?? STATUS_DEFAULTS.source,
    artifact_hash: data?.artifact_hash ?? STATUS_DEFAULTS.artifact_hash,
    imported_at: data?.imported_at ?? STATUS_DEFAULTS.imported_at,
    last_seen_at: data?.last_seen_at ?? STATUS_DEFAULTS.last_seen_at,
    warnings: (Array.isArray(data?.warnings) ? data.warnings : []).map(warning => ({
      code: warning.code ?? '',
      severity: warning.severity ?? '',
      days_left: warning.days_left,
    })),
    public_keys_configured: data?.public_keys_configured ?? STATUS_DEFAULTS.public_keys_configured,
    grace_period_seconds: data?.grace_period_seconds ?? STATUS_DEFAULTS.grace_period_seconds,
    now: data?.now ?? STATUS_DEFAULTS.now,
    relay_caps: relay
      ? {
          free_channels: relay.free_channels ?? 0,
          free_bandwidth_mbps: relay.free_bandwidth_mbps ?? 0,
          pro_bandwidth_mbps: relay.pro_bandwidth_mbps ?? 0,
        }
      : null,
  }
  // A background refresh must not discard an unsaved activation-profile draft.
  const draftDirty = preserveDraft && profileDraft.value !== status.value.profile
  status.value = next
  if (!draftDirty) profileDraft.value = next.profile
}

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value)

// inspectArtifact returns the signed payload of a pasted artifact, or null
// when the text is not a readable license document. The server stays
// authoritative: this only powers a pre-import confirmation.
const inspectArtifact = (text: string): ArtifactPayload | null => {
  try {
    const doc: unknown = JSON.parse(text)
    const payload = isRecord(doc) ? doc.payload : null
    if (!isRecord(payload)) return null
    const scope = isRecord(payload.scope) ? payload.scope : null
    return {
      expires_at: typeof payload.expires_at === 'number' ? payload.expires_at : undefined,
      not_before: typeof payload.not_before === 'number' ? payload.not_before : undefined,
      scope: scope ? { type: typeof scope.type === 'string' ? scope.type : undefined } : undefined,
    }
  } catch {
    return null
  }
}

// confirmImport warns before an import that would not evaluate as valid now.
// The signature is checked by the server; this reads only the visible payload.
const confirmImport = async (): Promise<boolean> => {
  const payload = inspectArtifact(artifact.value)
  if (!payload) return true
  // The server clock is authoritative for the validity check; the browser
  // clock is only a fallback when an older server omits it.
  const now = status.value.now || Math.floor(Date.now() / 1000)
  const issues = []
  if (payload.expires_at && payload.expires_at <= now) {
    issues.push(T('LicenseImportConfirmExpired', { time: formatLicenseTime(payload.expires_at) }))
  } else if (payload.not_before && payload.not_before > now) {
    issues.push(T('LicenseImportConfirmNotYetValid', { time: formatLicenseTime(payload.not_before) }))
  }
  if (payload.scope?.type && status.value.profile !== 'off' && payload.scope.type !== status.value.profile) {
    issues.push(T('LicenseImportConfirmScope', {
      scope: payload.scope.type,
      profile: profileLabel(status.value.profile),
    }))
  }
  if (!issues.length) return true
  try {
    await ElMessageBox.confirm(issues.join(' '), T('LicenseImportConfirmTitle'), {
      confirmButtonText: T('LicenseImportConfirmContinue'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    })
    return true
  } catch {
    return false
  }
}

const loadStatus = async (): Promise<void> => {
  if (loading.value) return
  loading.value = true
  try {
    const res = await getStatus()
    applyStatus(res.data, true)
    loaded.value = true
    loadError.value = false
  } catch {
    loadError.value = true
  } finally {
    loading.value = false
  }
}

const operationFailed = (): void => { ElMessage.error(T('LicenseOperationFailed')) }

const onFileChange = async (uploadFile: UploadFileLike): Promise<void> => {
  const raw = uploadFile?.raw
  if (!raw) return
  if (raw.size > MAX_ARTIFACT_BYTES) {
    ElMessage.error(T('LicenseFileTooLarge'))
    return
  }
  try {
    artifact.value = await raw.text()
  } catch {
    ElMessage.error(T('LicenseFileReadFailed'))
  }
}

const doImport = async (): Promise<void> => {
  if (importing.value || !artifact.value.trim()) return
  if (!(await confirmImport())) return
  importing.value = true
  try {
    const res = await importLicense(artifact.value)
    applyStatus(res.data, true)
    artifact.value = ''
    ElMessage.success(T('LicenseImported'))
  } catch {
    operationFailed()
  } finally {
    importing.value = false
  }
}

const saveProfile = async (): Promise<void> => {
  if (savingProfile.value || profileDraft.value === status.value.profile) return
  if (profileDraft.value !== 'off') {
    try {
      await ElMessageBox.confirm(
        T('LicenseProfileConfirm', { profile: profileLabel(profileDraft.value) }),
        T('LicenseConfirmTitle'),
        { confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning' },
      )
    } catch {
      return
    }
  }
  savingProfile.value = true
  try {
    const res = await updateProfile(profileDraft.value, profileDraft.value !== 'off')
    applyStatus(res.data)
    ElMessage.success(T('LicenseProfileSaved'))
  } catch {
    operationFailed()
  } finally {
    savingProfile.value = false
  }
}

const doResetClock = async (): Promise<void> => {
  if (resettingClock.value || !status.value.license_id) return
  try {
    await ElMessageBox.confirm(T('LicenseResetClockConfirm'), T('LicenseConfirmTitle'), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    })
  } catch {
    return
  }
  resettingClock.value = true
  try {
    const res = await resetClock()
    applyStatus(res.data, true)
    ElMessage.success(T('LicenseResetClockDone'))
  } catch {
    operationFailed()
  } finally {
    resettingClock.value = false
  }
}

const doRevoke = async (): Promise<void> => {
  if (revoking.value || !status.value.license_id || status.value.state === 'revoked') return
  try {
    await ElMessageBox.confirm(T('LicenseRevokeConfirm'), T('LicenseConfirmTitle'), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    })
  } catch {
    return
  }
  revoking.value = true
  try {
    const res = await revokeLicense()
    applyStatus(res.data)
    ElMessage.success(T('LicenseRevoked'))
  } catch {
    operationFailed()
  } finally {
    revoking.value = false
  }
}

const formatLicenseTime = (unix: number): string => (unix
  ? display.formatDateTime(unix, { fallback: '—' })
  : '—')
const PROFILE_LABELS: Record<string, string> = {
  off: 'LicenseProfileOff',
  self_hosted: 'LicenseProfileSelfHosted',
  cloud: 'LicenseProfileCloud',
}
const profileLabel = (profile: string): string => T(PROFILE_LABELS[profile] || 'LicenseProfileUnknown')
const stateLabel = (state: string): string => T(STATE_LABELS[state] || 'LicenseStateUnknown')
const stateReasonLabel = (reason: string): string => {
  const key = STATE_REASON_LABELS[reason]
  return key ? T(key) : reason
}
const featureLabel = (id: string): string => T(FEATURE_LABELS[id] || id)
const quotaLabel = (name: string): string => (QUOTA_LABELS[name] ? T(QUOTA_LABELS[name]) : name)
// A stored source outside the bounded set is shown verbatim, never hidden.
const sourceLabel = (source: string): string => (SOURCE_LABELS[source] ? T(SOURCE_LABELS[source]) : source || '—')
// Zero means "no cap" in the relay context; say it instead of showing 0.
const capOrNone = (value: number): string | number => (value ? value : T('LicenseNoCap'))
const quotaText = (name: string, limit: number): string => {
  const used = status.value.usage?.[name]
  // An absent usage counter is unknown, never zero.
  return T('LicenseQuotaUsage', { used: used === undefined ? '—' : used, limit })
}

type TagType = 'success' | 'warning' | 'danger' | 'info'

const PROFILE_TAG_TYPES: Record<string, TagType> = { off: 'info', self_hosted: 'success', cloud: 'warning' }
const profileTagType = (profile: string): TagType => PROFILE_TAG_TYPES[profile] || 'info'
const STATE_TAG_TYPES: Record<string, TagType> = {
  valid: 'success',
  grace: 'warning',
  not_activated: 'info',
  expired: 'danger',
  invalid: 'danger',
  revoked: 'danger',
  clock_rollback: 'danger',
}
const stateTagType = (state: string): TagType => STATE_TAG_TYPES[state] || 'info'

const warningType = (warning: LicenseWarning): 'error' | 'warning' | 'info' =>
  (warning.severity === 'error' ? 'error' : warning.severity === 'warning' ? 'warning' : 'info')
const WARNING_KEYS: Record<string, string> = {
  license_expiring: 'LicenseWarningExpiring',
  license_grace: 'LicenseWarningGrace',
  license_expired: 'LicenseWarningExpired',
  license_revoked: 'LicenseWarningRevoked',
  clock_rollback: 'LicenseWarningClockRollback',
  license_invalid: 'LicenseWarningInvalid',
  license_quotas_invalid: 'LicenseWarningQuotasInvalid',
  license_not_activated: 'LicenseWarningNotActivated',
  license_profile_unknown: 'LicenseWarningProfileUnknown',
  sso_login_entry: 'LicenseWarningSSOLoginEntry',
}
const warningText = (warning: LicenseWarning): string => {
  const key = WARNING_KEYS[warning.code]
  return key ? T(key, { count: warning.days_left ?? 0 }) : warning.code
}

onMounted(loadStatus)
</script>

<style scoped lang="scss">
.license-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.license-alert {
  margin-bottom: var(--space-1);
}

.license-chip {
  max-width: 100%;
  height: auto;
  margin: 0 var(--space-1) var(--space-1) 0;
  white-space: normal;
}

.license-hint {
  margin-left: var(--space-2);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
}

.license-date {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--space-1) var(--space-2);
  min-width: 0;
}

.license-date :deep(.cell-text),
.license-date :deep(.disclosure-tooltip__trigger) {
  width: auto;
  max-width: 100%;
}

.license-date .license-hint {
  margin-left: 0;
}

.license-page :deep(.el-descriptions__content) {
  overflow-wrap: anywhere;
}

.license-import {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  align-items: flex-start;
  min-width: 0;
}

.license-field,
.license-actions,
.license-profile {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  align-items: center;
  min-width: 0;
}

.license-import :deep(.el-textarea) {
  width: 100%;
  max-width: var(--measure-form);
}
</style>
