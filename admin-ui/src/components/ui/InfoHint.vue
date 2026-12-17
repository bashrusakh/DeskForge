<template>
  <el-tooltip
      ref="tooltip"
      placement="top"
      :trigger="['hover', 'focus']"
      :trigger-keys="[]"
      :show-after="250"
      :hide-after="150"
      :enterable="true"
      popper-class="info-hint-popper"
      @before-show="listen"
      @hide="unlisten"
  >
    <template #content>
      <div class="info-hint__content"><slot /></div>
    </template>
    <button type="button" class="info-hint__trigger" :aria-label="label" @click="tooltip?.onOpen()">
      <el-icon aria-hidden="true"><InfoFilled /></el-icon>
    </button>
  </el-tooltip>
</template>

<script setup>
import { onBeforeUnmount, ref } from 'vue'
import { InfoFilled } from '@element-plus/icons-vue'

defineProps({ label: { type: String, required: true } })
const tooltip = ref(null)
const onEscape = event => {
  if (event.key !== 'Escape') return
  event.stopPropagation()
  tooltip.value?.hide()
  unlisten()
}
const listen = () => document.addEventListener('keydown', onEscape, true)
const unlisten = () => document.removeEventListener('keydown', onEscape, true)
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
