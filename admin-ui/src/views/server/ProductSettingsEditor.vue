<template>
  <div ref="editor" class="product-settings" :aria-busy="loading" @focusout="keepBusyFocus">
    <el-alert v-if="error" :title="T(error)" type="error" :closable="false" show-icon />
    <el-alert v-if="notice" :title="T(notice)" :type="notice === 'ProductApplied' ? 'success' : 'info'" :closable="false" show-icon />
    <el-alert v-if="reauth" :title="T('ProductReauth')" type="warning" :closable="false" show-icon>
      <el-button size="small" :disabled="busy" @click="signInAgain">{{ T('ProductSignInAgain') }}</el-button>
    </el-alert>
    <div v-if="loading && !snapshot" role="status">{{ T('DashboardLoading') }}</div>
    <slot v-if="!snapshot && !loading && attempted" name="public-key" />
    <template v-if="snapshot">
      <section class="product-change-bar">
        <div class="product-change-copy">
          <h2>{{ T('ProductChanges') }}</h2>
          <span role="status">{{ T(pending ? 'ProductPending' : 'ProductNoPending') }}</span>
          <span v-if="!snapshot.restart_available && pending" class="setting-hint">{{ T('ProductExternalRestart') }}</span>
          <span v-if="dirty" class="setting-hint">{{ T('ProductUnsaved') }}</span>
        </div>
        <div class="product-actions">
          <el-button v-if="dirty" :disabled="busy" @click="discardDrafts">{{ T('ProductDiscardDrafts') }}</el-button>
          <el-button type="primary" :disabled="busy || dirty || !pending || !snapshot.restart_available"
                     :loading="applying" @click="apply">{{ T('ProductApply') }}</el-button>
        </div>
      </section>

      <app-tabs v-model="activeGroup" class="product-settings-tabs" :label="T('ServerConfig')">
        <el-tab-pane v-for="group in tabs" :key="group.title" :name="group.title" :label="tabLabel(group)">
          <page-section :subtitle="T(group.help)">
            <template v-for="section in group.sections" :key="section.title">
              <component :is="section.title === 'ProductLDAPMapping' ? 'details' : 'div'"
                         :class="section.title === 'ProductLDAPMapping' ? 'settings-mapping' : 'settings-fields'"
                         :open="section.title === 'ProductLDAPMapping' ? mappingOpen : undefined"
                         @toggle="section.title === 'ProductLDAPMapping' && onMappingToggle($event)">
                <summary v-if="section.title === 'ProductLDAPMapping'">{{ sectionLabel(section) }}</summary>
                <p v-if="section.title === 'ProductLDAPMapping'" class="setting-hint">{{ T(section.help) }}</p>
                <div v-for="field in section.fields.filter(item => visibleField(item, rows[item.name], drafts))"
                     :key="field.name" class="setting-row">
                  <div class="setting-copy">
                    <div class="setting-heading">
                      <label :for="'product-' + field.name" class="setting-label">{{ T(field.label) }}</label>
                      <info-hint :label="T(field.label) + ': ' + T('ProductFieldDetails')">
                        <span v-if="!criticalHelp.has(field.name)">{{ T(helpKey(field)) }}</span>
                        <span>{{ T('ProductDesiredSource', { value: T(sourceLabels[rows[field.name].desired_source || ''] || 'ProductSourceDefault') }) }}</span>
                        <span v-if="rows[field.name].pending">{{ T('ProductActiveSource', { value: T(sourceLabels[rows[field.name].source || ''] || 'ProductSourceDefault') }) }}</span>
                      </info-hint>
                    </div>
                    <span v-if="criticalHelp.has(field.name)" class="setting-hint">{{ T(helpKey(field)) }}</span>
                    <span v-if="rows[field.name].locked" class="setting-hint">{{ T('ProductSourceLocked') }}</span>
                    <span v-else-if="rows[field.name].saved" class="setting-hint">{{ T('ProductSourceOverride') }}</span>
                    <span v-if="isDirty(field, rows[field.name], drafts)" class="setting-hint">{{ T('ProductDraftField') }}</span>
                    <template v-if="rows[field.name].pending && rows[field.name].source !== rows[field.name].desired_source">
                      <span class="setting-hint">{{ T('ProductDesiredSource', { value: T(sourceLabels[rows[field.name].desired_source || ''] || 'ProductSourceDefault') }) }}</span>
                      <span class="setting-hint">{{ T('ProductActiveSource', { value: T(sourceLabels[rows[field.name].source || ''] || 'ProductSourceDefault') }) }}</span>
                    </template>
                    <el-tag v-if="rows[field.name].pending" type="warning" size="small">{{ T('ProductPendingField') }}</el-tag>
                    <span v-if="rows[field.name].pending && isDirty(field, rows[field.name], drafts) && !rows[field.name].redacted" class="setting-hint">
                      {{ T('ProductSavedValue', { value: activeDisplay(field, rows[field.name].desired) }) }}
                    </span>
                    <span v-if="rows[field.name].pending && !rows[field.name].redacted" class="setting-hint">
                      {{ T('ProductCurrentValue', { value: activeDisplay(field, rows[field.name].value) }) }}
                    </span>
                  </div>
                  <div class="setting-control">
                    <div class="setting-value" :class="{ 'setting-value--boolean': field.type === 'switch' || field.type === 'flag' }">
                    <span v-if="rows[field.name].redacted" class="setting-hint">{{ T('ProductRedacted') }}</span>
                    <template v-else-if="field.type === 'switch' || field.type === 'flag'">
                      <span class="setting-hint">{{ activeDisplay(field, drafts[field.name]) }}</span>
                      <el-switch :id="'product-' + field.name"
                                 v-model="drafts[field.name]" :active-value="field.type === 'flag' ? 1 : true"
                                 :inactive-value="field.type === 'flag' ? 0 : false" :aria-label="T(field.label)"
                                 :disabled="busy || rows[field.name].locked" />
                    </template>
                    <el-select v-else-if="field.type === 'gateway'" :id="'product-' + field.name"
                               v-model="drafts[field.name]" :aria-label="T(field.label)" :disabled="busy || rows[field.name].locked">
                      <el-option :label="T('ProductGateway')" :value="true" />
                      <el-option :label="T('ProductDirect')" :value="false" />
                    </el-select>
                    <el-input-number v-else-if="field.type === 'number' || field.type === 'duration'" :id="'product-' + field.name"
                                     v-model="drafts[field.name]" :min="field.min" :max="field.type === 'duration' ? 525600 : 1000000"
                                     :step="1" :aria-label="T(field.label)" :disabled="busy || rows[field.name].locked" />
                    <template v-else-if="field.type === 'secret'">
                      <span class="setting-hint">{{ T(rows[field.name].desired ? 'ProductSecretConfigured' : 'ProductSecretNotConfigured') }}</span>
                      <el-input :id="'product-' + field.name" v-model="drafts[field.name]" type="password"
                                autocomplete="new-password" :placeholder="T('ProductSecretReplacement')" :aria-label="T(field.label)"
                                :disabled="busy || rows[field.name].locked" />
                    </template>
                    <el-input v-else :id="'product-' + field.name" v-model="drafts[field.name]"
                              :aria-label="T(field.label)" :disabled="busy || rows[field.name].locked" />
                    </div>
                    <div v-if="!rows[field.name].locked && (isDirty(field, rows[field.name], drafts) || rows[field.name].saved || (field.type === 'secret' && rows[field.name].desired))" class="setting-buttons">
                      <el-button v-if="isDirty(field, rows[field.name], drafts)" type="primary" :disabled="busy || !validDraft(field, drafts[field.name])"
                                 @click="save(field, $event)">{{ T('Save') }}</el-button>
                      <el-button v-if="field.type === 'secret' && rows[field.name].desired" text :disabled="busy"
                                 @click="clearSecret(field, $event)">{{ T('ProductSecretClear') }}</el-button>
                      <el-button v-if="rows[field.name].saved" text :disabled="busy" @click="reset(field, $event)">{{ T('Reset') }}</el-button>
                    </div>
                  </div>
                </div>

              </component>
            </template>
          </page-section>
          <template v-if="group.title === 'ProductConnection'">
            <slot name="public-key" />
            <page-section :title="T('ProductDiagnostics')" :subtitle="T('ProductDiagnosticsHelp')">
              <div class="diagnostic-grid">
                <div><span class="setting-hint">{{ T('ProductHttpsMode') }}</span>
                  <strong>{{ T(snapshot.domain ? 'ProductStandalone' : 'ProductExternalMode') }}</strong></div>
                <div><span class="setting-hint">{{ T('ProductConfiguredDomain') }}</span>
                  <strong>{{ snapshot.domain || '—' }}</strong></div>
                <div><span class="setting-hint">{{ T('ProductBrowserTransport') }}</span>
                  <strong>{{ browserProtocol }}</strong></div>
                <div><span class="setting-hint">{{ T('ProductWebsocketMode') }}</span>
                  <strong>{{ T(activeGateway ? 'ProductGateway' : 'ProductDirect') }}</strong></div>
              </div>
              <p class="setting-hint">{{ T('ProductDiagnosticsLimit') }}</p>
              <div v-if="snapshot.domain" class="product-actions">
                <el-button icon="ElIconRefresh" :loading="checkingTLS" :disabled="busy || checkingTLS" @click="checkTLS">{{ T('ProductCheckTLS') }}</el-button>
                <span v-if="tlsError" role="status">{{ T('ProductCheckFailed') }}</span>
              </div>
              <div v-if="diagnostics" class="diagnostic-grid" role="status">
                <div><span class="setting-hint">{{ T('ProductDNSStatus') }}</span>
                  <strong>{{ T(diagnostics.dns_status === 'resolved' ? 'ProductDNSResolved' : 'ProductDNSUnavailable') }}</strong>
                  <span v-for="address in diagnostics.dns_addresses" :key="address">{{ address }}</span></div>
                <div><span class="setting-hint">{{ T('ProductCertificateStatus') }}</span>
                  <strong>{{ T(diagnostics.tls_status === 'verified' ? 'ProductCertificateVerified' : 'ProductCertificateUnavailable') }}</strong>
                  <span v-if="diagnostics.tls_not_after" class="setting-hint">
                    <cell-text :text="T('ProductCertificateExpiry', { value: formatTlsExpiry(diagnostics.tls_not_after) })" />
                  </span></div>
              </div>
              <div v-if="activeGateway && activeWebClient" class="product-actions">
                <el-button icon="ElIconRefresh" :loading="probing" :disabled="busy || probing" @click="probeGateway">{{ T('ProductCheckGateway') }}</el-button>
                <span v-if="probe" role="status">{{ T(probe) }}</span>
              </div>
            </page-section>
          </template>
        </el-tab-pane>
      </app-tabs>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { useUserStore } from '@/store/user'
