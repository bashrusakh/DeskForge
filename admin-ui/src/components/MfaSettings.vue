<template>
  <page-section :title="T('MFATitle')" :subtitle="T('MFADescription')">
    <div v-if="status" class="mfa-settings">
      <el-tag :type="status.enabled ? 'success' : 'info'">{{ T(status.enabled ? 'MFAEnabled' : 'MFADisabled') }}</el-tag>
      <el-button v-if="!status.enabled" :disabled="!status.configured" :loading="busy" @click="setup">{{ T('MFAEnable') }}</el-button>
      <template v-else>
        <el-button :disabled="busy" @click="regenerateDialog = true">{{ T('MFARegenerate') }}</el-button>
        <el-button v-if="!status.required" type="danger" :disabled="busy" @click="disableDialog = true">{{ T('MFADisable') }}</el-button>
      </template>
      <el-alert v-if="status.required" :title="T(requiredAlertKey)" type="info" :closable="false" />
      <el-alert v-if="!status.configured" :title="T('MFAKeyRequired')" type="warning" :closable="false" />
    </div>
    <el-dialog v-model="enrollDialog" :title="T('MFAEnable')" width="min(480px, 95vw)" @closed="clearEnrollment">
      <div v-if="enrollment" class="mfa-enrollment">
        <p>{{ T('MFAScan') }}</p>
        <img :src="enrollment.qr" alt="TOTP QR" width="200" height="200" />
        <el-input :model-value="enrollment.secret" readonly />
        <el-input v-model="code" :placeholder="T('MFACode')" autocomplete="one-time-code" maxlength="6" />
        <el-button type="primary" :loading="busy" :disabled="code.length !== 6" @click="enable">{{ T('Confirm') }}</el-button>
      </div>
    </el-dialog>
    <el-dialog v-model="disableDialog" :title="T('MFADisable')" width="min(480px, 95vw)" @closed="code = ''">
      <p>{{ T('MFASessionNotice') }}</p>
      <template #footer>
        <el-button type="danger" :loading="busy" @click="disable">{{ T('Confirm') }}</el-button>
      </template>
    </el-dialog>
    <el-dialog v-model="regenerateDialog" :title="T('MFARegenerate')" width="min(480px, 95vw)">
      <p>{{ T('MFARegenerateNotice') }}</p>
      <template #footer>
        <el-button type="primary" :loading="busy" @click="regenerate">{{ T('Confirm') }}</el-button>
      </template>
    </el-dialog>
    <el-dialog v-model="recoveryDialog" :title="T('MFARecovery')" width="min(540px, 95vw)"
               :show-close="false" :close-on-click-modal="false" :close-on-press-escape="false">
      <p>{{ T('MFARecoveryNotice') }}</p>
      <el-input type="textarea" :rows="10" :model-value="recovery.join('\n')" readonly />
      <template #footer>
        <el-button type="primary" @click="signOut">{{ T('MFASaved') }}</el-button>
      </template>
    </el-dialog>
  </page-section>
</template>

<script setup lang="ts">
import { computed, ref, onMounted, onBeforeUnmount } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { T } from '@/utils/i18n'
import { useUserStore } from '@/store/user'
import { mfaPolicySubject } from '@/utils/mfaPolicy.ts'
import { userMfaStatus, userMfaSetup, userMfaEnable, userMfaRecovery, userMfaDisable } from '@/api/client'
import { removeToken, removeCode } from '@/utils/auth'
import PageSection from '@/components/ui/PageSection.vue'
import type { Schema } from '@/types/api'

type MfaStatus = Schema<'admin.MFAStatusPayload'>
type MfaEnrollment = Schema<'service.MFAEnrollment'>

const userStore = useUserStore()
const requiredAlertKey = computed(() =>
  mfaPolicySubject(userStore) === 'org_admin' ? 'MFAOrgAdminRequired' : 'MFAAdminRequired')
const status = ref<MfaStatus | null>(null)
const enrollment = ref<MfaEnrollment | null>(null)
const recovery = ref<string[]>([])
const code = ref('')
const busy = ref(false)
const enrollDialog = ref(false)
const disableDialog = ref(false)
const recoveryDialog = ref(false)
const regenerateDialog = ref(false)
let leaving = false
const blocksNavigation = () => !leaving && (busy.value || recovery.value.length > 0)
onBeforeRouteLeave(() => !blocksNavigation())
const beforeUnload = (event: BeforeUnloadEvent) => {
  if (!blocksNavigation()) return
  event.preventDefault()
  event.returnValue = ''
}
onMounted(() => window.addEventListener('beforeunload', beforeUnload))
onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload))

onMounted(async () => {
  const res = await userMfaStatus().catch(() => null)
  status.value = res?.data ?? null
})

const clearEnrollment = () => {
  enrollment.value = null
  code.value = ''
}
const setup = async () => {
  if (busy.value) return
  busy.value = true
  try {
    enrollment.value = (await userMfaSetup()).data ?? null
    code.value = ''
    enrollDialog.value = true
  } catch (_) {
    clearEnrollment()
  } finally {
    busy.value = false
  }
}
const enable = async () => {
  if (busy.value || !enrollment.value) return
  busy.value = true
  try {
    recovery.value = (await userMfaEnable({ proof: enrollment.value.proof, code: code.value })).data!.recovery_codes!
    enrollDialog.value = false
    clearEnrollment()
    recoveryDialog.value = true
  } catch (_) {
    code.value = ''
  } finally {
    busy.value = false
  }
}
const regenerate = async () => {
  if (busy.value) return
  busy.value = true
  try {
    recovery.value = (await userMfaRecovery()).data!.recovery_codes!
    regenerateDialog.value = false
    recoveryDialog.value = true
  } catch (_) {
    // The admin client displays the server error.
  } finally {
    busy.value = false
  }
}
const signOut = () => {
  leaving = true
  recovery.value = []
  removeToken()
  removeCode()
  localStorage.removeItem('user_info')
  window.location.reload()
}
const disable = async () => {
  if (busy.value) return
  busy.value = true
  try {
    await userMfaDisable()
    signOut()
  } catch (_) {
    code.value = ''
  } finally {
    busy.value = false
  }
}
</script>

<style scoped>
.mfa-settings { display: flex; flex-wrap: wrap; gap: 12px; align-items: center; }
.mfa-enrollment { display: flex; flex-direction: column; align-items: center; gap: 12px; }
</style>
