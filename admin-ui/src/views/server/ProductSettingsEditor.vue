<template>
  <div class="product-settings" :aria-busy="loading">
    <el-alert v-if="error" :title="T(error)" type="error" :closable="false" show-icon />
    <el-alert v-if="notice" :title="T(notice)" :type="notice === 'ProductApplied' ? 'success' : 'info'" :closable="false" show-icon />
    <el-alert v-if="reauth" :title="T('ProductReauth')" type="warning" :closable="false" show-icon>
      <el-button size="small" :disabled="busy" @click="signInAgain">{{ T('ProductSignInAgain') }}</el-button>
    </el-alert>
    <div v-if="loading && !snapshot" role="status">{{ T('DashboardLoading') }}</div>
    <template v-if="snapshot">
      <page-section :title="T('ProductChanges')" :subtitle="T('ProductChangesHelp')">
        <div class="product-actions">
          <span>{{ T(pending ? 'ProductPending' : 'ProductNoPending') }}</span>
          <el-button v-if="dirty" :disabled="busy" @click="discardDrafts">{{ T('ProductDiscardDrafts') }}</el-button>
          <el-button type="primary" :disabled="busy || dirty || !pending || !snapshot.restart_available"
                     :loading="applying" @click="apply">{{ T('ProductApply') }}</el-button>
        </div>
        <p v-if="!snapshot.restart_available && pending" class="setting-hint">{{ T('ProductExternalRestart') }}</p>
        <p v-if="dirty" class="setting-hint">{{ T('ProductUnsaved') }}</p>
      </page-section>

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
          <el-button :loading="checkingTLS" :disabled="busy || checkingTLS" @click="checkTLS">{{ T('ProductCheckTLS') }}</el-button>
          <span v-if="tlsError" role="status">{{ T('ProductCheckFailed') }}</span>
        </div>
        <div v-if="diagnostics" class="diagnostic-grid" role="status">
          <div><span class="setting-hint">{{ T('ProductDNSStatus') }}</span>
            <strong>{{ T(diagnostics.dns_status === 'resolved' ? 'ProductDNSResolved' : 'ProductDNSUnavailable') }}</strong>
            <span v-for="address in diagnostics.dns_addresses" :key="address">{{ address }}</span></div>
          <div><span class="setting-hint">{{ T('ProductCertificateStatus') }}</span>
            <strong>{{ T(diagnostics.tls_status === 'verified' ? 'ProductCertificateVerified' : 'ProductCertificateUnavailable') }}</strong>
            <span v-if="diagnostics.tls_not_after">{{ T('ProductCertificateExpiry', { value: new Date(diagnostics.tls_not_after).toLocaleString() }) }}</span></div>
        </div>
        <div v-if="activeGateway && activeWebClient" class="product-actions">
          <el-button :loading="probing" :disabled="busy || probing" @click="probeGateway">{{ T('ProductCheckGateway') }}</el-button>
          <span v-if="probe" role="status">{{ T(probe) }}</span>
        </div>
      </page-section>

      <page-section v-for="group in settingGroups" :key="group.title" :title="T(group.title)" :subtitle="T(group.help)">
        <div v-for="field in group.fields.filter(item => visibleField(item, rows[item.name], drafts))"
             :key="field.name" class="setting-row">
          <div class="setting-copy">
            <label :for="'product-' + field.name" class="setting-label">{{ T(field.label) }}</label>
            <span class="setting-hint">{{ T(field.help) }}</span>
            <span class="setting-hint">{{ T(sourceLabels[rows[field.name].desired_source] || 'ProductSourceDefault') }}</span>
            <el-tag v-if="rows[field.name].pending" type="warning" size="small">{{ T('ProductPendingField') }}</el-tag>
            <span v-if="rows[field.name].pending && !rows[field.name].redacted" class="setting-hint">
              {{ T('ProductCurrentValue', { value: activeDisplay(field, rows[field.name].value) }) }}
            </span>
          </div>
          <div class="setting-control">
            <span v-if="rows[field.name].redacted" class="setting-hint">{{ T('ProductRedacted') }}</span>
            <el-switch v-else-if="field.type === 'switch' || field.type === 'flag'" :id="'product-' + field.name"
                       v-model="drafts[field.name]" :active-value="field.type === 'flag' ? 1 : true"
                       :inactive-value="field.type === 'flag' ? 0 : false" :aria-label="T(field.label)"
                       :disabled="busy || rows[field.name].locked" />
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
            <div v-if="!rows[field.name].locked" class="setting-buttons">
              <el-button size="small" :disabled="busy || !isDirty(field, rows[field.name], drafts) || !validDraft(field, drafts[field.name])"
                         @click="save(field)">{{ T('Save') }}</el-button>
              <el-button v-if="field.type === 'secret' && rows[field.name].desired" size="small" text :disabled="busy"
                         @click="mutate(field, false, true)">{{ T('ProductSecretClear') }}</el-button>
              <el-button v-if="rows[field.name].saved" size="small" text :disabled="busy" @click="reset(field)">{{ T('Reset') }}</el-button>
            </div>
          </div>
        </div>
      </page-section>
    </template>
  </div>
