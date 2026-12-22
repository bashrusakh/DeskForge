<script setup lang="ts">
// Inbound chat transcript plus the outbound composer. The transcript is the
// store's session-only chatLog: no persistence, and the core never echoes
// outbound messages back as chat_client_mode.
import { computed, nextTick, ref, watch } from 'vue'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { useI18n } from '../i18n'

const props = defineProps<{ modelValue: boolean; closeOnEscape?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const store = useSessionStore()
const { t } = useI18n()
const draft = ref('')
const logEl = ref<HTMLElement>()

const entries = computed(() => store.chatLog)

function formatTime(at: number): string {
  return new Date(at).toLocaleTimeString(store.lang)
}

const NEAR_BOTTOM_PX = 32

function isNearBottom(el: HTMLElement): boolean {
  return el.scrollHeight - el.scrollTop - el.clientHeight < NEAR_BOTTOM_PX
}

async function scrollToLatest(): Promise<void> {
  await nextTick()
  if (logEl.value) logEl.value.scrollTop = logEl.value.scrollHeight
}

function send(): void {
  const text = draft.value.trim()
  if (!text) return
  remoteSession.sendChat(text)
  // The core never echoes outbound chat, so keep our own copy in the log.
  store.recordOutgoingChat(text)
  draft.value = ''
}

// ElInput does not type the native key event, so the Enter handler sits on the
// compose row. Only the input submits, and Enter that confirms an IME candidate
// must not send: the Send button keeps its own activation path.
function onComposeEnter(e: KeyboardEvent): void {
  if (e.isComposing || e.keyCode === 229) return
  if (e.target instanceof HTMLInputElement) send()
}

watch(
  () => [props.modelValue, entries.value.length] as const,
  ([open], previous) => {
    if (!open) return
    store.markChatRead()
    // Opening the drawer always shows the latest message; while it stays open,
    // follow new entries only when the reader is already near the bottom.
    const wasOpen = previous?.[0] === true
    const el = logEl.value
    if (wasOpen && el && !isNearBottom(el)) return
    void scrollToLatest()
  },
  { immediate: true }
)
</script>

<template>
  <el-drawer
    :model-value="modelValue"
    :title="t('Chat')"
    direction="rtl"
    size="min(92vw, 360px)"
    :close-on-press-escape="closeOnEscape !== false"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="chat">
      <div
        ref="logEl"
        class="chat__log"
        role="log"
        :aria-label="t('ChatMessages')"
        :aria-live="modelValue ? 'polite' : 'off'"
      >
        <p v-if="!entries.length" class="chat__empty">{{ t('NoMessages') }}</p>
        <p
          v-for="(entry, index) in entries"
          :key="index"
          class="chat__entry"
          :class="{ 'chat__entry--out': entry.direction === 'out' }"
        >
          <span class="chat__time">{{ formatTime(entry.at) }}</span>
          <span v-if="entry.direction === 'out'" class="chat__direction">
            {{ t('ChatYou') }}
          </span>
          <span class="chat__text">{{ entry.text }}</span>
        </p>
      </div>
      <div class="chat__compose" @keydown.enter="onComposeEnter">
        <el-input v-model="draft" :placeholder="t('Message')" :aria-label="t('ChatMessage')" />
        <el-button type="primary" :disabled="!draft.trim()" @click="send">
          {{ t('Send') }}
        </el-button>
      </div>
    </div>
  </el-drawer>
</template>

<style scoped>
.chat {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
}

.chat__log {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding-right: 4px;
}

.chat__empty {
  color: var(--color-muted);
}

.chat__entry {
  display: flex;
  gap: 8px;
  margin: 0 0 8px;
  overflow-wrap: anywhere;
}

.chat__time {
  flex: none;
  color: var(--color-muted);
  font-variant-numeric: tabular-nums;
  font-size: 12px;
  padding-top: 2px;
}

.chat__text {
  min-width: 0;
  white-space: pre-wrap;
}

.chat__entry--out .chat__text {
  color: var(--color-muted);
  font-style: italic;
}

.chat__direction {
  flex: none;
  align-self: flex-start;
  padding: 0 6px;
  border-radius: 999px;
  background: var(--color-border);
  color: var(--color-text);
  font-size: 11px;
  line-height: 18px;
}

.chat__compose {
  display: flex;
  gap: 8px;
  padding-top: 12px;
  border-top: 1px solid var(--color-border);
}
</style>
