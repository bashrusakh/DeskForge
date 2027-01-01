<template>
  <div v-if="subjectId && loadError" class="mfa-warning" role="status">
    {{ T('MFAStatusUnavailable') }}
    <el-button text @click="retry++">{{ T('Refresh') }}</el-button>
  </div>
  <el-alert v-else-if="showWarning" class="mfa-warning" type="warning"
            :title="T('MFASecurityWarning')" :closable="false" show-icon>
    <p v-if="status?.required === false">{{ T(policyOffKey) }}</p>
    <p v-if="status?.enabled === false">
      {{ T('MFAAccountNotEnabled') }}
      <router-link :to="{ name: 'MyInfo' }">{{ T('AccountInfo') }}</router-link>
    </p>
    <p v-if="status?.configured === false">{{ T('MFAKeyRequired') }}</p>
  </el-alert>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useUserStore } from '@/store/user'
import { T } from '@/utils/i18n'
import { userMfaStatus } from '@/api/client'
import type { Schema } from '@/types/api'
import { mfaPolicySubject, type MfaPolicySubject } from '@/utils/mfaPolicy.ts'

type MfaStatus = Schema<'admin.MFAStatusPayload'>

const user = useUserStore()
const subject = computed<MfaPolicySubject>(() => mfaPolicySubject(user))
// Global administrators and, while organizations are enabled, organization
// administrators are the accounts eligible for the policy warning.
const subjectId = computed(() => subject.value ? user.id : 0)
const policyOffKey = computed(() => subject.value === 'org_admin' ? 'MFAOrgAdminPolicyOff' : 'MFAAdminPolicyOff')
const status = ref<MfaStatus | null>(null)
const loadError = ref(false)
const retry = ref(0)
const showWarning = computed(() => !!subjectId.value && !!status.value &&
  (!status.value.required || !status.value.enabled || !status.value.configured))

const isMfaStatus = (data: unknown): data is MfaStatus => {
  if (!data || typeof data !== 'object') return false
  const record = data as Record<string, unknown>
  return ['enabled', 'required', 'configured'].every(key => typeof record[key] === 'boolean')
}

watch([subject, subjectId, retry], async ([kind, id], _, onCleanup) => {
  let active = true
  onCleanup(() => { active = false })
  status.value = null
  loadError.value = false
  if (!kind || !id) return
  try {
    const res = await userMfaStatus({ skipErrorMessage: true, skipAuthRedirect: true })
    if (!active) return
    const data = res?.data
    if (!isMfaStatus(data)) {
      throw new Error('Invalid MFA status')
    }
    status.value = data
  } catch (_) {
    if (active) loadError.value = true
  }
}, { immediate: true })
</script>

<style scoped>
.mfa-warning {
  margin-bottom: var(--spacing-page);
}
.mfa-warning p {
  margin: 4px 0;
}
</style>
