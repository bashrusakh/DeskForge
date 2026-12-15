<template>
  <el-card class="page-section" shadow="never">
    <div v-if="title || subtitle || $slots.actions" class="page-section__header">
      <div>
        <div v-if="title" class="page-section__title">{{ title }}</div>
        <div v-if="subtitle" class="page-section__subtitle">{{ subtitle }}</div>
      </div>
      <div v-if="$slots.actions" class="page-section__actions">
        <slot name="actions"></slot>
      </div>
    </div>
    <slot></slot>
    <div v-if="$slots.footer" class="page-section__footer">
      <slot name="footer"></slot>
    </div>
  </el-card>
</template>

<script setup>
  defineProps({
    title: {
      type: String,
      default: '',
    },
    subtitle: {
      type: String,
      default: '',
    },
  })
</script>

<style scoped lang="scss">
.page-section {
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-card);
}

.page-section__header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 14px;
}

.page-section__title {
  color: var(--color-text);
  font-size: var(--font-size-section);
  font-weight: 700;
  line-height: var(--line-height-section);
}

.page-section__subtitle {
  margin-top: 4px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.page-section__actions {
  display: flex;
  flex: 0 0 auto;
  gap: 8px;
}

.page-section__footer {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  flex-wrap: wrap;
  gap: 12px;
  margin-top: 16px;
  padding-top: 14px;
  border-top: 1px solid var(--color-border);
}

.page-section__footer :deep(.el-pagination) {
  max-width: 100%;
  flex-wrap: wrap;
  row-gap: 8px;
}

@media (max-width: 720px) {
  .page-section__header {
    flex-direction: column;
  }
}
</style>
