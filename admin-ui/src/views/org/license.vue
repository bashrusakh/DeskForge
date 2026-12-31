<template>
  <div class="org-license" :aria-busy="licenseLoading">
    <page-header :title="T('OrgLicense')" :subtitle="T('OrgLicenseHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="licenseLoading" :disabled="licenseLoading" @click="loadLicense(true)">{{ T('Refresh') }}</el-button>
      </template>
    </page-header>

    <el-alert class="org-alert" type="info" :closable="false" show-icon :title="T('OrgLicenseReadOnlyNotice')" />

    <div v-if="licenseLoading && !licenseData" class="org-loading" role="status" aria-live="polite">
      <loading-state :title="T('OrgLicenseLoading')" />
    </div>
    <div v-else-if="licenseError && !licenseData" class="org-load-error">
      <el-alert
          type="error"
          :closable="false"
          show-icon
          :title="T('OrgLicenseLoadFailed')"
          :description="errorDetail(licenseError)"
      />
      <el-button @click="loadLicense(true)">{{ T('Retry') }}</el-button>
    </div>
    <div v-else-if="!licenseData" class="org-loading" role="status" aria-live="polite">
      <loading-state :title="T('OrgLicenseLoading')" />
    </div>
    <template v-else>
      <el-alert
          v-if="licenseError"
          class="org-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('OrgRefreshFailedPrevious')"
          :description="errorDetail(licenseError)"
      />
      <p v-if="licenseLoading" class="org-refreshing" role="status" aria-live="polite">{{ T('OrgRefreshing') }}</p>

      <page-section :title="T('LicenseStatusTitle')" :subtitle="T('LicenseStatusHelp')">
        <el-alert
            v-if="!licenseData.enforced"
            class="org-alert"
            type="success"
            :closable="false"
            show-icon
            :title="T('LicenseOffNotice')"
        />
        <el-alert
            v-for="(warning, index) in licenseData.warnings"
            :key="warningKey(warning, index)"
            class="org-alert"
            :type="licenseWarningType(warning)"
            :closable="false"
            show-icon
            :title="warningLabel(warning)"
        />
        <el-alert
            v-if="overQuotaEntries.length"
            class="org-alert"
            type="warning"
            :closable="false"
            show-icon
            :title="T('LicenseOverQuotaTitle')"
        >
          <div>{{ T('LicenseOverQuotaHelp') }}</div>
          <div v-for="entry in overQuotaEntries" :key="entry.name">{{ entry.text }}</div>
        </el-alert>

        <el-descriptions :column="1" border>
          <el-descriptions-item :label="T('LicenseState')">
            <el-tag :type="licenseStateTagType(licenseData.state)">{{ stateLabel }}</el-tag>
            <span v-if="licenseData.state_reason" class="org-hint">{{ stateReasonLabel(licenseData.state_reason) }}</span>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseProfile')">
            <el-tag :type="licenseProfileTagType(licenseData.profile)">{{ profileLabel }}</el-tag>
          </el-descriptions-item>
          <el-descriptions-item :label="T('OrgLicenseEnforcedLabel')">
            <el-tag :type="licenseData.enforced ? 'info' : 'success'">
              {{ licenseData.enforced ? T('OrgLicenseEnforced') : T('OrgLicenseNotEnforced') }}
            </el-tag>
          </el-descriptions-item>
          <el-descriptions-item :label="T('LicenseExpiresAt')">
            <div class="org-date">
              <cell-text :text="formatTime(licenseData.expires_at)" />
              <span v-if="daysLeft !== null && licenseData.state !== 'grace'" class="org-hint">
                ({{ T('LicenseDaysLeft', { count: daysLeft }, daysLeft) }})
              </span>
            </div>
          </el-descriptions-item>
          <el-descriptions-item v-if="licenseData.grace_until" :label="T('LicenseGraceUntil')">
            <div class="org-date">
              <cell-text :text="formatTime(licenseData.grace_until)" />
              <span v-if="daysLeft !== null && licenseData.state === 'grace'" class="org-hint">
                ({{ T('LicenseDaysLeft', { count: daysLeft }, daysLeft) }})
              </span>
              <span v-if="licenseData.grace_period_seconds > 0" class="org-hint">
                ({{ T('LicenseGracePeriod', { days: licenseGracePeriodDays(licenseData.grace_period_seconds) }) }})
              </span>
            </div>
          </el-descriptions-item>
        </el-descriptions>
      </page-section>

      <page-section :title="T('OrgLicenseFeaturesTitle')">
        <div class="org-feature-groups">
          <div class="org-feature-group">
            <h3 class="org-subheading">{{ T('LicenseFeatures') }}</h3>
            <div v-if="licenseData.features.length" class="org-tag-list">
              <el-tag v-for="id in licenseData.features" :key="id" class="org-chip" type="success">{{ featureLabel(id) }}</el-tag>
            </div>
            <p v-else class="org-hint">{{ T('LicenseNoFeatures') }}</p>
          </div>
          <div class="org-feature-group">
            <h3 class="org-subheading">{{ T('LicenseDeniedFeatures') }}</h3>
            <div v-if="licenseData.denied_features.length" class="org-tag-list">
              <el-tag v-for="id in licenseData.denied_features" :key="id" class="org-chip" type="info">{{ featureLabel(id) }}</el-tag>
            </div>
            <p v-else class="org-hint">{{ T('LicenseNoDeniedFeatures') }}</p>
          </div>
        </div>
      </page-section>

      <page-section :title="T('OrgLicenseLimitsTitle')" :subtitle="T('OrgLicenseLimitsHelp')">
        <div class="org-limits">
          <div class="org-seat-row">
            <span class="org-field-label">{{ T('OrgSeatLabel') }}</span>
            <div class="org-seat-line">
              <strong class="org-seat-value">{{ seatUsageText }}</strong>
              <el-tag v-if="seat.overLimit" type="warning">{{ T('OrgQuotaOver') }}</el-tag>
              <info-hint :label="T('OrgSeatsHelp')">
                <span>{{ T('OrgSeatsHelp') }}</span>
              </info-hint>
            </div>
            <p v-if="seat.overLimit" class="org-hint">{{ T('OrgSeatLimitExceeded') }}</p>
          </div>

          <div v-if="quotaRows.length" class="org-quota-table-wrap">
            <table class="org-quota-table">
              <thead>
                <tr>
                  <th scope="col">{{ T('OrgLicenseQuotaColumn') }}</th>
                  <th scope="col">{{ T('OrgLicenseLimitColumn') }}</th>
                  <th scope="col">{{ T('OrgLicenseUsedColumn') }}</th>
                  <th scope="col">{{ T('OrgLicenseRemainingColumn') }}</th>
                  <th scope="col">{{ T('OrgLicenseStatusColumn') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="row in quotaRows" :key="row.name" :class="{ 'org-quota-row--over': row.overQuota }">
                  <th scope="row">{{ quotaLabel(row.name) }}</th>
                  <td class="org-num">{{ quotaLimitText(row) }}</td>
                  <td class="org-num">{{ quotaUsedText(row) }}</td>
                  <td class="org-num">{{ quotaRemainingText(row) }}</td>
                  <td>
                    <el-tag :type="row.overQuota ? 'warning' : row.unlimited ? 'info' : 'success'">
                      {{ row.overQuota ? T('OrgQuotaOver') : row.unlimited ? T('OrgUnlimited') : T('OrgQuotaWithin') }}
                    </el-tag>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <p v-else class="org-hint">{{ T('LicenseQuotasUnset') }}</p>
        </div>
      </page-section>
    </template>
  </div>
</template>

<script setup lang="ts">
  import { computed, onMounted } from 'vue'
  import { Refresh } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { orgLicense } from '@/api/client'
  import { useDisplayTime } from '@/composables/useDisplayTime'
  import {
    formatLicenseTime,
    licenseDaysLeft,
    licenseFeatureLabel,
    licenseGracePeriodDays,
    licenseProfileLabel,
    licenseProfileTagType,
    licenseQuotaLabel,
    licenseStateLabel,
    licenseStateReasonLabel,
    licenseStateTagType,
    licenseWarningText,
    licenseWarningType,
    type LicenseTranslate,
    type LicenseWarningLike,
  } from '@/views/license/licenseLabels'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import {
    orgOverQuotaEntries,
    orgQuotaLimitText,
    orgQuotaRemainingText,
    orgQuotaRows,
    orgQuotaUsedText,
    orgSeatSummary,
    orgSeatUsageText,
    projectOrgLicense,
    type OrgQuotaRow,
  } from './orgView'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import CellText from '@/components/ui/CellText.vue'

  const orgStore = useOrgStore()
  const display = useDisplayTime()
  const translate: LicenseTranslate = (key, params, num) => T(key, params, num)

  const licenseLoading = computed(() => orgStore.licenseLoading)
  const licenseError = computed(() => orgStore.licenseError)
  const licenseData = computed(() => orgStore.license ? projectOrgLicense(orgStore.license) : null)
  const stateLabel = computed(() => licenseData.value ? licenseStateLabel(licenseData.value.state, translate) : '')
  const profileLabel = computed(() => licenseData.value ? licenseProfileLabel(licenseData.value.profile, translate) : '')
  const seat = computed(() => orgSeatSummary(licenseData.value))
  const seatUsageText = computed(() => orgSeatUsageText(licenseData.value, translate))
  const daysLeft = computed(() => licenseDaysLeft(licenseData.value))
  const quotaRows = computed(() => orgQuotaRows(licenseData.value))
  const overQuotaEntries = computed(() => orgOverQuotaEntries(licenseData.value, translate))

  const errorDetail = (key: string): string => (key ? T(key) : '')
  const stateReasonLabel = (reason: string): string => licenseStateReasonLabel(reason, translate)
  const featureLabel = (id: string): string => licenseFeatureLabel(id, translate)
  const quotaLabel = (name: string): string => licenseQuotaLabel(name, translate)
  const warningLabel = (warning: LicenseWarningLike): string => licenseWarningText(warning, translate)
  const warningKey = (warning: LicenseWarningLike, index: number): string => `${warning.code || 'warning'}-${index}`
  const formatTime = (value: number): string =>
    formatLicenseTime(value, (unix, options) => display.formatDateTime(unix, options))
  const quotaLimitText = (row: OrgQuotaRow): string => orgQuotaLimitText(row, translate)
  const quotaUsedText = (row: OrgQuotaRow): string => orgQuotaUsedText(row)
  const quotaRemainingText = (row: OrgQuotaRow): string => orgQuotaRemainingText(row)

  const loadLicense = async (force = false): Promise<void> => {
    if (orgStore.licenseLoading) return
    if (!force && orgStore.license && !orgStore.licenseStale) return
    const epoch = orgStore.contextEpoch
    orgStore.setLicenseLoading(true)
    orgStore.setLicenseError('')
    if (force) orgStore.invalidateLicense()
    try {
      const res = await orgLicense()
      if (orgStore.contextEpoch !== epoch) return
      const data = res?.data
      if (!data || typeof data !== 'object') {
        orgStore.setLicenseError(ORG_ERROR_FALLBACK)
        orgStore.invalidateLicense()
        return
      }
      orgStore.setLicenseCache(data)
    } catch (error) {
      if (orgStore.contextEpoch !== epoch) return
      orgStore.setLicenseError(orgErrorKey(error, orgStore.license))
      orgStore.invalidateLicense()
    } finally {
      if (orgStore.contextEpoch === epoch) orgStore.setLicenseLoading(false)
    }
  }

  onMounted(() => {
    void loadLicense()
  })
</script>

<style scoped lang="scss">
.org-license {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-alert {
  margin-bottom: var(--space-1);
}

.org-loading {
  margin-bottom: var(--space-2);
}

.org-load-error {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-2);
  min-width: 0;
}

.org-refreshing {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.org-date {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--space-1) var(--space-2);
  min-width: 0;
}

.org-date :deep(.cell-text),
.org-date :deep(.disclosure-tooltip__trigger) {
  width: auto;
}

.org-hint {
  margin: 0 0 0 var(--space-2);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.org-date .org-hint,
.org-feature-group .org-hint,
.org-seat-row .org-hint,
.org-limits > .org-hint {
  margin-left: 0;
}

.org-feature-groups {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  gap: var(--space-4);
  min-width: 0;
}

.org-feature-group {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.org-subheading {
  margin: 0;
  color: var(--color-text);
  font-size: var(--font-size-body);
  font-weight: 700;
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-tag-list {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
  min-width: 0;
}

.org-chip {
  height: auto;
  white-space: normal;
  overflow-wrap: anywhere;
}

.org-limits {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-seat-row {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.org-field-label {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
}

.org-seat-line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.org-seat-value {
  color: var(--color-text);
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
}

.org-quota-table-wrap {
  overflow-x: auto;
  min-width: 0;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
}

.org-quota-table {
  width: 100%;
  border-collapse: collapse;
  background: var(--color-surface);
  font-size: var(--font-size-secondary);
}

.org-quota-table th,
.org-quota-table td {
  padding: var(--space-2) var(--space-3);
  border-bottom: 1px solid var(--color-border);
  text-align: left;
  vertical-align: top;
  overflow-wrap: anywhere;
}

.org-quota-table thead th {
  color: var(--color-muted);
  font-weight: 600;
  background: var(--color-surface-2);
}

.org-quota-table tbody tr:last-child th,
.org-quota-table tbody tr:last-child td {
  border-bottom: 0;
}

.org-quota-table tbody th {
  color: var(--color-text);
  font-weight: 600;
}

.org-quota-table .org-num {
  font-variant-numeric: tabular-nums;
}

.org-quota-row--over {
  background: var(--semantic-danger-bg);
}

.org-license :deep(.el-descriptions__content),
.org-license :deep(.el-descriptions__label) {
  overflow-wrap: anywhere;
}
</style>