</template>

<script setup>
import { computed, onMounted, onBeforeUnmount, reactive, ref } from 'vue'
import { ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { useUserStore } from '@/store/user'
import { useAppStore } from '@/store/app'
import { productSettings, saveProductSetting, resetProductSetting, applyProductSettings, connectionDiagnostics } from '@/api/config'
import PageSection from '@/components/ui/PageSection.vue'
import { settingGroups, settingFields, sourceLabels, draftValue, requestValue, isDirty, validDraft, visibleField } from './productSettings.mjs'

const snapshot = ref(null)
const drafts = reactive({})
const rows = computed(() => Object.fromEntries((snapshot.value?.settings || []).map(row => [row.name, row])))
const dirty = computed(() => settingFields.some(field => isDirty(field, rows.value[field.name], drafts)))
const pending = computed(() => (snapshot.value?.settings || []).some(row => row.pending))
const activeGateway = computed(() => rows.value['rustdesk.ws-proxy']?.value === true)
const activeWebClient = computed(() => rows.value['app.web-client']?.value === 1)
const browserProtocol = window.location.protocol === 'https:' ? 'HTTPS' : 'HTTP'
const loading = ref(false)
const busy = ref(false)
const applying = ref(false)
const error = ref('')
const notice = ref('')
const reauth = ref(false)
const probing = ref(false)
const probe = ref('')
const diagnostics = ref(null)
const checkingTLS = ref(false)
const tlsError = ref(false)
let alive = true
onBeforeUnmount(() => { alive = false })

function install (data, preserve = false, changed = '') {
  if (!Array.isArray(data?.settings) || typeof data.generation !== 'string') throw new Error('Invalid settings response')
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
}

function activeDisplay (field, value) {
  if (field.type === 'secret') return T(value ? 'ProductSecretConfigured' : 'ProductSecretNotConfigured')
  if (field.type === 'gateway') return T(value ? 'ProductGateway' : 'ProductDirect')
  if (field.type === 'switch' || field.type === 'flag') return T(value ? 'ProductEnabled' : 'ProductDisabled')
  if (field.type === 'duration') return draftValue(field, { desired: value }) ?? '—'
  return value === '' || value == null ? '—' : value
}

function discardDrafts () {
  if (snapshot.value) install(snapshot.value)
}

function fail (e, fallback) {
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
    try { await ElMessageBox.confirm(T('ProductDiscardConfirm'), T('Confirm'), { type: 'warning' }) } catch (_) { return }
  }
  busy.value = loading.value = true
  error.value = ''
  try {
    const res = await productSettings()
    if (alive) install(res.data)
  } catch (e) {
    if (alive) fail(e, 'FailedToLoad')
  } finally { busy.value = loading.value = false }
}
defineExpose({ refresh })
onMounted(refresh)

