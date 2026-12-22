<script setup lang="ts">
// Contextual help for a settings label. Element Plus positions the tooltip,
// but every trigger is handled here so hover, focus, tap and Escape behave the
// same on mouse, keyboard and touch. The hint text also stays in the
// accessibility tree through aria-describedby while the tooltip is closed.
import { onBeforeUnmount, ref, useId, watch } from 'vue'
import { InfoFilled } from '@element-plus/icons-vue'
import { useI18n } from '../i18n'

defineProps<{ label: string; text: string }>()

const { t } = useI18n()
const hintId = useId()
const root = ref<HTMLElement>()
const open = ref(false)
let pinned = false
let closeTimer: ReturnType<typeof setTimeout> | undefined

function cancelClose(): void {
  if (closeTimer === undefined) return
  clearTimeout(closeTimer)
  closeTimer = undefined
}

function show(): void {
  cancelClose()
  open.value = true
}

function hide(): void {
  cancelClose()
  pinned = false
  open.value = false
}

// A short grace period lets the pointer move from the icon onto the tooltip.
function scheduleHide(): void {
  if (pinned) return
  cancelClose()
  closeTimer = setTimeout(() => {
    open.value = false
  }, 200)
}

function onClick(): void {
  if (pinned && open.value) {
    hide()
    return
  }
  // Touch has no hover: a tap pins the hint until it is dismissed.
  pinned = true
  show()
}

function onPointerDown(event: PointerEvent): void {
  if (root.value?.contains(event.target as Node)) return
  hide()
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key !== 'Escape') return
  // The drawer also closes on Escape; dismiss the hint first.
  event.stopPropagation()
  hide()
}

watch(open, (visible) => {
  if (visible) {
    document.addEventListener('pointerdown', onPointerDown, true)
    document.addEventListener('keydown', onKeydown, true)
  } else {
    document.removeEventListener('pointerdown', onPointerDown, true)
    document.removeEventListener('keydown', onKeydown, true)
  }
})

onBeforeUnmount(() => {
  cancelClose()
  document.removeEventListener('pointerdown', onPointerDown, true)
  document.removeEventListener('keydown', onKeydown, true)
})
</script>

<template>
  <span ref="root" class="settings-hint">
    <el-tooltip :visible="open" :teleported="false" placement="top" :popper-style="{ maxWidth: '260px' }">
      <!-- The trigger cannot be the button itself: Element Plus rewrites
           aria-describedby on a focusable trigger, dropping the hint's
           permanent description. -->
      <span class="settings-hint__anchor">
        <button
          type="button"
          class="settings-hint__trigger"
          :aria-label="t('HintAbout', { topic: label })"
          :aria-describedby="hintId"
          @mouseenter="show"
          @mouseleave="scheduleHide"
          @focus="show"
          @blur="hide"
          @click="onClick"
        >
          <InfoFilled class="settings-hint__icon" aria-hidden="true" />
        </button>
        <span :id="hintId" class="settings-hint__text">{{ text }}</span>
      </span>
      <template #content>
        <span class="settings-hint__content" @mouseenter="show" @mouseleave="scheduleHide">{{ text }}</span>
      </template>
    </el-tooltip>
  </span>
</template>

<style scoped>
.settings-hint__anchor {
  display: inline-flex;
  vertical-align: middle;
}

.settings-hint__trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--color-muted);
  cursor: help;
}

.settings-hint__trigger:hover {
  color: var(--color-text);
}

.settings-hint__trigger:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 1px;
}

.settings-hint__icon {
  width: 16px;
  height: 16px;
}

.settings-hint__content {
  display: inline-block;
  line-height: 1.45;
}

/* Visually hidden, still exposed to assistive tech. */
.settings-hint__text {
  position: absolute;
  width: 1px;
  height: 1px;
  margin: -1px;
  padding: 0;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
}
</style>
