<template>
  <div class="org-home" :aria-busy="refreshing">
    <page-header :title="pageTitle" :subtitle="T('OrgHomeHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="refreshing" :disabled="refreshing" @click="refreshAll">{{ T('Refresh') }}</el-button>
        <router-link
            v-if="addMemberLocation"
            :to="addMemberLocation"
            custom
            v-slot="{ href, navigate }"
        >
          <el-button type="primary" tag="a" :href="href" @click="navigate">{{ T('OrgHomeAddMember') }}</el-button>
        </router-link>
      </template>
    </page-header>

    <el-alert
        v-if="currentError"
        class="org-alert"
        :type="currentOrg ? 'warning' : 'error'"
        :closable="false"
        show-icon
        :title="T('OrgHomeCurrentLoadFailed')"
        :description="errorDetail(currentError)"
    />

    <nav v-if="hasQuickLinks" class="org-quick-links" :aria-label="T('OrgHomeLinksTitle')">
      <span class="org-quick-links__label">{{ T('OrgHomeLinksTitle') }}</span>
      <router-link v-if="canViewUsers" :to="orgLink('OrgUsers')" class="org-quick-link">{{ T('OrgHomeLinkUsers') }}</router-link>
      <router-link v-if="canViewDevices" :to="orgLink('OrgDevices')" class="org-quick-link">{{ T('OrgHomeLinkDevices') }}</router-link>
      <router-link v-if="canViewAudit" :to="orgLink('OrgAudit')" class="org-quick-link">{{ T('OrgHomeLinkAudit') }}</router-link>
    </nav>

    <page-section :title="T('OrgHomeOverviewTitle')" :subtitle="T('OrgHomeOverviewHelp')">
      <template v-if="dashboardError" #actions>
        <el-button size="small" @click="loadDashboard(true)">{{ T('Retry') }}</el-button>
      </template>
      <el-alert
          v-if="dashboardError && dashboard"
          class="org-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('OrgRefreshFailedPrevious')"
          :description="errorDetail(dashboardError)"
      />
      <el-alert
          v-else-if="dashboardError"
          class="org-alert"
          type="error"
          :closable="false"
          show-icon
          :title="T('OrgHomeDashboardFailed')"
          :description="errorDetail(dashboardError)"
      />
      <div v-if="orgStore.dashboardLoading && !dashboard" class="org-loading" role="status" aria-live="polite">
        <loading-state :title="T('OrgHomeLoading')" />
      </div>
      <dl class="org-stat-grid">
        <div v-for="stat in statTiles" :key="stat.key" class="org-stat-tile">
          <dt class="org-stat-label">{{ T(stat.labelKey) }}</dt>
          <dd class="org-stat-value">{{ stat.value }}</dd>
        </div>
      </dl>
    </page-section>

    <page-section v-if="canViewLicense" :title="T('OrgHomeLicenseTitle')" :subtitle="T('OrgHomeLicenseHelp')">
      <template #actions>
        <el-button v-if="licenseError" size="small" @click="loadLicense(true)">{{ T('Retry') }}</el-button>
        <router-link v-if="canViewLicense" :to="orgLink('OrgLicense')" class="org-section-link">{{ T('OrgHomeOpenLicense') }}</router-link>
      </template>
      <el-alert
          v-if="licenseError && licenseData"
          class="org-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('OrgRefreshFailedPrevious')"
          :description="errorDetail(licenseError)"
      />
      <el-alert
          v-else-if="licenseError"
          class="org-alert"
          type="error"
          :closable="false"
          show-icon
          :title="T('OrgHomeLicenseFailed')"
          :description="errorDetail(licenseError)"
      />
      <div v-if="orgStore.licenseLoading && !licenseData" class="org-loading" role="status" aria-live="polite">
        <loading-state :title="T('OrgHomeLoading')" />
      </div>
      <el-alert
          v-if="licenseData && !licenseData.enforced"
          class="org-alert"
          type="success"
          :closable="false"
          show-icon
          :title="T('LicenseOffNotice')"
      />
      <el-alert
          v-else-if="licenseExpired"
          class="org-alert"
          type="error"
          :closable="false"
          show-icon
          :title="T('OrgHomeLicenseExpiredAlert')"
      >
        <router-link v-if="canViewLicense" :to="orgLink('OrgLicense')" class="org-inline-link">
          {{ T('OrgHomeOpenLicense') }}
        </router-link>
      </el-alert>
      <el-alert
          v-else-if="licenseGrace"
          class="org-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="graceAlertTitle"
      >
        <router-link v-if="canViewLicense" :to="orgLink('OrgLicense')" class="org-inline-link">
          {{ T('OrgHomeOpenLicense') }}
        </router-link>
      </el-alert>

      <el-descriptions :column="1" border>
        <el-descriptions-item :label="T('OrgSeatLabel')">
          <div class="org-seat-line">
            <strong class="org-seat-value">{{ seatUsageText }}</strong>
            <el-tag v-if="seat.overLimit" type="warning">{{ T('OrgQuotaOver') }}</el-tag>
            <info-hint :label="T('OrgSeatsHelp')">
              <span>{{ T('OrgSeatsHelp') }}</span>
            </info-hint>
          </div>
          <p v-if="seat.overLimit" class="org-hint">{{ T('OrgSeatLimitExceeded') }}</p>
        </el-descriptions-item>
        <el-descriptions-item :label="T('LicenseState')">
          <template v-if="licenseData">
            <el-tag :type="licenseStateTagType(licenseData.state)">{{ stateLabel }}</el-tag>
            <span v-if="licenseData.state_reason" class="org-hint">{{ stateReasonLabel(licenseData.state_reason) }}</span>
          </template>
          <span v-else>—</span>
        </el-descriptions-item>
        <el-descriptions-item :label="T('LicenseExpiresAt')">
          <div v-if="licenseData" class="org-date">
            <cell-text :text="formatTime(licenseData.expires_at)" />
            <span v-if="daysLeft !== null && licenseData.state !== 'grace'" class="org-hint">
              ({{ T('LicenseDaysLeft', { count: daysLeft }, daysLeft) }})
            </span>
          </div>
          <span v-else>—</span>
        </el-descriptions-item>
        <el-descriptions-item
            v-if="licenseData && (licenseData.grace_until || licenseData.state === 'grace')"
            :label="T('LicenseGraceUntil')"
        >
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
        <el-descriptions-item :label="T('LicenseFeatures')">
          <div v-if="licenseData && licenseData.features.length" class="org-tag-list">
            <el-tag v-for="id in licenseData.features" :key="id" class="org-chip" type="success">{{ featureLabel(id) }}</el-tag>
          </div>
          <span v-else-if="licenseData" class="org-hint">{{ T('LicenseNoFeatures') }}</span>
          <span v-else>—</span>
        </el-descriptions-item>
        <el-descriptions-item :label="T('LicenseDeniedFeatures')">
          <div v-if="licenseData && licenseData.denied_features.length" class="org-tag-list">
            <el-tag v-for="id in licenseData.denied_features" :key="id" class="org-chip" type="info">{{ featureLabel(id) }}</el-tag>
          </div>
          <span v-else-if="licenseData" class="org-hint">{{ T('LicenseNoDeniedFeatures') }}</span>
          <span v-else>—</span>
        </el-descriptions-item>
      </el-descriptions>
    </page-section>
  </div>
