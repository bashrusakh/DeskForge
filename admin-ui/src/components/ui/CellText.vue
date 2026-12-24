<template>
  <DisclosureTooltip
      v-if="interactive"
      :content="tooltipText"
      :label="triggerLabel"
      trigger-class="cell-text__trigger"
      popper-class="cell-text-popper"
      :show-after="0"
  >
    <span :ref="setTextEl" class="cell-text">{{ displayText }}</span>
  </DisclosureTooltip>
  <span v-else :ref="setTextEl" class="cell-text">{{ displayText }}</span>
</template>

<script setup lang="ts">
import { computed, nextTick, onActivated, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import DisclosureTooltip from './DisclosureTooltip.vue'
import { isTextTruncated, observeTruncation } from './textTruncation.ts'

const props = defineProps({
  text: {
    type: [String, Number, Array, Object, Boolean],
    default: '',
  },
  detail: {
    type: [String, Number, Array, Object, Boolean],
    default: '',
  },
  hint: {
    type: [String, Number, Array, Object, Boolean],
    default: '',
  },
  alwaysHint: {
    type: Boolean,
    default: false,
  },
  empty: {
    type: String,
    default: '',
  },
  label: {
    type: String,
    default: '',
  },
})

const textOf = (value: unknown): string => value === null || value === undefined ? '' : String(value)
const displayText = computed(() => {
  const text = textOf(props.text)
  return text === '' ? props.empty : text
})
const detailText = computed(() => textOf(props.detail) || textOf(props.hint))
const tooltipText = computed(() => detailText.value || displayText.value)
const triggerLabel = computed(() => {
  const label = String(props.label || '').trim()
  if (label) return label
  return displayText.value ? '' : tooltipText.value
})
const truncated = ref(false)
const interactive = computed(() => truncated.value || Boolean(detailText.value) || props.alwaysHint)
const textEl = ref<HTMLElement | null>(null)
const setTextEl = (el: unknown): void => {
  textEl.value = el instanceof HTMLElement ? el : null
}

let stopObserve: (() => void) | null = null
const measure = (): void => {
  const el = textEl.value
  if (!el || !el.isConnected || el.clientWidth <= 0) return
  const next = isTextTruncated(el)
  if (next !== truncated.value) truncated.value = next
}
const observe = (el: HTMLElement | null): void => {
  stopObserve?.()
  stopObserve = null
  if (!el) return
  stopObserve = observeTruncation(el, measure)
  measure()
}
watch(textEl, observe, { flush: 'post' })
watch([displayText, detailText, () => props.alwaysHint], async () => {
  await nextTick()
  measure()
})
onMounted(() => {
  nextTick(measure)
})
onActivated(() => {
  nextTick(measure)
})
onBeforeUnmount(() => {
  stopObserve?.()
  stopObserve = null
})
</script>

<style scoped>
.cell-text {
  display: block;
  width: 100%;
  box-sizing: border-box;
  min-width: 0;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  text-align: inherit;
}
</style>