import { useAppStore } from '@/store/app'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { productSettings, saveProductSetting, resetProductSetting, applyProductSettings, connectionDiagnostics } from '@/api/client'
import PageSection from '@/components/ui/PageSection.vue'
import InfoHint from '@/components/ui/InfoHint.vue'
import AppTabs from '@/components/ui/AppTabs.vue'
import CellText from '@/components/ui/CellText.vue'
import { settingTabs, settingFields, sourceLabels, draftValue, requestValue, isDirty, validDraft, visibleField, fieldHelpKey, attentionCount, attentionLabel, type SettingDrafts, type SettingField, type SettingGroup, type SettingRow, type SettingTab } from './productSettings.ts'

import { keepFocusIn, restoreFocusWhenLost, triggeredWithFocus, type FocusElement } from '@/utils/focus.ts'

// API failure shapes the product-settings calls can reject with.
interface ApiFailure {
  code?: number
  message?: string
  response?: { status?: number; data?: { message?: string; code?: number } }
}

interface SettingsSnapshot {
  settings?: SettingRow[]
  generation?: string
  domain?: string
  restart_available?: boolean
}

// The rows carry more than the shared minimum: source provenance is displayed.
interface ProductRow extends SettingRow {
  value?: unknown
  source?: string
  desired_source?: string
  saved?: boolean
}

