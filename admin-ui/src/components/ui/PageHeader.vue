<template>
  <section class="page-header">
    <div class="page-header__copy">
      <div v-if="eyebrow" class="page-header__eyebrow">
        {{ eyebrow }}
      </div>
      <h1>{{ title }}</h1>
      <p v-if="subtitle">{{ subtitle }}</p>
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
  min-width: 0;
  max-width: 100%;
}

.page-header__eyebrow {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 8px;
  color: var(--color-muted);
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.05em;
  text-transform: uppercase;
}

h1 {
  margin: 0;
  color: var(--color-text);
  font-size: clamp(24px, 4vw, 34px);
  font-weight: 700;
  line-height: 1;
  letter-spacing: -0.04em;
}

p {
  max-width: 720px;
  margin: 10px 0 0;
  color: var(--color-muted);
  font-size: 14px;
  line-height: 1.6;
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
</style>
