<template>
  <el-dialog
      :model-value="modelValue"
      @update:model-value="$emit('update:modelValue', $event)"
      :title="title"
      :width="width"
      :close-on-click-modal="!loading && closeOnClickModal"
      :close-on-press-escape="!loading && closeOnPressEscape"
      :show-close="!loading && showClose"
      :destroy-on-close="destroyOnClose"
      class="app-dialog"
      :class="{ 'app-dialog--danger': danger }"
      @open="$emit('open')"
      @close="onDialogClose"
      @focusout="onDialogFocusOut"
      @keydown="onDialogKeydown"
  >
    <div ref="bodyRef" class="app-dialog__body" @submit.prevent>
      <slot></slot>
    </div>
    <template v-if="!hideFooter" #footer>
      <div class="app-dialog__footer">
        <slot name="footer">
          <el-button :disabled="loading" @click="$emit('update:modelValue', false)">{{ cancelText || T('Cancel') }}</el-button>
          <el-button
              v-if="showConfirm"
              :type="danger ? 'danger' : 'primary'"
              :loading="loading"
              @click="!loading && $emit('confirm')"
          >
            {{ confirmText || T('Confirm') }}
          </el-button>
        </slot>
      </div>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { T } from '@/utils/i18n'
import { focusElement, focusableWithin, isFocusable } from '@/utils/focus.ts'