interface ConnectionDiagnostics {
  dns_status?: string
  dns_addresses?: string[]
  tls_status?: string
  tls_not_after?: string
}

interface PendingFocus {
  candidates: () => (FocusElement | null | undefined)[]
}

// Rejections reach catches as untyped values; read their optional fields only
// after this object check.
const apiFailure = (error: unknown): ApiFailure | undefined =>
  typeof error === 'object' && error !== null ? error : undefined

// Tabs are presentation only: all drafts, pending state and API operations retain one owner.
const tabs = settingTabs
const activeGroup = ref(tabs[0].title)
const criticalHelp = new Set([
  'rustdesk.id-server', 'rustdesk.api-server', 'rustdesk.ws-host', 'gin.trust-proxy', 'app.show-swagger', 'app.register',
  'app.require-admin-mfa', 'app.require-org-admin-mfa', 'app.captcha-threshold', 'app.ban-threshold', 'proxy.host',
  'ldap.enable', 'ldap.url', 'ldap.base-dn', 'ldap.bind-dn', 'ldap.bind-password', 'ldap.user.allow-group',
  'ldap.user.admin-group', 'ldap.user.sync', 'ldap.user.enable-attr-value',
  'rustdesk.public-relay-server',
])
const userStore = useUserStore()
const helpKey = (field: SettingField): string => fieldHelpKey(field, userStore.organizations_enabled)
const display = useDisplayTime()
const formatTlsExpiry = (value: string): string => display.formatDateTime(value, { fallback: '—' })
const snapshot = ref<SettingsSnapshot | null>(null)
const drafts = reactive<SettingDrafts>({})
const rows = computed<Record<string, ProductRow>>(() => Object.fromEntries(
  (snapshot.value?.settings || []).map(row => [row.name, row as ProductRow]),
))
const dirty = computed(() => settingFields.some(field => isDirty(field, rows.value[field.name], drafts)))
const attention = (fields: SettingField[]) => attentionCount(fields, rows.value, drafts)
const withAttention = (title: string, fields: SettingField[]) => attentionLabel(T, title, attention(fields))
const tabLabel = (group: SettingTab) => withAttention(group.title, group.sections.flatMap(section => section.fields))
const sectionLabel = (section: SettingGroup) => withAttention(section.title, section.fields)
const mappingFields = tabs.find(tab => tab.title === 'ProductLDAP')
  ?.sections.find(section => section.title === 'ProductLDAPMapping')?.fields || []
