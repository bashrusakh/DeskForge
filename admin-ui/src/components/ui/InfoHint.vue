<template>
  <el-tooltip
      ref="tooltip"
      v-model:visible="visible"
      placement="top"
      :trigger="['hover', 'focus']"
      :trigger-keys="[]"
      :show-after="250"
      :hide-after="150"
      :enterable="true"
      popper-class="info-hint-popper"
      @before-show="listen"
      @before-hide="unlisten"
  >
    <template #content>
      <div ref="content" class="info-hint__content"><slot /></div>
    </template>
    <button type="button" class="info-hint__trigger" :aria-label="label"
            v-click-outside:[content]="dismiss" @click="open">
      <el-icon aria-hidden="true"><InfoFilled /></el-icon>
    </button>
  </el-tooltip>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { InfoFilled } from '@element-plus/icons-vue'
import { ClickOutside as vClickOutside } from 'element-plus'

defineProps<{ label: string }>()
const tooltip = ref<{ onOpen: (event: Event) => void, onClose: () => void } | null>(null)
const content = ref<HTMLElement | null>(null)
const visible = ref(false)

const open = (event: Event) => tooltip.value?.onOpen(event)
const dismiss = () => {
  if (visible.value) tooltip.value?.onClose()
}
// Escape must also work for pointer-triggered help when focus is elsewhere.
// Observe it only while visible, without capturing or consuming other controls' events.
const onEscape = (event: KeyboardEvent) => {
  if (event.key === 'Escape') dismiss()
}
const listen = () => document.addEventListener('keydown', onEscape)
const unlisten = () => document.removeEventListener('keydown', onEscape)
onBeforeUnmount(unlisten)
</script>

<style scoped>
.info-hint__trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  width: var(--control-size-small);
  min-height: var(--control-size-small);
  padding: 0;
  border: 0;
  border-radius: var(--control-radius);
  background: transparent;
  color: var(--color-muted);
  cursor: pointer;
}
.info-hint__trigger:hover, .info-hint__trigger:focus-visible { color: var(--color-primary); }
.info-hint__trigger :deep(.el-icon) { font-size: var(--control-icon-size); }
.info-hint__content { display: grid; gap: var(--space-1); max-width: min(320px, calc(100vw - 48px)); overflow-wrap: anywhere; }
</style>
