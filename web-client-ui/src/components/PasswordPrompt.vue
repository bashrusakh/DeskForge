<script setup lang="ts">
import { nextTick, onMounted, ref } from 'vue'
import { getPeers } from '@core/peers-store'
import { useSessionStore } from '../store/session'
import { peerRememberDefault } from '../session/options'
import { useI18n } from '../i18n'

// Full password prompt for the msgbox host: the core emits
// "input-password" on the first request and "re-input-password" after a
// wrong password, with the explanation in the msgbox text.
defineProps<{ text?: string }>()
const emit = defineEmits<{
  submit: [password: string, remember: boolean]
  cancel: []
}>()

const { t } = useI18n()
const store = useSessionStore()
const password = ref('')
// Seed from the stored peer option: submitting with the checkbox silently
// unchecked would otherwise clear a previously remembered password.
const remember = ref(!store.guest && peerRememberDefault(getPeers()[store.remoteId]))
const input = ref<any>(null)

onMounted(async () => {
  await nextTick()
  input.value?.focus()
})

function submit(): void {
  if (!password.value) return
  const value = password.value
  password.value = ''
  emit('submit', value, remember.value)
}

function cancel(): void {
  password.value = ''
  emit('cancel')
}

// ElInput does not type the native keyup event; the wrapper listens instead.
// Buttons inside the prompt activate on Enter keydown, so only the input
// submits on keyup.
function onEnter(e: KeyboardEvent): void {
  if (e.target instanceof HTMLInputElement) submit()
}
</script>

<template>
  <div class="prompt" @keyup.enter="onEnter">
    <p v-if="text" class="prompt__text">{{ text }}</p>
    <el-input
      ref="input"
      v-model="password"
      type="password"
      show-password
      :placeholder="t('Password')"
      :aria-label="t('Password')"
    />
    <!-- ElCheckbox models CheckboxValueType (string | number | boolean) while
         the bridge flag is a boolean; the change value is normalized here. -->
    <el-checkbox
      v-if="!store.guest"
      :model-value="remember"
      class="prompt__remember"
      @change="remember = !!$event"
    >
      {{ t('RememberPassword') }}
    </el-checkbox>
    <div class="prompt__actions">
      <el-button type="primary" :disabled="!password" @click="submit">
        {{ t('Confirm') }}
      </el-button>
      <el-button @click="cancel">{{ t('Cancel') }}</el-button>
    </div>
  </div>
</template>

<style scoped>
.prompt__text {
  margin: 0 0 12px;
  color: var(--color-text);
  overflow-wrap: anywhere;
}

.prompt__remember {
  margin-top: 12px;
}

.prompt__actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 16px;
}
</style>