const mappingOpen = ref(false)
const mappingAttention = computed(() => attention(mappingFields))
const onMappingToggle = (event: Event) => { mappingOpen.value = !!(event.target as HTMLDetailsElement)?.open }
const pending = computed(() => (snapshot.value?.settings || []).some(row => row.pending))
const activeGateway = computed(() => rows.value['rustdesk.ws-proxy']?.value === true)
const activeWebClient = computed(() => rows.value['app.web-client']?.value === 1)
const browserProtocol = window.location.protocol === 'https:' ? 'HTTPS' : 'HTTP'
const loading = ref(false)
const attempted = ref(false)
const busy = ref(false)
const applying = ref(false)
const error = ref('')
const notice = ref('')
const reauth = ref(false)
const probing = ref(false)
const probe = ref('')
const diagnostics = ref<ConnectionDiagnostics | null>(null)
const checkingTLS = ref(false)
const tlsError = ref(false)
const editor = ref<HTMLElement | null>(null)
let alive = true
let pendingFocus: PendingFocus | null = null
onBeforeUnmount(() => { alive = false })

const activeTab = () => editor.value?.querySelector('.product-settings-tabs [role="tab"][aria-selected="true"]') || null
const fieldControl = (name: string) => document.getElementById('product-' + name)
const runFocused = async (event: Event, run: () => Promise<unknown>, candidates: (origin: FocusElement) => (FocusElement | null | undefined)[]) => {
  if (!triggeredWithFocus(event)) return run()
  // triggeredWithFocus succeeded, so currentTarget is the element-like origin.
  const origin = event.currentTarget as FocusElement
  const token = { candidates: () => candidates(origin) }
  pendingFocus = token
  try {
    return await run()
  } finally {
    if (pendingFocus === token) pendingFocus = null
  }
}
const keepBusyFocus = () => {
  const token = pendingFocus
  if (!busy.value || !token) return
  nextTick(() => {
    if (alive && busy.value && pendingFocus === token) keepFocusIn(editor.value)
  })
}
watch(busy, (value) => {
  const token = pendingFocus
  if (!token) return
  if (value) {
    nextTick(() => {
      if (alive && busy.value && pendingFocus === token) keepFocusIn(editor.value)
    })
    return
  }
  pendingFocus = null
  nextTick(() => {
    if (alive) restoreFocusWhenLost(editor.value, token.candidates())
  })
}, { flush: 'sync' })

