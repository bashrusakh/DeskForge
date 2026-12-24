<template>
  <el-tooltip
      ref="tooltip"
      v-model:visible="visible"
      role="tooltip"
      :placement="placement"
      :trigger="['hover', 'focus']"
      :trigger-keys="[]"
      :show-after="showAfter"
      :hide-after="hideAfter"
      :enterable="true"
      :popper-class="popperClasses"
  >
    <template #content>
      <div ref="content" class="disclosure-tooltip__content">
        <slot name="content">{{ contentText }}</slot>
      </div>
    </template>
    <slot v-if="$slots.trigger" name="trigger" :open="open" :close="close" />
    <button
        v-else
        ref="trigger"
        type="button"
        class="disclosure-tooltip__trigger"
        :class="triggerClass"
        :aria-label="triggerLabel || undefined"
        @click="open"
    >
      <slot>{{ contentText }}</slot>
    </button>
  </el-tooltip>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'

interface TooltipControl {
  onOpen: (event?: Event) => void
  onClose: (event?: Event) => void
}

const props = withDefaults(defineProps<{
  content?: string | number
  label?: string
  placement?: string
  showAfter?: number
  hideAfter?: number
  popperClass?: string
  triggerClass?: string
}>(), {
  content: '',
  label: '',
  placement: 'top',
  showAfter: 0,
  hideAfter: 150,
  popperClass: '',
  triggerClass: '',
})

const tooltip = ref<TooltipControl | null>(null)
const content = ref<HTMLElement | null>(null)
const trigger = ref<HTMLButtonElement | null>(null)
const visible = ref(false)
const contentText = computed(() => props.content === null || props.content === undefined ? '' : String(props.content))
const triggerLabel = computed(() => String(props.label || '').trim())
const popperClasses = computed(() => ['disclosure-tooltip-popper', props.popperClass].filter(Boolean).join(' '))

const open = (event?: Event): void => { tooltip.value?.onOpen(event) }
const close = (event?: Event): void => {
  if (visible.value) tooltip.value?.onClose(event)
}
const onKeydown = (event: KeyboardEvent): void => {
  if (event.key === 'Escape') close(event)
}
const isWithinTrigger = (target: Element): boolean => {
  if (trigger.value?.contains(target)) return true
  const described = target.closest('[aria-describedby]')
  const popperId = content.value?.closest('.el-popper')?.id
  if (!described || !popperId) return false
  return (described.getAttribute('aria-describedby') || '').split(/\s+/).includes(popperId)
}
const onPointerDown = (event: PointerEvent): void => {
  const target = event.target
  if (!(target instanceof Element)) return
  const popper = content.value?.closest('.el-popper')
  if (popper?.contains(target) || content.value?.contains(target) || isWithinTrigger(target)) return
  close(event)
}
const listen = (): void => {
  if (typeof document === 'undefined') return
  document.addEventListener('keydown', onKeydown)
  document.addEventListener('pointerdown', onPointerDown, true)
}
const unlisten = (): void => {
  if (typeof document === 'undefined') return
  document.removeEventListener('keydown', onKeydown)
  document.removeEventListener('pointerdown', onPointerDown, true)
}
watch(visible, isOpen => {
  if (isOpen) listen()
  else unlisten()
})
onBeforeUnmount(unlisten)
</script>

<style scoped>
.disclosure-tooltip__trigger {
  display: block;
  width: 100%;
  min-width: 0;
  max-width: 100%;
  box-sizing: border-box;
  padding: 0;
  border: 0;
  background: transparent;
  color: inherit;
  font: inherit;
  line-height: inherit;
  text-align: inherit;
  cursor: pointer;
}
.disclosure-tooltip__trigger:focus-visible {
  outline: 2px solid var(--focus-ring-color);
  outline-offset: -2px;
}
.disclosure-tooltip__content {
  max-width: min(420px, calc(100vw - 48px));
  overflow-wrap: anywhere;
}
</style>
