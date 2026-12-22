<template>
  <div class="settings-list">
    <slot></slot>
  </div>
</template>

<script setup lang="ts">
</script>

<style scoped lang="scss">
// One divided list per settings group. The shared form measure bounds the group
// so rows on a wide workspace do not stretch across the whole card (UI-17).
.settings-list {
  display: flex;
  flex-direction: column;
  width: 100%;
  max-width: var(--measure-form);
}

.settings-list :deep(.settings-row + .settings-row) {
  border-top: 1px solid var(--color-border);
}
</style>
