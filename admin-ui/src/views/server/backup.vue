<template>
  <div class="backup-page" :aria-busy="loading || exporting">
    <page-header :title="T('Backup')" :subtitle="T('BackupPageHelp')">
      <template #actions>
        <el-button :icon="Refresh" :loading="loading" :disabled="loading" @click="loadConfig">
          {{ T('Refresh') }}
        </el-button>
      </template>
    </page-header>

    <div v-if="loading && !loaded" role="status" aria-live="polite">
      <loading-state :title="T('DashboardLoading')" />
    </div>
    <el-alert
        v-else-if="loadError && !loaded"
        class="backup-alert"
        type="error"
        :closable="false"
        show-icon
        :title="T('FailedToLoad')"
    />
    <el-alert
        v-else-if="loadError"
        class="backup-alert"
        type="warning"
        :closable="false"
        show-icon
        :title="T('DashboardRefreshFailedPrevious')"
    />

    <template v-if="loaded">
      <el-alert
          v-if="backupState === 'disabled'"
          class="backup-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('BackupDisabledTitle')"
      >
        <p>{{ T('BackupDisabledHelp', { env: 'RUSTDESK_API_BACKUP_ENABLED' }) }}</p>
      </el-alert>
      <el-alert
          v-else-if="backupState === 'unknown'"
          class="backup-alert"
          type="warning"
          :closable="false"
          show-icon
          :title="T('BackupStateUnknownTitle')"
      >
        <p>{{ T('BackupStateUnknownHelp') }}</p>
      </el-alert>

      <template v-else>
        <el-alert
            class="backup-alert"
            type="error"
            :closable="false"
            show-icon
            :title="T('BackupSecretWarning')"
        />

        <page-section :title="T('BackupExportTitle')" :subtitle="T('BackupExportHelp')">
          <div class="backup-export" :aria-busy="exporting">
            <div class="backup-group">
              <div class="backup-group__title">{{ T('BackupContentsTitle') }}</div>
              <ul class="backup-contents">
                <li>{{ T('BackupContentsDatabase') }}</li>
                <li>{{ T('BackupContentsKeys') }}</li>
                <li>{{ T('BackupContentsConfig') }}</li>
                <li>{{ T('BackupContentsUploads') }}</li>
                <li>{{ T('BackupContentsArtifacts') }}</li>
                <li>{{ T('BackupContentsDeployment') }}</li>
                <li>{{ T('BackupContentsManifest') }}</li>
              </ul>
            </div>

            <el-form
                ref="formRef"
                class="backup-form"
                :model="passwordForm"
                :rules="rules"
                label-position="top"
                @submit.prevent="requestExport"
            >
              <settings-list>
                <settings-row :label="T('BackupProtectPassword')" :hint="T('BackupProtectPasswordHint')">
                  <el-switch
                      v-model="protect"
                      :aria-label="T('BackupProtectPassword')"
                      :disabled="exporting"
                  />
                </settings-row>
              </settings-list>

              <template v-if="protect">
                <el-form-item :label="T('BackupPasswordLabel')" prop="password">
                  <el-input
                      id="backup-password"
                      v-model="passwordForm.password"
                      :type="showPassword ? 'text' : 'password'"
                      autocomplete="new-password"
                      :disabled="exporting"
                      @input="onPasswordInput"
                  >
                    <template #append>
                      <button
                          type="button"
                          class="backup-secret-toggle"
                          :aria-label="T('BackupPasswordLabel') + ': ' + T(showPassword ? 'HidePassword' : 'ShowPassword')"
                          :aria-pressed="showPassword"
                          @click="showPassword = !showPassword"
                      >
                        {{ T(showPassword ? 'HidePassword' : 'ShowPassword') }}
                      </button>
                    </template>
                  </el-input>
                </el-form-item>

                <el-form-item :label="T('BackupPasswordConfirmLabel')" prop="confirmPassword">
                  <el-input
                      id="backup-password-confirm"
                      v-model="passwordForm.confirmPassword"
                      :type="showPassword ? 'text' : 'password'"
                      autocomplete="new-password"
                      :disabled="exporting"
                  />
                </el-form-item>

                <p class="backup-hint">{{ T('BackupPasswordIrrecoverable') }}</p>
              </template>

              <div class="backup-actions">
                <el-button
                    type="primary"
                    native-type="submit"
                    :loading="exporting"
                    :disabled="exporting || submitting"
                >
                  {{ T('BackupDownloadAction') }}
                </el-button>
              </div>
            </el-form>

            <p class="backup-status" role="status" aria-live="polite" aria-atomic="true" :data-tone="status.tone">
              {{ status.text }}
            </p>
          </div>
        </page-section>
      </template>

      <page-section :title="T('BackupRestoreTitle')" :subtitle="T('BackupRestoreHelp')">
        <div class="backup-restore">
          <el-alert
              class="backup-alert"
              type="warning"
              :closable="false"
              show-icon
              :title="T('BackupRestoreOffline')"
          />
          <ol class="backup-restore-steps">
            <li>
              <strong class="backup-restore-step__title">{{ T('BackupRestoreStop') }}</strong>
              <p>{{ T('BackupRestoreStopHelp') }}</p>
            </li>
            <li>
              <strong class="backup-restore-step__title">{{ T('BackupRestoreRun') }}</strong>
              <p>{{ T('BackupRestoreRunHelp') }}</p>
            </li>
            <li>
              <strong class="backup-restore-step__title">{{ T('BackupRestoreStart') }}</strong>
              <p>{{ T('BackupRestoreStartHelp') }}</p>
            </li>
          </ol>
          <p class="backup-docs">
            <a
                href="https://github.com/bashrusakh/DeskForge/blob/main/docs/DEPLOYMENT.md"
                target="_blank"
                rel="noopener noreferrer"
            >{{ T('BackupRestoreDocs') }}</a>
          </p>
        </div>
      </page-section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { ElMessageBox, type FormInstance, type FormRules } from 'element-plus'