function install (data: SettingsSnapshot, preserve = false, changed = '') {
  if (!Array.isArray(data?.settings) || typeof data.generation !== 'string') throw new Error('Invalid settings response')
  const hadSnapshot = snapshot.value !== null
  const previousAttention = mappingAttention.value
  const previous = rows.value
  const oldDrafts = { ...drafts }
  snapshot.value = data
  for (const field of settingFields) {
    const row = rows.value[field.name]
    if (!row) continue
    drafts[field.name] = preserve && field.name !== changed && !row.locked && isDirty(field, previous[field.name], oldDrafts)
      ? oldDrafts[field.name] : draftValue(field, row)
  }
  probe.value = ''
  diagnostics.value = null
  tlsError.value = false
  // Attention may open the disclosure, but only the user closes or preserves it.
  const nextAttention = mappingAttention.value
  if (!hadSnapshot) mappingOpen.value = nextAttention > 0
  else if (previousAttention === 0 && nextAttention > 0) mappingOpen.value = true
}

function activeDisplay (field: SettingField, value: unknown) {
  if (field.type === 'secret') return T(value ? 'ProductSecretConfigured' : 'ProductSecretNotConfigured')
  if (field.type === 'gateway') return T(value ? 'ProductGateway' : 'ProductDirect')
  if (field.type === 'switch' || field.type === 'flag') return T(value ? 'ProductEnabled' : 'ProductDisabled')
  if (field.type === 'duration') return draftValue(field, { desired: value }) ?? '—'
  return value === '' || value == null ? '—' : value
}

async function discardDrafts (event: Event) {
  const initiatedWithFocus = triggeredWithFocus(event)
  if (snapshot.value) install(snapshot.value)
  if (!initiatedWithFocus) return
  await nextTick()
  if (alive) restoreFocusWhenLost(editor.value, [activeTab()])
}

function fail (caught: unknown, fallback: string) {
  const e = apiFailure(caught)
  const message = e?.response?.data?.message || e?.message
  if (message === 'RecentLoginRequired' || e?.response?.status === 403 || e?.code === 403) {
    reauth.value = true
    return
  }
  error.value = fallback
}

async function refresh () {
  if (busy.value || loading.value) return
  if (dirty.value) {
    try {
      await ElMessageBox.confirm(T('ProductDiscardConfirm'), T('Confirm'), {
        confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning',
      })
    } catch (_) { return }
  }
  busy.value = loading.value = true
  error.value = ''
  try {
    const res = await productSettings()
    if (alive) install(res.data as SettingsSnapshot)
  } catch (e) {
    if (alive) fail(e, 'FailedToLoad')
  } finally { busy.value = loading.value = false; attempted.value = true }
}
defineExpose({ refresh })
onMounted(refresh)