const props = withDefaults(defineProps<{
  modelValue: boolean
  title?: string
  width?: string | number
  danger?: boolean
  loading?: boolean
  confirmText?: string
  cancelText?: string
  showConfirm?: boolean
  hideFooter?: boolean
  closeOnClickModal?: boolean
  closeOnPressEscape?: boolean
  showClose?: boolean
  destroyOnClose?: boolean
}>(), {
  title: '',
  width: '600',
  danger: false,
  loading: false,
  showConfirm: true,
  hideFooter: false,
  closeOnClickModal: false,
  closeOnPressEscape: true,
  showClose: true,
  destroyOnClose: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  confirm: []
  open: []
  close: []
}>()

const bodyRef = ref<HTMLElement | null>(null)
const dialogOpen = ref(props.modelValue)
let focusCheck = 0
let alive = true
onBeforeUnmount(() => {
  alive = false
  focusCheck++
})
watch(() => props.modelValue, open => { dialogOpen.value = open }, { flush: 'sync' })
const onDialogClose = () => {
  dialogOpen.value = false
  emit('close')
}

// Element Plus traps focus on .el-dialog, but a focused control that becomes
// disabled or removed drops focus to <body> without a related target.
const dialogContainer = (): Element | null => bodyRef.value?.closest('.el-dialog') || null
const overlayOf = (el?: Element | null): Element | null => el?.closest('.el-overlay') || null
const anotherLayerFocused = (container: Element, active: Element | null): boolean => {
  if (active?.closest('.el-popper') && !container.contains(active)) return true
  const activeOverlay = overlayOf(active)
  return !!activeOverlay && activeOverlay !== overlayOf(container)
}
const firstDialogControl = (container: Element) => {
  const footer = container.querySelector<HTMLElement>('.el-dialog__footer')
  const header = container.querySelector<HTMLElement>('.el-dialog__header')
  return (bodyRef.value && focusableWithin(bodyRef.value)[0]) ||
    (footer && focusableWithin(footer)[0]) ||
    (header && focusableWithin(header)[0]) ||
    null
}
const focusInsideDialog = (container: Element | null, preferControl: boolean) => {
  if (!container || !dialogOpen.value) return
  const active = document.activeElement
  if (anotherLayerFocused(container, active)) return
  if (active && active !== container && container.contains(active) && isFocusable(active)) return
  if (preferControl) {
    const target = firstDialogControl(container)
    if (target) {
      target.focus({ preventScroll: true })
      return
    }
  }
  if (active === container && !preferControl) return
  focusElement(container)
}
const scheduleFocusCheck = (preferControl = false) => {
  const id = ++focusCheck
  Promise.resolve().then(() => {
    if (!alive || id !== focusCheck || !dialogOpen.value) return
    focusInsideDialog(dialogContainer(), preferControl)
  })
}
const onDialogFocusOut = (event: FocusEvent) => {
  if (!dialogOpen.value) return
  const container = dialogContainer()
  if (!container) return
  const next = event.relatedTarget
  if (next instanceof Node && container.contains(next)) return
  scheduleFocusCheck(false)
}
const onDialogKeydown = (event: KeyboardEvent) => {
  if (!dialogOpen.value || event.key !== 'Tab' || event.altKey || event.ctrlKey || event.metaKey) return
  const container = dialogContainer()
  if (!container) return
  // activeElement is focused content; only its DOM identity is compared here.
  const active = document.activeElement as HTMLElement | null
  const activeDialog = active?.closest?.('.el-dialog')
  if (activeDialog && activeDialog !== container) return
  if (anotherLayerFocused(container, active)) return
  if (!active || active === document.body || !container.contains(active)) {
    event.preventDefault()
    focusInsideDialog(container, false)
    return
  }
  const items = focusableWithin(container)
  if (!items.length) {
    event.preventDefault()
    focusElement(container)
    return
  }
  const first = items[0]
  const last = items[items.length - 1]
  if (event.shiftKey) {
    if (active === container || active === first) {
      event.preventDefault()
      // Let the scrollable overlay reveal the control across the wrap boundary.
      last.focus()
    }
  } else if (active === container || active === last) {
    event.preventDefault()
    first.focus()
  }
}
watch(() => props.loading, (loading: boolean) => {
  if (!dialogOpen.value) return
  scheduleFocusCheck(!loading)
}, { flush: 'post' })
watch(dialogOpen, open => {
  if (open) return
  // Element returns focus to the trigger on close. If that trigger is disabled
  // or removed, release the hidden container so parent panels can restore focus.
  const container = dialogContainer()
  const active = document.activeElement
  if (container && active && container.contains(active) && 'blur' in active && typeof active.blur === 'function') active.blur()
}, { flush: 'post' })
</script>

<style lang="scss">
.el-dialog.app-dialog {
  max-width: calc(100% - 2 * var(--spacing-page));
  padding: 0;
  border-radius: var(--radius-lg);
}

.app-dialog .el-dialog__header {
  padding: var(--space-6) calc(var(--control-size-large) + var(--space-6)) var(--space-4) var(--space-6);
  margin-right: 0;
  border-bottom: 1px solid var(--color-border);
}

.app-dialog .el-dialog__title {
  color: var(--color-text);
  font-size: 16px;
  font-weight: 700;
  line-height: var(--line-height-section);
  overflow-wrap: anywhere;
}

.app-dialog .el-dialog__headerbtn {
  top: var(--space-6);
  right: var(--space-6);
}

.app-dialog .el-dialog__headerbtn:focus-visible {
  outline: 2px solid var(--focus-ring-color);
  outline-offset: 2px;
}

.app-dialog .el-dialog__body {
  padding: var(--space-6);
}

.app-dialog .el-dialog__footer {
  padding: 0;
}

.app-dialog__body {
  max-height: 60vh;
  overflow-y: auto;
}

.app-dialog__footer {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-2);
  padding: var(--space-4) var(--space-6);
  border-top: 1px solid var(--color-border);
}

.app-dialog__footer .el-button {
  margin-left: 0;
  max-width: 100%;
  height: auto;
  min-height: var(--control-size-default);
  line-height: 1.3;
  white-space: normal;
  overflow-wrap: anywhere;
}

.app-dialog--danger .el-dialog__title {
  color: var(--color-danger);
}

.app-dialog--danger .el-dialog__header {
  border-bottom-color: color-mix(in srgb, var(--color-danger) 20%, transparent);
}
</style>
