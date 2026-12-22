<template>
  <el-tabs
      ref="tabs"
      class="app-tabs"
      :model-value="modelValue"
      @update:model-value="$emit('update:modelValue', $event)"
  >
    <slot />
  </el-tabs>
</template>

<script setup lang="ts">
import { nextTick, onMounted, onUpdated, ref, watch, type ComponentPublicInstance } from 'vue'

const props = defineProps<{ modelValue?: string | number, label: string }>()

defineEmits<{ 'update:modelValue': [value: string | number | undefined] }>()

const tabs = ref<ComponentPublicInstance | null>(null)

// Element Plus 2.x exposes no prop for the internal tablist accessible name.
const applyLabel = () => {
  const tablist: HTMLElement | null = tabs.value?.$el?.querySelector('[role="tablist"]') ?? null
  if (!tablist) return
  if (props.label) tablist.setAttribute('aria-label', props.label)
  else tablist.removeAttribute('aria-label')
}

onMounted(() => {
  applyLabel()
  nextTick(applyLabel)
})
onUpdated(applyLabel)
watch(() => props.label, applyLabel, { flush: 'post' })
</script>
