<template>
  <div v-if="selected.length" class="actions-toolbar">
    <div class="actions-toolbar__buttons">
      <slot :selected="selected" :disabled="busy || !selected.length"></slot>
    </div>
    <span class="actions-toolbar__count">
      <el-icon><Check /></el-icon>
      <strong>{{ selected.length }}</strong>
      <span class="actions-toolbar__count-label">{{ T('Selected') }}</span>
    </span>
  </div>
  <span class="actions-toolbar__live" role="status" aria-live="polite" aria-atomic="true">{{ liveMessage }}</span>
</template>

<script setup>
  import { computed } from 'vue'
  import { Check } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'

  const props = defineProps({
    busy: { type: Boolean, default: false },
    selected: {
      type: Array,
      default: () => [],
    },
  })

  const liveMessage = computed(() =>
    props.selected.length
      ? `${props.selected.length} ${T('Selected')}`
      : T('NoRowsSelected')
  )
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

.actions-toolbar__live {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
}
</style>
