<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useSessionStore } from '../store/session'
import { verifyCode } from '../api/account-login'
import { useI18n } from '../i18n'

// Two-factor dialog ported from the legacy adapter (auth.js askForCode):
// busy inputs are disabled and cleared on submit, retryable failures refocus
// the input, terminal blocked/expired failures disable it and focus Cancel.
const store = useSessionStore()
const { t } = useI18n()
const code = ref('')
const codeInput = ref<any>(null)
const cancelButton = ref<any>(null)

const mfa = computed(() => store.mfa)
const open = computed(() => store.mfa.open)

watch(open, async (value) => {
  if (!value) return
  code.value = ''
  await nextTick()
  codeInput.value?.focus()
})

async function verify(): Promise<void> {
  if (mfa.value.busy || mfa.value.terminal) return
  const value = code.value
  code.value = ''
  store.mfaBusy()
  const result = await verifyCode(value)
  if (result.kind === 'session') {
    store.mfaSucceeded(result.session.user)
    store.leaveGuest()
    store.setConnectTab('account')
  } else if (result.retryable) {
    store.mfaRetryable(result.message)
    await nextTick()
    codeInput.value?.focus()
  } else {
    // mfaTerminal retires the dead challenge in the store as well.
    store.mfaTerminal(result.message)
    await nextTick()
    cancelButton.value?.$el?.focus?.()
  }
}

function cancel(): void {
  if (mfa.value.busy) return
  code.value = ''
  store.closeMfa()
  store.setConnectTab('account')
}

function beforeClose(done: () => void): void {
  if (mfa.value.busy) return
  cancel()
  done()
}
</script>

<template>
  <el-dialog
    :model-value="open"
    :show-close="false"
    :close-on-click-modal="false"
    :before-close="beforeClose"
    :lock-scroll="false"
    align-center
    append-to-body
    width="min(92vw, 26rem)"
    class="mfa"
  >
    <template #header="{ titleId }">
      <h2 :id="titleId" class="mfa__title">{{ t('MfaTitle') }}</h2>
    </template>
    <!-- ElInput does not type the native keyup event, so Enter is handled on
         the body; the input is the only focusable element inside it. -->
    <div class="mfa__body" @keyup.enter="verify">
      <p class="mfa__text">{{ t('MfaDescription') }}</p>
      <el-input
        ref="codeInput"
        v-model="code"
        :disabled="mfa.busy || mfa.terminal"
        maxlength="32"
        autocomplete="one-time-code"
        spellcheck="false"
        :placeholder="t('MfaCodePlaceholder')"
        :aria-label="t('VerificationCode')"
        v-bind="{ autocapitalize: 'off' } as any"
      />
      <p v-if="mfa.error" class="mfa__error" role="alert">{{ mfa.error }}</p>
    </div>
    <template #footer>
      <div class="mfa__actions">
        <el-button ref="cancelButton" :disabled="mfa.busy" @click="cancel">
          {{ t('Cancel') }}
        </el-button>
        <el-button type="primary" :disabled="mfa.busy || mfa.terminal" @click="verify">
          {{ t('Verify') }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.mfa__title {
  margin: 0;
  font-size: 17px;
}

.mfa__text {
  margin: 0 0 12px;
  color: var(--color-text);
}

.mfa__error {
  margin: 12px 0 0;
  color: var(--el-color-danger, #f56c6c);
}

.mfa__actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
</style>
