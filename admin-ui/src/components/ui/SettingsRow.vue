<template>
  <div class="settings-row">
    <span class="settings-row__label">
      {{ label }}
      <info-hint v-if="hint" :label="label">{{ hint }}</info-hint>
    </span>
    <div class="settings-row__control">
      <slot></slot>
    </div>
  </div>
</template>

<script setup>
import InfoHint from './InfoHint.vue'

defineProps({
  label: {
    type: String,
    required: true,
  },
  hint: {
    type: String,
    default: '',
  },
})
</script>

<style scoped lang="scss">
// Label and its single control form one bounded group: the control follows the
// label instead of being justified to the far edge of a wide track (UI-16).
.settings-row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  min-height: var(--control-size-default);
  padding: var(--space-2) 0;
}

.settings-row__label {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  min-width: 0;
  color: var(--color-text);
  font-size: var(--font-size-body);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.settings-row__control {
  display: inline-flex;
  flex: 0 0 auto;
  align-items: center;
  gap: var(--space-2);
}
</style>
