<template>
  <div class="license-page">
    <page-header
        :title="T('License')"
        :subtitle="T('LicensePageHelp')"
        :eyebrow="T('Server')"
    >
      <template #actions>
        <el-button :loading="loading" @click="loadStatus">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>

    <div v-if="loading && !loaded" role="status">{{ T('DashboardLoading') }}</div>
    <el-alert v-else-if="loadError" type="error" :closable="false" show-icon :title="T('FailedToLoad')" />

    <template v-else>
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
        <el-descriptions :column="1" border>
          <el-descriptions-item :label="T('LicenseProfile')">
            <el-tag :type="profileTagType(status.profile)">{{ profileLabel(status.profile) }}</el-tag>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseState')">
            <el-tag :type="stateTagType(status.state)">{{ stateLabel(status.state) }}</el-tag>
            <span v-if="status.state_reason" class="license-hint">{{ stateReasonLabel(status.state_reason) }}</span>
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
          <el-descriptions-item :label="T('LicenseDeniedFeatures')">
            <template v-if="status.denied_features.length">
              <el-tag v-for="id in status.denied_features" :key="id" class="license-chip" type="info">
                {{ featureLabel(id) }}
              </el-tag>
            </template>
            <span v-else class="license-hint">{{ T('LicenseNoDeniedFeatures') }}</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseExpiresAt')">
            {{ status.expires_at ? formatTime(status.expires_at) : '—' }}
            <span v-if="daysLeft !== null" class="license-hint">
              ({{ T('LicenseDaysLeft', { count: daysLeft }, daysLeft) }})
            </span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseGraceUntil')">
            {{ status.grace_until ? formatTime(status.grace_until) : '—' }}
            <span class="license-hint">({{ T('LicenseGracePeriod', { days: Math.round((status.grace_period_seconds || 0) / 86400) }) }})</span>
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
            <code v-if="status.artifact_hash" class="license-hash">{{ status.artifact_hash }}</code>
            <span v-else class="license-hint">—</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseImportedAt')">
            {{ status.imported_at ? formatTime(status.imported_at) : '—' }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseLastSeenAt')">
            {{ status.last_seen_at ? formatTime(status.last_seen_at) : '—' }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicensePublicKeys')">
            {{ T('LicensePublicKeysConfigured', { count: status.public_keys_configured }) }}
          </el-descriptions-item>
        </el-descriptions>
      </page-section>

      <page-section :title="T('LicenseImportTitle')" :subtitle="T('LicenseImportHelp')">
        <div class="license-import">
          <el-upload
              :auto-upload="false"
              :show-file-list="false"
              accept=".license,.json,application/json"
              :on-change="onFileChange"
          >
            <el-button>{{ T('LicenseChooseFile') }}</el-button>
          </el-upload>
          <label class="license-label" for="license-artifact">{{ T('LicenseArtifactLabel') }}</label>
          <el-input
              id="license-artifact"
              v-model="artifact"
              type="textarea"
              :rows="6"
              spellcheck="false"
              :placeholder="T('LicenseArtifactPlaceholder')"
          />
          <div class="license-actions">
            <el-button type="primary" :loading="importing" :disabled="!artifact.trim()" @click="doImport">
              {{ T('LicenseImportAction') }}
            </el-button>
            <el-button :disabled="!artifact" @click="artifact = ''">{{ T('Cancel') }}</el-button>
          </div>
        </div>
      </page-section>

      <page-section :title="T('LicenseProfileTitle')" :subtitle="T('LicenseProfileHelp')">
        <div class="license-profile">
          <el-radio-group v-model="profileDraft">
            <el-radio-button value="off">{{ T('LicenseProfileOff') }}</el-radio-button>
            <el-radio-button value="self_hosted">{{ T('LicenseProfileSelfHosted') }}</el-radio-button>
            <el-radio-button value="cloud">{{ T('LicenseProfileCloud') }}</el-radio-button>
          </el-radio-group>
          <el-button
              type="primary"
              :loading="savingProfile"
              :disabled="profileDraft === status.profile"
              @click="saveProfile"
          >
            {{ T('Save') }}
          </el-button>
        </div>
      </page-section>

      <page-section :title="T('LicenseResetClockTitle')" :subtitle="T('LicenseResetClockHelp')">
        <el-button :loading="resettingClock" :disabled="!status.license_id" @click="doResetClock">
          {{ T('LicenseResetClockAction') }}
        </el-button>
      </page-section>

      <danger-zone :title="T('LicenseRevokeTitle')" :subtitle="T('LicenseRevokeHelp')">
        <el-button
            type="danger"
            plain
            :loading="revoking"
            :disabled="!status.license_id || status.state === 'revoked'"
            @click="doRevoke"
        >
          {{ T('LicenseRevokeAction') }}
        </el-button>
      </danger-zone>
    </template>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { status as getStatus, importLicense, updateProfile, revokeLicense, resetClock } from '@/api/license'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import DangerZone from '@/components/ui/DangerZone.vue'

// Mirrors service.MaxLicenseArtifactBytes: the server is authoritative, this is
// only an early, friendlier client-side bound.
const MAX_ARTIFACT_BYTES = 64 * 1024

const STATUS_DEFAULTS = {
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
}

const FEATURE_LABELS = {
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

const QUOTA_LABELS = {
  users: 'LicenseQuotaUsers',
  managed_devices: 'LicenseQuotaManagedDevices',
  relay_channels: 'LicenseQuotaRelayChannels',
  address_book_entries: 'LicenseQuotaAddressBookEntries',
  assignments: 'LicenseQuotaAssignments',
}

const STATE_LABELS = {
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
const STATE_REASON_LABELS = {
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

const status = ref({ ...STATUS_DEFAULTS })
const profileDraft = ref('off')
const artifact = ref('')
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
      used: status.value.usage?.[name] ?? 0,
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

const applyStatus = data => {
  const next = { ...STATUS_DEFAULTS, ...(data || {}) }
  next.features = Array.isArray(next.features) ? next.features : []
  next.denied_features = Array.isArray(next.denied_features) ? next.denied_features : []
  next.quotas = next.quotas && typeof next.quotas === 'object' ? next.quotas : {}
  next.usage = next.usage && typeof next.usage === 'object' ? next.usage : {}
  next.over_quota = Array.isArray(next.over_quota) ? next.over_quota : []
  next.warnings = Array.isArray(next.warnings) ? next.warnings : []
  status.value = next
  profileDraft.value = next.profile
}

// inspectArtifact returns the signed payload of a pasted artifact, or null
// when the text is not a readable license document. The server stays
// authoritative: this only powers a pre-import confirmation.
const inspectArtifact = text => {
  try {
    const doc = JSON.parse(text)
    const payload = doc?.payload
    return payload && typeof payload === 'object' ? payload : null
  } catch (_) {
    return null
  }
}

// confirmImport warns before an import that would not evaluate as valid now.
// The signature is checked by the server; this reads only the visible payload.
const confirmImport = async () => {
  const payload = inspectArtifact(artifact.value)
  if (!payload) return true
  // The server clock is authoritative for the validity check; the browser
  // clock is only a fallback when an older server omits it.
  const now = status.value.now || Math.floor(Date.now() / 1000)
  const issues = []
  if (payload.expires_at && payload.expires_at <= now) {
    issues.push(T('LicenseImportConfirmExpired', { time: formatTime(payload.expires_at) }))
  } else if (payload.not_before && payload.not_before > now) {
    issues.push(T('LicenseImportConfirmNotYetValid', { time: formatTime(payload.not_before) }))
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
  } catch (_) {
    return false
  }
}

const loadStatus = async () => {
  loading.value = true
  loadError.value = false
  try {
    const res = await getStatus()
    applyStatus(res.data)
    loaded.value = true
  } catch (e) {
    loadError.value = true
  } finally {
    loading.value = false
  }
}

const errorMessage = (e, fallbackKey) => e?.response?.data?.message || e?.message || T(fallbackKey)

const onFileChange = async uploadFile => {
  const raw = uploadFile?.raw
  if (!raw) return
  if (raw.size > MAX_ARTIFACT_BYTES) {
    ElMessage.error(T('LicenseFileTooLarge'))
    return
  }
  try {
    artifact.value = await raw.text()
  } catch (e) {
    ElMessage.error(T('LicenseFileReadFailed'))
  }
}

const doImport = async () => {
  if (!artifact.value.trim()) return
  if (!(await confirmImport())) return
  importing.value = true
  try {
    const res = await importLicense(artifact.value)
    applyStatus(res.data)
    artifact.value = ''
    ElMessage.success(T('LicenseImported'))
  } catch (e) {
    ElMessage.error(errorMessage(e, 'LicenseOperationFailed'))
  } finally {
    importing.value = false
  }
}

const saveProfile = async () => {
  if (profileDraft.value === status.value.profile) return
  if (profileDraft.value !== 'off') {
    try {
      await ElMessageBox.confirm(
        T('LicenseProfileConfirm', { profile: profileLabel(profileDraft.value) }),
        T('LicenseConfirmTitle'),
        { confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning' },
      )
    } catch (_) {
      return
    }
  }
  savingProfile.value = true
  try {
    const res = await updateProfile(profileDraft.value, profileDraft.value !== 'off')
    applyStatus(res.data)
    ElMessage.success(T('LicenseProfileSaved'))
  } catch (e) {
    ElMessage.error(errorMessage(e, 'LicenseOperationFailed'))
  } finally {
    savingProfile.value = false
  }
}

const doResetClock = async () => {
  try {
    await ElMessageBox.confirm(T('LicenseResetClockConfirm'), T('LicenseConfirmTitle'), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    })
  } catch (_) {
    return
  }
  resettingClock.value = true
  try {
    const res = await resetClock()
    applyStatus(res.data)
    ElMessage.success(T('LicenseResetClockDone'))
  } catch (e) {
    ElMessage.error(errorMessage(e, 'LicenseOperationFailed'))
  } finally {
    resettingClock.value = false
  }
}

const doRevoke = async () => {
  try {
    await ElMessageBox.confirm(T('LicenseRevokeConfirm'), T('LicenseConfirmTitle'), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    })
  } catch (_) {
    return
  }
  revoking.value = true
  try {
    const res = await revokeLicense()
    applyStatus(res.data)
    ElMessage.success(T('LicenseRevoked'))
  } catch (e) {
    ElMessage.error(errorMessage(e, 'LicenseOperationFailed'))
  } finally {
    revoking.value = false
  }
}

const formatTime = unix => (unix ? new Date(unix * 1000).toLocaleString() : '—')
const profileLabel = profile => T({
  off: 'LicenseProfileOff',
  self_hosted: 'LicenseProfileSelfHosted',
  cloud: 'LicenseProfileCloud',
}[profile] || 'LicenseProfileUnknown')
const stateLabel = state => T(STATE_LABELS[state] || 'LicenseStateUnknown')
const stateReasonLabel = reason => {
  const key = STATE_REASON_LABELS[reason]
  return key ? T(key) : reason
}
const featureLabel = id => T(FEATURE_LABELS[id] || id)
const quotaLabel = name => (QUOTA_LABELS[name] ? T(QUOTA_LABELS[name]) : name)
const quotaText = (name, limit) => {
  const used = status.value.usage?.[name]
  return used === undefined ? String(limit) : T('LicenseQuotaUsage', { used, limit })
}

const profileTagType = profile => ({ off: 'info', self_hosted: 'success', cloud: 'warning' }[profile] || 'info')
const stateTagType = state => ({
  valid: 'success',
  grace: 'warning',
  not_activated: 'info',
  expired: 'danger',
  invalid: 'danger',
  revoked: 'danger',
  clock_rollback: 'danger',
}[state] || 'info')

const warningType = warning => (warning.severity === 'error' ? 'error' : warning.severity === 'warning' ? 'warning' : 'info')
const warningText = warning => {
  const key = {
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
  }[warning.code]
  return key ? T(key, { count: warning.days_left ?? 0 }) : warning.code
}

onMounted(loadStatus)
</script>

<style scoped lang="scss">
.license-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.license-alert {
  margin-bottom: 4px;
}

.license-chip {
  margin: 0 6px 6px 0;
}

.license-hint {
  margin-left: 8px;
  color: var(--color-muted);
  font-size: 12px;
}

.license-hash {
  overflow-wrap: anywhere;
  white-space: normal;
}

.license-import {
  display: flex;
  flex-direction: column;
  gap: 12px;
  align-items: flex-start;
}

.license-actions,
.license-profile {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
  align-items: center;
}
</style>
