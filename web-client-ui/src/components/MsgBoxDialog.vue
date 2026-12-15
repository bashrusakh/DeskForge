<script setup lang="ts">
import { computed, watch } from 'vue'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { useI18n } from '../i18n'
import PasswordPrompt from './PasswordPrompt.vue'

const store = useSessionStore()
const { t } = useI18n()
let returnFocus: HTMLElement | null = null

const msg = computed(() => store.msgbox)
const visible = computed(() => !!store.msgbox)
const isPassword = computed(
  () => msg.value?.type === 'input-password' || msg.value?.type === 're-input-password'
)
const isConnecting = computed(() => msg.value?.type === 'connecting')
const isError = computed(() => msg.value?.type === 'error')
const isSuccess = computed(() => msg.value?.type === 'success')

watch(visible, (open) => {
  if (open) {
    returnFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  }
})

function onClosed(): void {
  returnFocus?.focus?.()
  returnFocus = null
}

function retry(): void {
  store.dismissMsgbox()
  remoteSession.reconnect()
}

function ok(): void {
  const wasError = isError.value
  store.dismissMsgbox()
  if (wasError) remoteSession.close()
}

function cancel(): void {
  store.dismissMsgbox()
  remoteSession.close()
}

function submitPassword(password: string, remember: boolean): void {
  store.dismissMsgbox()
  remoteSession.login(password, remember)
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :show-close="false"
    :close-on-click-modal="false"
    :close-on-press-escape="false"
    :lock-scroll="false"
    align-center
    append-to-body
    width="min(92vw, 26rem)"
    class="msgbox"
    @closed="onClosed"
  >
    <template #header="{ titleId }">
      <h2 :id="titleId" class="msgbox__title">{{ msg?.title || t('AppName') }}</h2>
    </template>
    <div class="msgbox__body">
      <PasswordPrompt
        v-if="isPassword"
        :key="msg?.id"
        :text="msg?.text || ''"
        @submit="submitPassword"
        @cancel="cancel"
      />
      <template v-else>
        <p v-if="msg?.text" class="msgbox__text">{{ msg.text }}</p>
        <div v-if="isConnecting" class="msgbox__spinner" aria-hidden="true"></div>
      </template>
    </div>
    <template #footer>
      <div v-if="!isPassword" class="msgbox__actions">
        <template v-if="isError">
          <el-button v-if="msg?.hasRetry" type="primary" @click="retry">{{ t('Retry') }}</el-button>
          <el-button v-else type="primary" @click="ok">{{ t('Ok') }}</el-button>
        </template>
        <el-button v-else-if="isConnecting" @click="cancel">{{ t('Cancel') }}</el-button>
        <el-button v-else-if="msg && !isSuccess" type="primary" @click="ok">{{ t('Ok') }}</el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.msgbox__title {
  margin: 0;
  font-size: 17px;
}

.msgbox__body {
  min-height: 36px;
}

.msgbox__text {
  margin: 0 0 12px;
  color: var(--color-text);
  overflow-wrap: anywhere;
}

.msgbox__spinner {
  width: 26px;
  height: 26px;
  margin: 8px auto 4px;
  border: 3px solid var(--color-border);
  border-top-color: var(--color-primary);
  border-radius: 50%;
  animation: msgbox-spin 0.8s linear infinite;
}

.msgbox__actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

@keyframes msgbox-spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
