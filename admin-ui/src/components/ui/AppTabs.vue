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

<script setup>
import { nextTick, onMounted, onUpdated, ref, watch } from 'vue'

const props = defineProps({
  modelValue: {
    type: [String, Number],
    default: undefined,
  },
  label: {
    type: String,
    required: true,
  },
})

defineEmits(['update:modelValue'])

const tabs = ref(null)

// Element Plus 2.x exposes no prop for the internal tablist accessible name.
const applyLabel = () => {
  const tablist = tabs.value?.$el?.querySelector('[role="tablist"]')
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
