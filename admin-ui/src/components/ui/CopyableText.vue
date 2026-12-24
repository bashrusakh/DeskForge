<template>
  <DisclosureTooltip
      :content="disclosureText"
      popper-class="copyable-text-popper"
      :show-after="0"
      :hide-after="150"
  >
    <template #trigger="{ open }">
      <button class="copyable-text" type="button" @click="copyAndOpen($event, open)">
        <span class="copyable-text__value">{{ displayText }}</span>
        <el-icon class="copyable-text__icon" aria-hidden="true"><CopyDocument /></el-icon>
      </button>
    </template>
  </DisclosureTooltip>
</template>

<script setup lang="ts">
  import { computed } from 'vue'
  import { ElMessage } from 'element-plus'
  import { CopyDocument } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'
  import DisclosureTooltip from './DisclosureTooltip.vue'

  const props = withDefaults(defineProps<{ text?: string | number, title?: string }>(), {
    text: '',
    title: '',
  })

  const displayText = computed(() => props.text || '—')
  const disclosureText = computed(() => props.title || String(displayText.value))

  const copyAndOpen = (event: Event, open: (event?: Event) => void): void => {
    open(event)
    copy()
  }

  const copy = async (): Promise<void> => {
    const value = String(props.text || '')
    if (!value) return

    try {
      await navigator.clipboard.writeText(value)
      ElMessage.success(T('CopySuccess'))
    } catch (_) {
      const input = document.createElement('textarea')
      input.value = value
      input.setAttribute('readonly', 'readonly')
      input.style.position = 'fixed'
      input.style.opacity = '0'
      document.body.appendChild(input)
      input.select()
      const copied = document.execCommand('copy')
      document.body.removeChild(input)
      copied ? ElMessage.success(T('CopySuccess')) : ElMessage.error(T('CopyFailed'))
    }
  }
</script>

<style scoped lang="scss">
.copyable-text {
  display: inline-flex;
  max-width: 100%;
  align-items: center;
  gap: var(--space-1);
  border: 0;
  border-radius: var(--control-radius);
  min-height: var(--control-size-small);
  background: var(--color-code-bg);
  color: var(--color-text);
  cursor: pointer;
  font-family: var(--font-mono);
  font-size: 12px;
  line-height: 1;
  padding: 5px 6px;
  transition: color 0.2s ease, background 0.2s ease;

  &:hover,
  &:focus-visible {
    background: var(--color-primary-soft);
    color: var(--color-primary);
  }
}

.copyable-text__value {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.copyable-text__icon {
  font-size: var(--control-icon-size);
  flex: 0 0 auto;
}
</style>
