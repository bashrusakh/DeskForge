<template>
  <section class="page-header">
    <div class="page-header__copy">
      <div v-if="eyebrow" class="page-header__eyebrow">
        {{ eyebrow }}
      </div>
      <h1>{{ title }}</h1>
      <p v-if="subtitle" :title="subtitle">{{ subtitle }}</p>
    </div>
    <div v-if="$slots.actions" class="page-header__actions">
      <slot name="actions"></slot>
    </div>
  </section>
</template>

<script setup>
  defineProps({
    title: {
      type: String,
      required: true,
    },
    subtitle: {
      type: String,
      default: '',
    },
    eyebrow: {
      type: String,
      default: '',
    },
    // Legacy callers used this as decoration, not a measured status.
    pulse: {
      type: String,
      default: '',
    },
  })
</script>

<style scoped lang="scss">
.page-header {
  display: flex;
  align-items: flex-start;
  flex-direction: column;
  gap: 12px;
  margin-bottom: 18px;
}

.page-header__copy {
  width: 100%;
  min-width: 0;
  max-width: 100%;
}

.page-header__eyebrow {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 8px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
  line-height: var(--line-height-secondary);
  letter-spacing: 0.01em;
}

h1 {
  margin: 0;
  color: var(--color-text);
  font-size: var(--font-size-h1);
  font-weight: 700;
  line-height: var(--line-height-h1);
  letter-spacing: -0.02em;
}

p {
  max-width: 100%;
  margin: 10px 0 0;
  overflow: hidden;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  text-overflow: ellipsis;
  white-space: nowrap;
}

.page-header__actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  min-width: 0;
  max-width: 100%;
  gap: 10px;
}

.page-header__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

@media (max-width: 720px) {
  p {
    white-space: normal;
    overflow: visible;
    text-overflow: clip;
  }
}
</style>