import { Refresh } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import { allConfig as fetchAllConfig, backupDownload, backupDownloadEncrypted } from '@/api/client'
import { downBlob } from '@/utils/file'
import { backupArchiveError, backupFilename, backupPasswordError } from './backupExport.ts'
import PageHeader from '@/components/ui/PageHeader.vue'
import PageSection from '@/components/ui/PageSection.vue'
import SettingsList from '@/components/ui/SettingsList.vue'
import SettingsRow from '@/components/ui/SettingsRow.vue'
import LoadingState from '@/components/ui/LoadingState.vue'

type StatusTone = 'info' | 'success' | 'error'

const config = ref<Record<string, unknown>>({})
const loaded = ref(false)
const loading = ref(false)
const loadError = ref(false)
const exporting = ref(false)
// Covers validation and the confirmation dialog, so a double submit cannot
// start two exports before the first one sets `exporting`.
const submitting = ref(false)

const protect = ref(false)
const showPassword = ref(false)
const passwordForm = reactive({ password: '', confirmPassword: '' })
const formRef = ref<FormInstance | null>(null)
const status = reactive<{ tone: StatusTone; text: string }>({ tone: 'info', text: '' })

// Absence is not false: an older server that does not report the field is
// unknown, not a disabled export.
const backupState = computed<'enabled' | 'disabled' | 'unknown'>(() => {
  const value = config.value.backup_enabled
  if (value === true) return 'enabled'
  if (value === false) return 'disabled'
  return 'unknown'
})

const passwordMessages: Record<string, string> = {
  required: 'BackupPasswordRequired',
  invalid: 'BackupPasswordInvalid',
  tooShort: 'BackupPasswordTooShort',
  tooLong: 'BackupPasswordTooLong',
}

const rules: FormRules = {
  // The server owns the real bounds; this mirrors them so the form rejects the
  // same passwords instead of counting UTF-16 units or characters as bytes.
  password: [{
    validator: (_rule, value, callback) => {
      const error = backupPasswordError(value)
      if (!error) return callback()
      callback(new Error(T(passwordMessages[error])))
    },
    trigger: 'blur',
  }],
  confirmPassword: [{
    validator: (_rule, value, callback) => {
      if (!value) return callback(new Error(T('BackupPasswordConfirmRequired')))
      if (value !== passwordForm.password) return callback(new Error(T('BackupPasswordMismatch')))
      callback()
    },
    trigger: 'blur',
  }],
}

const errorMessage = (error: unknown): string =>
  error instanceof Error ? error.message : String(error)

const loadConfig = async (): Promise<void> => {
  if (loading.value) return
  loading.value = true
  loadError.value = false
  try {
    const res = await fetchAllConfig()
    if (!res?.data || typeof res.data !== 'object' || Array.isArray(res.data)) throw new Error('Invalid configuration response')
    config.value = res.data as Record<string, unknown>
    loaded.value = true
  } catch (e) {
    // Bounded diagnostic: a raw request error can carry the api-token.
    console.error('Failed to load backup configuration:', errorMessage(e))
    loadError.value = true
  } finally {
    loading.value = false
  }
}

const backupErrorText = (error: unknown): string => {
  const failure = error as { response?: { status?: number }; code?: string | number } | undefined
  const statusCode = failure?.response?.status ?? failure?.code
  switch (statusCode) {
    case 400: return T('BackupErrorPassword')
    case 403: return T('BackupErrorRecentLogin')
    case 404: return T('BackupErrorDisabled')
    case 409: return T('BackupErrorInProgress')
    case 429: return T('BackupErrorRateLimited')
    case 500: return T('BackupErrorServer')
    case 503: return T('BackupErrorUnavailable')
    case 'NOT_ARCHIVE': return T('BackupErrorNotArchive')
    case 'INCOMPLETE_ARCHIVE': return T('BackupErrorIncompleteArchive')
    case 'MISSING_MANIFEST': return T('BackupErrorMissingManifest')
    default: return T('BackupErrorFailed')
  }
}

