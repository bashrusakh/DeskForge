<template>
  <div v-if="selected.length" class="actions-toolbar">
    <div class="actions-toolbar__buttons">
      <slot :selected="selected" :disabled="!selected.length"></slot>
    </div>
    <span class="actions-toolbar__count" aria-live="polite">
      <el-icon><Check /></el-icon>
      <strong>{{ selected.length }}</strong>
      <span class="actions-toolbar__count-label">{{ T('Selected') }}</span>
    </span>
  </div>
</template>

<script setup>
  import { Check } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'

  defineProps({
    selected: {
      type: Array,
      default: () => [],
    },
  })
</script>

<style scoped lang="scss">
.actions-toolbar {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  flex-wrap: wrap;
  gap: 12px;
  padding: 0;
  margin-bottom: 12px;
  border: 0;
  border-radius: 0;
  background: transparent;
}

.actions-toolbar__count {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--color-muted);
  font-size: 13px;
}

.actions-toolbar__count strong {
  color: var(--color-text);
  font-weight: 600;
}

.actions-toolbar__count-label {
  margin-left: 2px;
}

.actions-toolbar__buttons {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  min-width: 0;
  max-width: 100%;
  gap: 8px;
}

.actions-toolbar__buttons :deep(.el-button + .el-button) {
  margin-left: 0;
}
</style>