</template>

<script setup lang="ts">
  import { computed, onMounted, ref } from 'vue'
  import { Refresh } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { useUserStore } from '@/store/user'
  import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes'
  import { orgCurrent, orgDashboard } from '@/api/client'
  import { loadOrgLicense as loadLicense } from './composables/orgLicenseCache'
  import { matchesOrgId, orgLocation } from '@/utils/orgContext'
  import { ORG_PERMISSION } from '@/utils/orgPermissions'
  import { useDisplayTime } from '@/composables/useDisplayTime'
  import {
    formatLicenseTime,
    licenseDaysLeft,
    licenseFeatureLabel,
    licenseGracePeriodDays,
    licenseIsExpired,
    licenseIsGrace,
    licenseStateLabel,
    licenseStateReasonLabel,
    licenseStateTagType,
    type LicenseTranslate,
  } from '@/views/license/licenseLabels'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from './orgErrors'
  import {
    orgCountText,
    orgSeatSummary,
    orgSeatUsageText,
    projectOrgLicense,
  } from './orgView'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import InfoHint from '@/components/ui/InfoHint.vue'
  import CellText from '@/components/ui/CellText.vue'

  const orgStore = useOrgStore()
  const userStore = useUserStore()
  const display = useDisplayTime()
  const translate: LicenseTranslate = (key, params, num) => T(key, params, num)

  const currentLoading = ref(false)
  const currentError = ref('')
  const currentOrg = computed(() => orgStore.currentOrg)
  const dashboard = computed(() => orgStore.dashboard)
  const licenseData = computed(() => orgStore.license ? projectOrgLicense(orgStore.license) : null)
  const licenseExpired = computed(() => licenseIsExpired(licenseData.value))
  const licenseGrace = computed(() => licenseIsGrace(licenseData.value))
  const refreshing = computed(() => currentLoading.value || orgStore.dashboardLoading || orgStore.licenseLoading)
  const dashboardError = computed(() => orgStore.dashboardError)
  const licenseError = computed(() => orgStore.licenseError)

  const pageTitle = computed(() => {
    const name = typeof orgStore.currentOrg?.name === 'string' ? orgStore.currentOrg.name.trim() : ''
    return name || T('OrgHome')
  })

  const seat = computed(() => orgSeatSummary(licenseData.value))
  const seatUsageText = computed(() => orgSeatUsageText(licenseData.value, translate))
  const daysLeft = computed(() => licenseDaysLeft(licenseData.value))
  const stateLabel = computed(() => licenseData.value ? licenseStateLabel(licenseData.value.state, translate) : '')
  const graceAlertTitle = computed(() => {
    const days = daysLeft.value
    return T('OrgHomeLicenseGraceAlert', { count: days ?? '—' }, days ?? undefined)
  })

  const statTiles = computed(() => {
    const stats = dashboard.value
    return [
      { key: 'total_users', labelKey: 'OrgStatTotalUsers', value: orgCountText(stats?.total_users) },
      { key: 'enabled_users', labelKey: 'OrgStatEnabledUsers', value: orgCountText(stats?.enabled_users) },
      { key: 'disabled_users', labelKey: 'OrgStatDisabledUsers', value: orgCountText(stats?.disabled_users) },
      { key: 'total_groups', labelKey: 'OrgStatGroups', value: orgCountText(stats?.total_groups) },
      { key: 'total_device_groups', labelKey: 'OrgStatDeviceGroups', value: orgCountText(stats?.total_device_groups) },
      { key: 'total_devices', labelKey: 'OrgStatDevices', value: orgCountText(stats?.total_devices) },
    ]
  })

  const canAccess = (name: string): boolean => canAccessRoute(userStore.route_names, name)
  const canReadOrg = computed(() => orgStore.can(ORG_PERMISSION.read))
  const canViewUsers = computed(() =>
    canAccess('OrgUsers') && orgStore.can(ORG_PERMISSION.usersRead))
  const canViewDevices = computed(() =>
    canAccess('OrgDevices') && orgStore.can(ORG_PERMISSION.devicesRead))
  const canViewAudit = computed(() =>
    canAccess('OrgAudit') && orgStore.can(ORG_PERMISSION.auditRead))
  const canViewLicense = computed(() =>
    canAccess('OrgLicense') && orgStore.can(ORG_PERMISSION.licenseRead))
  const hasQuickLinks = computed(() => canViewUsers.value || canViewDevices.value || canViewAudit.value)
  const orgLink = (name: string) => orgLocation(name, orgStore.isGlobalAdmin, orgStore.selectedOrgId)
  const addMemberLocation = computed(() => {
    if (!orgStore.can(ORG_PERMISSION.usersCreate) || !canAccess('OrgUserAdd')) return null
    return orgLink('OrgUserAdd')
  })

  const errorDetail = (key: string): string => (key ? T(key) : '')
  const stateReasonLabel = (reason: string): string => licenseStateReasonLabel(reason, translate)
  const featureLabel = (id: string): string => licenseFeatureLabel(id, translate)
  const formatTime = (value: number): string =>
    formatLicenseTime(value, (unix, options) => display.formatDateTime(unix, options))

  const loadCurrent = async (): Promise<void> => {
    if (currentLoading.value) return
    currentLoading.value = true
    const epoch = orgStore.contextEpoch
    try {
      const res = await orgCurrent()
      if (orgStore.contextEpoch !== epoch) return
      const organization = res?.data
      if (!organization || !matchesOrgId(organization, orgStore.contextOrgId)) {
        currentError.value = ORG_ERROR_FALLBACK
        return
      }
      orgStore.setCurrentOrg(organization)
      currentError.value = ''
    } catch (error) {
      if (orgStore.contextEpoch !== epoch) return
      currentError.value = orgErrorKey(error, orgStore.license)
    } finally {
      currentLoading.value = false
    }
  }

  const loadDashboard = async (force = false): Promise<void> => {
    if (orgStore.dashboardLoading) return
    if (!force && orgStore.dashboard && !orgStore.dashboardStale) return
    const epoch = orgStore.contextEpoch
    orgStore.setDashboardLoading(true)
    orgStore.setDashboardError('')
    if (force) orgStore.invalidateDashboard()
    try {
      const res = await orgDashboard()
      if (orgStore.contextEpoch !== epoch) return
      const stats = res?.data
      if (!stats || typeof stats !== 'object') {
        orgStore.setDashboardError(ORG_ERROR_FALLBACK)
        orgStore.invalidateDashboard()
        return
      }
      orgStore.setDashboardCache(stats)
    } catch (error) {
      if (orgStore.contextEpoch !== epoch) return
      orgStore.setDashboardError(orgErrorKey(error, orgStore.license))
      orgStore.invalidateDashboard()
    } finally {
      if (orgStore.contextEpoch === epoch) orgStore.setDashboardLoading(false)
    }
  }

  const refreshAll = async (): Promise<void> => {
    if (refreshing.value) return
    orgStore.invalidateMutationCaches()
    const tasks: Promise<void>[] = []
    if (canReadOrg.value) tasks.push(loadCurrent(), loadDashboard(true))
    if (canViewLicense.value) tasks.push(loadLicense(true))
    await Promise.all(tasks)
  }

  onMounted(() => {
    if (canReadOrg.value) {
      if (!orgStore.currentOrg) void loadCurrent()
      void loadDashboard()
    }
    if (canViewLicense.value) void loadLicense()
  })
</script>

<style scoped lang="scss">
.org-home {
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

.org-quick-links {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2) var(--space-4);
  min-width: 0;
}

.org-quick-links__label {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
}

.org-quick-link,
.org-section-link,
.org-inline-link {
  color: var(--color-primary);
  font-weight: 500;
  text-decoration: none;
  overflow-wrap: anywhere;
}

.org-quick-link:hover,
.org-section-link:hover,
.org-inline-link:hover {
  text-decoration: underline;
}

.org-stat-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
  gap: var(--space-3);
  margin: 0;
  padding: 0;
  min-width: 0;
}

.org-stat-tile {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  min-width: 0;
  padding: var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
}

.org-stat-label {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.org-stat-value {
  margin: 0;
  color: var(--color-text);
  font-size: var(--font-size-h1);
  font-weight: 700;
  line-height: var(--line-height-h1);
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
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

.org-date .org-hint {
  margin-left: 0;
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

.org-home :deep(.el-descriptions__content),
.org-home :deep(.el-descriptions__label) {
  overflow-wrap: anywhere;
}
</style>