async function mutate (field: SettingField, remove: boolean, clear = false) {
  if (busy.value || rows.value[field.name]?.locked) return
  if (!remove && !clear && !validDraft(field, drafts[field.name])) return
  if (clear && field.type !== 'secret') return
  if (remove || clear) {
    try {
      await ElMessageBox.confirm(T(clear ? 'ProductSecretClearConfirm' : 'ProductResetConfirm'), T('Confirm'), {
        confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning',
      })
    } catch (_) { return }
  }
  busy.value = true
  error.value = notice.value = ''
  reauth.value = false
  try {
    if (remove) await resetProductSetting(field.name)
    else await saveProductSetting(field.name, clear ? '' : requestValue(field, drafts[field.name]))
    if (field.type === 'secret') drafts[field.name] = ''
    const res = await productSettings()
    if (alive) {
      install(res.data as SettingsSnapshot, true, field.name)
      notice.value = 'ProductSaved'
    }
  } catch (e) {
    if (alive) fail(e, 'ProductSaveFailed')
  } finally { busy.value = false }
}
const save = (field: SettingField, event: Event) => {
  const group = activeGroup.value
  return runFocused(event, () => mutate(field, false), () => activeGroup.value === group
    ? [fieldControl(field.name), activeTab()]
    : [activeTab()])
}
const reset = (field: SettingField, event: Event) => runFocused(event, () => mutate(field, true), () => [fieldControl(field.name), activeTab()])
const clearSecret = (field: SettingField, event: Event) => runFocused(event, () => mutate(field, false, true), () => [fieldControl(field.name), activeTab()])

async function signInAgain () {
  if (busy.value) return
  if (dirty.value) {
    try {
      await ElMessageBox.confirm(T('ProductDiscardConfirm'), T('Confirm'), {
        confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning',
      })
    } catch (_) { return }
  }
  busy.value = true
  await userStore.logout()
  window.location.reload()
}

const sleep = (ms: number) => new Promise(resolve => setTimeout(resolve, ms))
async function applyChanges () {
  if (busy.value || dirty.value || !pending.value || !snapshot.value?.restart_available) return
  try {
    await ElMessageBox.confirm(T('ProductApplyConfirm'), T('ProductApply'), {
      confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning',
    })
  } catch (_) { return }
  busy.value = applying.value = true
  reauth.value = false
  error.value = notice.value = ''
  const generation = snapshot.value.generation
  try {
    try {
      await applyProductSettings()
    } catch (e) {
      const failure = apiFailure(e)
      // A restart can interrupt delivery of the response. Never retry the POST.
      if (failure?.response?.data?.code || failure?.code === 403 ||
          (failure?.response && ![502, 503, 504].includes(failure.response.status ?? 0))) {
        fail(failure, 'ProductApplyFailed')
        return
      }
    }
    for (let attempt = 0; alive && attempt < 30; attempt++) {
      await sleep(1000)
      if (!alive) return
      try {
        const res = await productSettings()
        const data = res.data as SettingsSnapshot
        if (data?.generation !== generation) {
          install(data)
          await useAppStore().getAppConfig()
          if (!alive) return
          notice.value = pending.value ? 'ProductApplyIncomplete' : 'ProductApplied'
          return
        }
      } catch (e) {
        const failure = apiFailure(e)
        if (failure?.response?.status === 403 || failure?.code === 403 || failure?.response?.status === 401) {
          reauth.value = true
          notice.value = 'ProductApplyUnknown'
          return
        }
      }
    }
    if (alive) notice.value = 'ProductApplyUnknown'
  } finally { busy.value = applying.value = false }
}
const apply = (event: Event) => runFocused(event, applyChanges, origin => [origin, activeTab()])

async function checkTLS (event: Event) {
  if (checkingTLS.value || !snapshot.value?.domain) return
  const initiatedWithFocus = triggeredWithFocus(event)
  const focused = document.activeElement
  const generation = snapshot.value.generation
  checkingTLS.value = true
  if (initiatedWithFocus) nextTick(() => { if (checkingTLS.value) keepFocusIn(editor.value) })
  tlsError.value = false
  try {
    const res = await connectionDiagnostics()
    if (alive && snapshot.value?.generation === generation) diagnostics.value = res.data as ConnectionDiagnostics
  } catch (_) {
    if (alive) tlsError.value = true
  } finally {
    checkingTLS.value = false
    if (initiatedWithFocus) {
      await nextTick()
      if (alive) restoreFocusWhenLost(editor.value, [focused, activeTab()])
    }
  }
}

