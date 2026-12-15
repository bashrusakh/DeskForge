<template>
  <el-card class="danger-zone" shadow="never">
    <div class="danger-zone__header">
      <div>
        <div class="danger-zone__eyebrow">{{ T('DangerZone') }}</div>
        <div class="danger-zone__title">{{ title || T('DangerousActions') }}</div>
        <div v-if="subtitle" class="danger-zone__subtitle">{{ subtitle }}</div>
      </div>
      <slot name="actions"></slot>
    </div>
    <slot></slot>
  </el-card>
</template>

<script setup>
  import { T } from '@/utils/i18n'

  defineProps({
    title: {
      type: String,
      default: undefined,
    },
    subtitle: {
      type: String,
      default: '',
    },
  })
</script>

<style scoped lang="scss">
.danger-zone {
  border-color: color-mix(in srgb, var(--color-danger) 34%, var(--color-border));
  border-radius: var(--radius-lg);
  background:
    linear-gradient(135deg, color-mix(in srgb, var(--color-danger) 8%, transparent), transparent 46%),
    var(--color-surface);
}

.danger-zone__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 14px;
}

.danger-zone__eyebrow {
  color: var(--color-danger);
  font-size: var(--font-size-secondary);
  font-weight: 600;
  line-height: var(--line-height-secondary);
}

.danger-zone__title {
  margin-top: 6px;
  color: var(--color-text);
  font-size: 18px;
  font-weight: 700;
}

.danger-zone__subtitle {
  max-width: 760px;
  margin-top: 6px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

@media (max-width: 720px) {
  .danger-zone__header {
    flex-direction: column;
  }
}
</style>
