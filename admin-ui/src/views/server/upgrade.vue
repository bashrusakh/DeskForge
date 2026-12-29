<template>
  <div ref="pageRoot" class="upgrade-page" :aria-busy="loading">
    <page-header :title="T('UpgradeDiscovery')" :subtitle="T('UpgradeDiscoveryHelp')">
      <template #actions>
        <el-button
            ref="refreshButton"
            :icon="Refresh"
            :loading="loading"
            :disabled="loading"
            @click="refresh"
        >
          {{ T('Refresh') }}
        </el-button>
      </template>
    </page-header>

    <div v-if="loading && !report" role="status" aria-live="polite">
      <loading-state :title="T('DashboardLoading')" />
    </div>
    <el-alert
        v-else-if="loadError && !report"
        type="error"
        :closable="false"
        show-icon
        :title="T('FailedToLoad')"
        :description="loadError"
    />

    <template v-if="report">
      <el-alert
          v-if="loadError"
          type="warning"
          :closable="false"
          show-icon
          :title="T('DashboardRefreshFailedPrevious')"
          :description="loadError"
      />

      <p class="upgrade-note">{{ T('UpgradeEnglishDiagnostics') }}</p>

      <page-section :title="T('UpgradeBuildTitle')" :subtitle="T('UpgradeBuildHelp')">
        <el-descriptions class="upgrade-details" :column="1" border size="small" label-width="40%">
          <el-descriptions-item :label="T('UpgradeVersion')">
            <span>{{ report.build.version || '—' }}</span>
            <el-tag class="upgrade-chip" size="small" :type="report.build.beta ? 'warning' : 'info'">
              {{ report.build.beta ? T('UpgradeChannelBeta') : T('UpgradeChannelStable') }}
            </el-tag>
          </el-descriptions-item>
          <el-descriptions-item :label="T('UpgradeCommit')">
            <copyable-text v-if="report.build.commit" :text="report.build.commit" />
            <span v-else>—</span>
          </el-descriptions-item>
          <el-descriptions-item v-if="report.build.uptime" :label="T('UpgradeUptime')">
            {{ report.build.uptime }}
          </el-descriptions-item>
          <el-descriptions-item v-if="report.generatedAt" :label="T('UpgradeGeneratedAt')">
            {{ generatedAtText }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('UpgradeSchemaExpected')">
            {{ report.schema.expected ?? '—' }}
          </el-descriptions-item>
          <el-descriptions-item :label="T('UpgradeSchemaCurrent')">
            {{ report.schema.known ? report.schema.current : T('UpgradeSchemaUnknown') }}
          </el-descriptions-item>
        </el-descriptions>
      </page-section>

      <page-section :title="T('UpgradeCheckTitle')" :subtitle="T('UpgradeCheckHelp')">
        <div class="upgrade-actions">
          <el-button
              ref="checkButton"
              type="primary"
              :loading="checking"
              :disabled="checking"
              @click="checkForUpdates"
          >
            {{ T('UpgradeCheckAction') }}
          </el-button>
          <span v-if="!checkResult && !checkError" class="upgrade-muted">{{ T('UpgradeCheckIdle') }}</span>
        </div>

        <div class="upgrade-check-result" role="status" aria-live="polite">
          <el-alert
              v-if="checkError"
              type="error"
              :closable="false"
              show-icon
              :title="T('UpgradeCheckFailedTitle')"
              :description="checkError"
          />
          <template v-if="checkResult">
            <div v-if="checkError" class="upgrade-muted">{{ T('UpgradeCheckPrevious') }}</div>
            <template v-if="checkResult.status === 'up_to_date'">
              <el-alert
                  type="success"
                  :closable="false"
                  show-icon
                  :title="T('UpgradeUpToDateTitle')"
                  :description="T('UpgradeUpToDateDetail', { version: checkResult.currentVersion || '—' })"
              />
              <p v-if="checkResult.message" class="upgrade-note">{{ checkResult.message }}</p>
            </template>
            <template v-else-if="checkResult.status === 'update_available'">
              <el-alert
                  type="warning"
                  :closable="false"
                  show-icon
                  :title="T('UpgradeAvailableTitle')"
                  :description="T('UpgradeAvailableDetail', { version: checkResult.latestVersion || checkResult.latestTag || '—' })"
              />
              <p v-if="checkResult.message" class="upgrade-note">{{ checkResult.message }}</p>
              <el-descriptions class="upgrade-details" :column="1" border size="small" label-width="40%">
                <el-descriptions-item :label="T('UpgradeCurrent')">
                  {{ checkResult.currentVersion || '—' }}
                </el-descriptions-item>
                <el-descriptions-item :label="T('UpgradeLatest')">
                  <span>{{ checkResult.latestVersion || '—' }}</span>
                  <el-tag v-if="checkResult.latestTag" class="upgrade-chip" size="small" type="info">
                    {{ checkResult.latestTag }}
                  </el-tag>
                  <el-tag v-if="checkResult.latestChannel" class="upgrade-chip" size="small" type="info">
                    {{ checkResult.latestChannel }}
                  </el-tag>
                  <el-tag v-else-if="checkResult.latestBeta" class="upgrade-chip" size="small" type="warning">
                    {{ T('UpgradeChannelBeta') }}
                  </el-tag>
                </el-descriptions-item>
                <el-descriptions-item v-if="checkResult.schemaVersion !== null" :label="T('UpgradeSchemaVersion')">
                  {{ checkResult.schemaVersion }}
                </el-descriptions-item>
                <el-descriptions-item v-if="checkResult.releaseNotesUrl" :label="T('UpgradeReleaseNotes')">
                  <a :href="checkResult.releaseNotesUrl" target="_blank" rel="noopener noreferrer">{{ checkResult.releaseNotesUrl }}</a>
                </el-descriptions-item>
                <el-descriptions-item v-if="checkResult.manifestUrl" :label="T('UpgradeManifestUrl')">
                  <a :href="checkResult.manifestUrl" target="_blank" rel="noopener noreferrer">{{ checkResult.manifestUrl }}</a>
                </el-descriptions-item>
              </el-descriptions>

              <div v-if="checkResult.advisories.length" class="upgrade-block">
                <div class="upgrade-subtitle">{{ T('UpgradeAdvisories') }}</div>
                <ul class="upgrade-list">
                  <li v-for="(advisory, index) in checkResult.advisories" :key="advisory.id || index">
                    <el-tag size="small" :type="severityTagType(doctorSeverity(advisory.severity))">
                      {{ advisory.severity || T('UpgradeSeverityInfo') }}
                    </el-tag>
                    <span>{{ advisory.summary || advisory.id || '—' }}</span>
                    <a v-if="advisory.url" :href="advisory.url" target="_blank" rel="noopener noreferrer">
                      {{ T('UpgradeAdvisoryLink') }}
                    </a>
                  </li>
                </ul>
              </div>

              <div v-if="checkResult.migrations.length" class="upgrade-block">
                <div class="upgrade-subtitle">{{ T('UpgradeIrreversibleMigrations') }}</div>
                <ul class="upgrade-list">
                  <li v-for="(migration, index) in checkResult.migrations" :key="migration.version ?? index">
                    {{ T('UpgradeMigrationEntry', { version: migration.version ?? '?', summary: migration.summary || '—' }) }}
                  </li>
                </ul>
                <div class="upgrade-muted">{{ T('UpgradeIrreversibleHelp') }}</div>
              </div>
            </template>
            <el-alert
                v-else
                type="info"
                :closable="false"
                show-icon
                :title="T('UpgradeUnavailableTitle')"
                :description="unavailableText"
            />
          </template>
        </div>
      </page-section>

      <page-section :title="T('UpgradeEnvironmentTitle')" :subtitle="T('UpgradeEnvironmentHelp')">
        <data-table
            table-id="server.upgrade.environment"
            :data="report.environment"
            row-key="name"
            density="compact"
            border
            :empty-title="T('UpgradeEnvironmentEmpty')"
            :columns="environmentColumns"
        >
          <template #environmentName="{ row }">
            <code class="upgrade-env-name">{{ row.name || '—' }}</code>
          </template>
          <template #environmentState="{ row }">
            <el-tag size="small" :type="row.set ? 'success' : 'info'">
              {{ row.set ? T('UpgradeEnvironmentSet') : T('UpgradeEnvironmentNotSet') }}
            </el-tag>
          </template>
        </data-table>
      </page-section>

      <page-section :title="T('UpgradeFindingsTitle')" :subtitle="T('UpgradeFindingsHelp')">
        <div class="upgrade-summary">
          <el-tag size="small" :type="report.summary.errors ? 'danger' : 'info'">
            {{ T('UpgradeSeverityError') }}: {{ report.summary.errors }}
          </el-tag>
          <el-tag size="small" :type="report.summary.warnings ? 'warning' : 'info'">
            {{ T('UpgradeSeverityWarning') }}: {{ report.summary.warnings }}
          </el-tag>
          <el-tag size="small" type="info">
            {{ T('UpgradeSeverityInfo') }}: {{ report.summary.infos }}
          </el-tag>
        </div>

        <div v-for="group in findingGroups" :key="group.key" class="upgrade-block">
          <div class="upgrade-subtitle">{{ T(group.label) }}</div>
          <div v-if="!group.findings.length" class="upgrade-muted">{{ T('UpgradeNoFindings') }}</div>
          <ul v-else class="upgrade-findings">
            <li v-for="(finding, index) in group.findings" :key="finding.id || index" class="upgrade-finding">
              <div class="upgrade-finding__head">
                <el-tag size="small" :type="severityTagType(finding.severity)">
                  {{ severityLabel(finding.severity) }}
                </el-tag>
                <span class="upgrade-finding__title">{{ finding.title || '—' }}</span>
                <code v-if="finding.source" class="upgrade-finding__source">{{ finding.source }}</code>
              </div>
              <div v-if="finding.detail" class="upgrade-finding__detail">{{ finding.detail }}</div>
              <div v-if="finding.hint" class="upgrade-finding__hint">
                <span aria-hidden="true">↳</span> {{ finding.hint }}
              </div>
            </li>
          </ul>
        </div>
      </page-section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import type { ButtonInstance } from 'element-plus'
import { T } from '@/utils/i18n'
import { configDoctor, configUpdateCheck } from '@/api/client'
import { restoreFocusWhenLost, triggeredWithFocus } from '@/utils/focus'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import LoadingState from '@/components/ui/LoadingState.vue'
import CopyableText from '@/components/ui/CopyableText.vue'
import DataTable from '@/components/ui/DataTable.vue'
import {
  doctorSeverity,
  normalizeDoctorReport,
  normalizeUpdateCheck,
  severityTagType,
  type DoctorReportView,
  type DoctorSeverity,
  type UpdateCheckView,
} from './upgradeDoctor'

// Same bound the API applies to a server message.
const MAX_ERROR_TEXT = 200

const SEVERITY_LABELS: Record<DoctorSeverity, string> = {
  error: 'UpgradeSeverityError',
  warning: 'UpgradeSeverityWarning',
  info: 'UpgradeSeverityInfo',
}

const pageRoot = ref<HTMLElement | null>(null)
const refreshButton = ref<ButtonInstance | null>(null)
const checkButton = ref<ButtonInstance | null>(null)

const report = ref<DoctorReportView | null>(null)
const loading = ref(false)
const loadError = ref('')

const checkResult = ref<UpdateCheckView | null>(null)
const checking = ref(false)
const checkError = ref('')

let reportInFlight = false

const appLocale = (): string | undefined => document.documentElement.lang || undefined

const errorText = (error: unknown, fallback: string): string => {
  const source = error && typeof error === 'object'
    ? error as { response?: { data?: { message?: unknown } }, data?: { message?: unknown }, message?: unknown }
    : {}
  const message = [source.response?.data?.message, source.data?.message, source.message]
    .find(value => typeof value === 'string' && value.trim()) as string | undefined
  const value = (message || fallback).trim()
  return value.length > MAX_ERROR_TEXT ? value.slice(0, MAX_ERROR_TEXT) : value
}

const severityLabel = (severity: DoctorSeverity): string => T(SEVERITY_LABELS[severity])

const generatedAtText = computed(() => {
  const raw = report.value?.generatedAt || ''
  const date = new Date(raw)
  if (!raw || Number.isNaN(date.getTime())) return raw || '—'
  return new Intl.DateTimeFormat(appLocale(), { dateStyle: 'medium', timeStyle: 'short' }).format(date)
})

const findingGroups = computed(() => report.value
  ? [
      { key: 'features', label: 'UpgradeFeaturesGroup', findings: report.value.features },
      { key: 'deployment', label: 'UpgradeDeploymentGroup', findings: report.value.deployment },
    ]
  : [])

const environmentColumns = computed(() => [
  { label: T('UpgradeEnvironmentName'), slot: 'environmentName', minWidth: 280 },
  { prop: 'purpose', label: T('UpgradeEnvironmentPurpose'), minWidth: 260 },
  { label: T('UpgradeEnvironmentState'), slot: 'environmentState', width: 120, preserveWidth: true },
])

const unavailableText = computed(() => checkResult.value?.message
  || (checkResult.value?.status === 'unknown' ? T('UpgradeUnknownFallback') : T('UpgradeUnavailableFallback')))

// The report is a read-only GET and never contacts the network beyond this API.
const loadReport = async (): Promise<void> => {
  if (reportInFlight) return
  reportInFlight = true
  loading.value = true
  try {
    const res = await configDoctor()
    report.value = normalizeDoctorReport(res?.data)
    loadError.value = ''
  } catch (caught) {
    // Keep the previous report: a failed refresh must not discard valid data.
    loadError.value = errorText(caught, T('FailedToLoad'))
  } finally {
    loading.value = false
    reportInFlight = false
  }
}

// The update check reaches the published release manifest, so it runs only
// from this explicit action, never on mount.
const runUpdateCheck = async (): Promise<void> => {
  if (checking.value) return
  checking.value = true
  try {
    const res = await configUpdateCheck()
    checkResult.value = normalizeUpdateCheck(res?.data)
    checkError.value = ''
  } catch (caught) {
    // Keep the previous check result next to the failure.
    checkError.value = errorText(caught, T('UpgradeCheckFailedFallback'))
  } finally {
    checking.value = false
  }
}

// A loading button disables itself, which drops keyboard focus. Restore it
// only when the action was keyboard/mouse initiated and focus was lost.
const runKeepingFocus = async (
  event: Event | undefined,
  candidates: (HTMLElement | null | undefined)[],
  task: () => Promise<void>,
): Promise<void> => {
  const hadFocus = triggeredWithFocus(event)
  const focused = document.activeElement as HTMLElement | null
  await task()
  if (!hadFocus) return
  await nextTick()
  restoreFocusWhenLost(pageRoot.value, [focused, ...candidates])
}

const refresh = (event: Event) => runKeepingFocus(event, [refreshButton.value?.$el], loadReport)
const checkForUpdates = (event: Event) => runKeepingFocus(event, [checkButton.value?.$el], runUpdateCheck)

onMounted(loadReport)
</script>

<style scoped lang="scss">
.upgrade-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.upgrade-chip {
  margin-left: var(--space-2);
}

.upgrade-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.upgrade-muted {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  overflow-wrap: anywhere;
}

.upgrade-note {
  max-width: var(--measure-form);
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.upgrade-check-result {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  min-width: 0;

  &:not(:empty) {
    margin-top: var(--space-4);
  }
}

.upgrade-details {
  max-width: var(--measure-form);
  margin-top: var(--space-2);

  :deep(.el-descriptions__content) {
    overflow-wrap: anywhere;
  }
}

.upgrade-block {
  min-width: 0;
  margin-top: var(--space-4);
}

.upgrade-subtitle {
  margin-bottom: var(--space-2);
  color: var(--color-text);
  font-size: var(--font-size-secondary);
  font-weight: 700;
}

.upgrade-summary {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  margin-bottom: var(--space-2);
}

.upgrade-list {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  max-width: var(--measure-form);
  margin: 0;
  padding: 0;
  list-style: none;

  li {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--space-2);
    min-width: 0;
    overflow-wrap: anywhere;
  }
}

.upgrade-findings {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  max-width: var(--measure-form);
  margin: 0;
  padding: 0;
  list-style: none;
}

.upgrade-finding {
  min-width: 0;
  padding: var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-surface-2);
}

.upgrade-finding__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.upgrade-finding__title {
  min-width: 0;
  color: var(--color-text);
  font-weight: 600;
  overflow-wrap: anywhere;
}

.upgrade-finding__source {
  padding: 1px 6px;
  border-radius: 999px;
  background: var(--color-code-bg);
  color: var(--color-muted);
  font-family: var(--font-mono);
  font-size: 12px;
}

.upgrade-finding__detail,
.upgrade-finding__hint {
  margin-top: var(--space-1);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.upgrade-finding__hint {
  color: var(--color-text);
}

.upgrade-env-name {
  font-family: var(--font-mono);
  font-size: 12px;
  overflow-wrap: anywhere;
}
</style>
