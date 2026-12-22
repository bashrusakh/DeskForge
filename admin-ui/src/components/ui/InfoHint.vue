<template>
  <DisclosureTooltip
      placement="top"
      :show-after="250"
      :hide-after="150"
      popper-class="info-hint-popper"
  >
    <template #content>
      <div class="info-hint__content"><slot /></div>
    </template>
    <template #trigger="{ open }">
      <button type="button" class="info-hint__trigger" :aria-label="label" @click="open">
        <el-icon aria-hidden="true"><InfoFilled /></el-icon>
      </button>
    </template>
  </DisclosureTooltip>
</template>

<script setup>
import { InfoFilled } from '@element-plus/icons-vue'
import DisclosureTooltip from './DisclosureTooltip.vue'

defineProps({ label: { type: String, required: true } })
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