async function mutate (field, remove, clear = false) {
  if (busy.value || rows.value[field.name]?.locked) return
  if (!remove && !clear && !validDraft(field, drafts[field.name])) return
  if (clear && field.type !== 'secret') return
  if (remove || clear) {
    try { await ElMessageBox.confirm(T(clear ? 'ProductSecretClearConfirm' : 'ProductResetConfirm'), T('Confirm'), { type: 'warning' }) } catch (_) { return }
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
      install(res.data, true, field.name)
      notice.value = 'ProductSaved'
    }
  } catch (e) {
    if (alive) fail(e, 'ProductSaveFailed')
  } finally { busy.value = false }
}
const save = field => mutate(field, false)
const reset = field => mutate(field, true)

async function signInAgain () {
  if (busy.value) return
  if (dirty.value) {
    try { await ElMessageBox.confirm(T('ProductDiscardConfirm'), T('Confirm'), { type: 'warning' }) } catch (_) { return }
  }
  busy.value = true
  await useUserStore().logout()
  window.location.reload()
}

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
async function apply () {
  if (busy.value || dirty.value || !pending.value || !snapshot.value?.restart_available) return
  try { await ElMessageBox.confirm(T('ProductApplyConfirm'), T('ProductApply'), { type: 'warning' }) } catch (_) { return }
  busy.value = applying.value = true
  reauth.value = false
  error.value = notice.value = ''
  const generation = snapshot.value.generation
  try {
    try {
      await applyProductSettings()
    } catch (e) {
      // A restart can interrupt delivery of the response. Never retry the POST.
      if (e?.response?.data?.code || e?.code === 403 ||
          (e?.response && ![502, 503, 504].includes(e.response.status))) {
        fail(e, 'ProductApplyFailed')
        return
      }
    }
    for (let attempt = 0; alive && attempt < 30; attempt++) {
      await sleep(1000)
      if (!alive) return
      try {
        const res = await productSettings()
        if (res.data?.generation !== generation) {
          install(res.data)
          await useAppStore().getAppConfig()
          if (!alive) return
          notice.value = pending.value ? 'ProductApplyIncomplete' : 'ProductApplied'
          return
        }
      } catch (e) {
        if (e?.response?.status === 403 || e?.code === 403 || e?.response?.status === 401) {
          reauth.value = true
          notice.value = 'ProductApplyUnknown'
          return
        }
      }
    }
    if (alive) notice.value = 'ProductApplyUnknown'
  } finally { busy.value = applying.value = false }
}

async function checkTLS () {
  if (checkingTLS.value || !snapshot.value?.domain) return
  const generation = snapshot.value.generation
  checkingTLS.value = true
  tlsError.value = false
  try {
    const res = await connectionDiagnostics()
    if (alive && snapshot.value?.generation === generation) diagnostics.value = res.data
  } catch (_) {
    if (alive) tlsError.value = true
  } finally { checkingTLS.value = false }
}

function probeSocket (path) {
  return new Promise(resolve => {
    let ws, timer
    let done = false
    const finish = ok => {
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
async function probeGateway () {
  if (probing.value || !activeGateway.value || !activeWebClient.value) return
  probing.value = true
  try {
    const results = await Promise.all(['/ws/id', '/ws/relay'].map(probeSocket))
    if (alive) probe.value = results.every(Boolean) ? 'ProductGatewayReachable' : 'ProductGatewayUnreachable'
  } finally { probing.value = false }
}
</script>

<style scoped>
.product-settings { display: flex; flex-direction: column; gap: 16px; }
.product-actions, .setting-buttons { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.product-actions { justify-content: flex-start; }
.setting-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 16px; align-items: center; padding: 14px 0; border-top: 1px solid var(--color-border); }
.setting-row:first-child { border-top: 0; padding-top: 0; }
.setting-copy, .setting-control, .diagnostic-grid > div { display: flex; flex-direction: column; align-items: flex-start; gap: 6px; min-width: 0; }
.setting-control :deep(.el-input), .setting-control :deep(.el-select) { width: 100%; }
.setting-label { font-weight: 600; color: var(--color-text); }
.setting-hint { color: var(--color-muted); font-size: var(--font-size-secondary); overflow-wrap: anywhere; }
.diagnostic-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: 16px; }
.diagnostic-grid strong { overflow-wrap: anywhere; }
@media (max-width: 720px) { .setting-row { grid-template-columns: 1fr; gap: 8px; } }
</style>