function probeSocket (path: string) {
  return new Promise<boolean>(resolve => {
    let ws: WebSocket | undefined
    let timer: ReturnType<typeof setTimeout> | undefined
    let done = false
    const finish = (ok: boolean) => {
      if (done) return
      done = true
      clearTimeout(timer)
      if (ws) { ws.onopen = ws.onerror = ws.onclose = null; try { ws.close() } catch (_) {} }
      resolve(ok)
    }
    try {
      const scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
      ws = new WebSocket(scheme + '//' + window.location.host + path)
      ws.onopen = () => finish(true)
      ws.onerror = ws.onclose = () => finish(false)
      timer = setTimeout(() => finish(false), 5000)
    } catch (_) { finish(false) }
  })
}
async function probeGateway (event: Event) {
  if (probing.value || !activeGateway.value || !activeWebClient.value) return
  const initiatedWithFocus = triggeredWithFocus(event)
  const focused = document.activeElement
  probing.value = true
  if (initiatedWithFocus) nextTick(() => { if (probing.value) keepFocusIn(editor.value) })
  try {
    const results = await Promise.all(['/ws/id', '/ws/relay'].map(probeSocket))
    if (alive) probe.value = results.every(Boolean) ? 'ProductGatewayReachable' : 'ProductGatewayUnreachable'
  } finally {
    probing.value = false
    if (initiatedWithFocus) {
      await nextTick()
      if (alive) restoreFocusWhenLost(editor.value, [focused, activeTab()])
    }
  }
}
</script>

<style scoped>
.product-settings { display: flex; flex-direction: column; gap: var(--space-3); min-width: 0; }
.product-actions, .setting-buttons { display: flex; align-items: center; flex-wrap: wrap; gap: var(--space-2); }
.product-actions { justify-content: flex-start; }
.product-change-bar { max-width: 1120px; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: var(--space-3); border-bottom: 1px solid var(--color-border); padding: var(--space-2) 0 var(--space-4); }
.product-change-copy { display: flex; flex-direction: column; gap: var(--space-1); min-width: 0; color: var(--color-muted); font-size: var(--font-size-secondary); }
.product-change-copy h2 { font-size: var(--font-size-section); line-height: var(--line-height-section); color: var(--color-text); margin: 0; }
.product-settings-tabs { min-width: 0; }
.product-settings-tabs :deep(.el-tab-pane) { display: flex; flex-direction: column; gap: var(--space-3); min-width: 0; }
.setting-row { max-width: 1080px; display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.15fr); gap: var(--space-4); align-items: start; padding: var(--space-3) 0; border-top: 1px solid var(--color-border); }
.setting-row:first-child { border-top: 0; padding-top: 0; }
.setting-copy, .setting-value, .diagnostic-grid > div { display: flex; flex-direction: column; align-items: flex-start; gap: var(--space-1); min-width: 0; }
.setting-control { display: flex; align-items: center; justify-content: flex-end; flex-wrap: wrap; gap: var(--space-2); min-width: 0; }
.setting-value { flex: 1 1 220px; max-width: 480px; }
.setting-value--boolean { flex: 0 1 auto; flex-direction: row; align-items: center; gap: var(--space-2); }
.setting-value :deep(.el-input), .setting-value :deep(.el-select) { width: 100%; }
.setting-buttons { flex: 0 1 auto; min-width: 0; }
.setting-buttons :deep(.el-button + .el-button), .product-actions :deep(.el-button + .el-button) { margin-left: 0; }
.setting-label { font-weight: 600; color: var(--color-text); overflow-wrap: anywhere; }
.setting-hint { color: var(--color-muted); font-size: var(--font-size-secondary); overflow-wrap: anywhere; }
.setting-heading { display: flex; align-items: center; flex-wrap: wrap; gap: var(--space-1); min-width: 0; }
.settings-mapping > summary { cursor: pointer; width: fit-content; max-width: 100%; overflow-wrap: anywhere; }
.settings-mapping { border-top: 1px solid var(--color-border); padding-top: var(--space-3); }
.settings-mapping > summary { font-weight: 600; }
.settings-mapping[open] > summary { margin-bottom: var(--space-3); }
.diagnostic-grid { max-width: 1080px; display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 180px), 1fr)); gap: var(--space-4); }
.diagnostic-grid strong { overflow-wrap: anywhere; }
@media (max-width: 1000px) {
  .setting-row { grid-template-columns: 1fr; gap: var(--space-2); }
  .setting-control { justify-content: flex-start; }
}
</style>
