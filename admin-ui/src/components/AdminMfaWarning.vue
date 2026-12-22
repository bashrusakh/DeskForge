<template>
  <div v-if="adminId && loadError" class="mfa-warning" role="status">
    {{ T('MFAStatusUnavailable') }}
    <el-button text @click="retry++">{{ T('Refresh') }}</el-button>
  </div>
  <el-alert v-else-if="showWarning" class="mfa-warning" type="warning"
            :title="T('MFASecurityWarning')" :closable="false" show-icon>
    <p v-if="status.required === false">{{ T('MFAAdminPolicyOff') }}</p>
    <p v-if="status.enabled === false">
      {{ T('MFAAccountNotEnabled') }}
      <router-link :to="{ name: 'MyInfo' }">{{ T('AccountInfo') }}</router-link>
    </p>
    <p v-if="status.configured === false">{{ T('MFAKeyRequired') }}</p>
  </el-alert>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import { useUserStore } from '@/store/user'
import { T } from '@/utils/i18n'
import { isAdminRole } from '@/utils/roles.mjs'
import request from '@/utils/request'

const user = useUserStore()
// The mandatory-MFA policy is scoped to the administrator role.
const adminId = computed(() => isAdminRole(user.role) ? user.id : 0)
const status = ref(null)
const loadError = ref(false)
const retry = ref(0)
const showWarning = computed(() => !!adminId.value && !!status.value &&
  (!status.value.required || !status.value.enabled || !status.value.configured))

watch([adminId, retry], async ([id], _, onCleanup) => {
  let active = true
  onCleanup(() => { active = false })
  status.value = null
  loadError.value = false
  if (!id) return
  try {
    const res = await request({ url: '/user/2fa', method: 'get', skipErrorMessage: true, skipAuthRedirect: true })
    if (!active) return
    const data = res?.data
    if (!data || !['enabled', 'required', 'configured'].every(key => typeof data[key] === 'boolean')) {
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