const resetProtection = (): void => {
  protect.value = false
  passwordForm.password = ''
  passwordForm.confirmPassword = ''
  showPassword.value = false
  formRef.value?.clearValidate()
}

const onPasswordInput = (): void => {
  if (passwordForm.confirmPassword) formRef.value?.validateField('confirmPassword').catch(() => {})
}

const confirmExport = async (encrypted: boolean): Promise<boolean> => {
  try {
    await ElMessageBox.confirm(
      T(encrypted ? 'BackupConfirmEncrypted' : 'BackupConfirmPlain'),
      T('BackupConfirmTitle'),
      { confirmButtonText: T('Download'), cancelButtonText: T('Cancel'), type: 'warning' },
    )
    return true
  } catch {
    return false
  }
}

const runExport = async (encrypted: boolean): Promise<void> => {
  exporting.value = true
  status.tone = 'info'
  status.text = T('BackupExporting')
  try {
    const res = encrypted
      ? await backupDownloadEncrypted({ password: passwordForm.password })
      : await backupDownload()
    const headerEncrypted = res.headers?.get('x-deskforge-backup-encrypted')
    const encryptedArchive = headerEncrypted === 'true' || (headerEncrypted !== 'false' && encrypted)
    const filename = backupFilename(res.headers?.get('content-disposition'), encryptedArchive)
    // A truncated stream can arrive as a completed 200, so check the body
    // before saving it: the ZIP must be complete and list its manifest.
    const archiveError = await backupArchiveError(res, encryptedArchive)
    if (archiveError) throw Object.assign(new Error(archiveError), { code: archiveError })
    downBlob(res.data, filename)
    status.tone = 'success'
    status.text = T(encryptedArchive ? 'BackupDownloadedEncrypted' : 'BackupDownloaded', { filename })
    resetProtection()
  } catch (e) {
    // Bounded diagnostic: never log the archive, the password or the raw error.
    console.error('Backup export failed:', errorMessage(e))
    status.tone = 'error'
    status.text = backupErrorText(e)
  } finally {
    exporting.value = false
  }
}

const requestExport = async (): Promise<void> => {
  if (exporting.value || submitting.value || backupState.value !== 'enabled') return
  submitting.value = true
  // A new attempt owns the status: an earlier success must not stay visible
  // when this attempt fails validation or is cancelled.
  status.tone = 'info'
  status.text = ''
  try {
    if (protect.value && formRef.value) {
      const valid = await formRef.value.validate().catch(() => false)
      if (!valid) return
    }
    const encrypted = protect.value
    if (!(await confirmExport(encrypted))) return
    await runExport(encrypted)
  } finally {
    submitting.value = false
  }
}

watch(protect, enabled => {
  if (enabled) return
  passwordForm.password = ''
  passwordForm.confirmPassword = ''
  showPassword.value = false
  formRef.value?.clearValidate()
})

onMounted(loadConfig)
</script>

<style scoped lang="scss">
.backup-page {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.backup-alert {
  margin: 0;
}

.backup-export {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.backup-group {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.backup-group__title {
  color: var(--color-text);
  font-size: var(--font-size-body);
  font-weight: 700;
}

.backup-contents {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  max-width: var(--measure-form);
  margin: 0;
  padding-left: var(--space-4);
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.backup-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  width: 100%;
  max-width: var(--measure-form);
  min-width: 0;
}

.backup-hint {
  margin: 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.backup-actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.backup-secret-toggle {
  display: inline-flex;
  align-items: center;
  min-height: 24px;
  padding: 0 8px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: inherit;
  cursor: pointer;
  font: inherit;
}

.backup-secret-toggle:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

// Always mounted so feedback never shifts the sections below it.
.backup-status {
  min-height: 2.5em;
  margin: 0;
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.backup-status[data-tone='success'] {
  color: var(--semantic-success-ink);
}

.backup-status[data-tone='error'] {
  color: var(--semantic-danger-ink);
}

.backup-status[data-tone='info'] {
  color: var(--color-muted);
}

.backup-restore {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  min-width: 0;
}

.backup-restore-steps {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  max-width: var(--measure-form);
  margin: 0;
  padding-left: var(--space-4);
}

.backup-restore-step__title {
  color: var(--color-text);
  font-weight: 600;
}

.backup-restore-steps p {
  margin: var(--space-1) 0 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.backup-docs {
  margin: 0;
  font-size: var(--font-size-secondary);
}
</style>
