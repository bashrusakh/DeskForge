<template>
  <div v-bind="$attrs" class="server-date-time-picker" :class="{ 'server-date-time-picker--range': isRange }">
    <div v-if="isRange" class="server-date-time-picker__range">
      <el-input
          :model-value="rangeValues[0]"
          :placeholder="rangeStartPlaceholder"
          :aria-label="startAccessibleLabel"
          :aria-describedby="ready ? undefined : statusId"
          :disabled="pickerDisabled"
          :clearable="clearable"
          autocomplete="off"
          spellcheck="false"
          @update:model-value="updateRange(0, $event)"
      />
      <el-input
          :model-value="rangeValues[1]"
          :placeholder="rangeEndPlaceholder"
          :aria-label="endAccessibleLabel"
          :aria-describedby="ready ? undefined : statusId"
          :disabled="pickerDisabled"
          :clearable="clearable"
          autocomplete="off"
          spellcheck="false"
          @update:model-value="updateRange(1, $event)"
      />
    </div>
    <el-input
        v-else
        :model-value="singleValue"
        :placeholder="singlePlaceholder"
        :aria-label="singleAccessibleLabel"
        :aria-describedby="ready ? undefined : statusId"
        :disabled="pickerDisabled"
        :clearable="clearable"
        autocomplete="off"
        spellcheck="false"
        @update:model-value="updateSingle($event)"
    />
    <p v-if="!ready" :id="statusId" class="server-date-time-picker__status" role="status">
      {{ unavailableLabel }}
    </p>
  </div>
</template>

<script setup>
import { computed, useId } from 'vue'
import { useServerTime } from '@/composables/useServerTime'
import { serverTimeStateKey } from '@/utils/serverTime.mjs'
import { T } from '@/utils/i18n'

defineOptions({ inheritAttrs: false })

const props = defineProps({
  modelValue: {
    type: [String, Array, Number, Date],
    default: null,
  },
  type: {
    type: String,
    default: 'datetime',
  },
  placeholder: {
    type: String,
    default: '',
  },
  startPlaceholder: {
    type: String,
    default: '',
  },
  endPlaceholder: {
    type: String,
    default: '',
  },
  label: {
    type: String,
    default: '',
  },
  disabled: {
    type: Boolean,
    default: false,
  },
  clearable: {
    type: Boolean,
    default: true,
  },
})
const emit = defineEmits(['update:modelValue'])

const { state, ready } = useServerTime()
const statusId = `server-date-time-picker-${useId()}`
const pickerDisabled = computed(() => props.disabled || !ready.value)
const isRange = computed(() => props.type === 'datetimerange')

// Values are plain server wall-clock strings. No browser-local date conversion
// is applied, so a browser DST gap cannot shift a valid server-wall time.
const textOf = value => {
  if (typeof value === 'string') return value
  if (typeof value === 'number' && Number.isFinite(value)) return String(value)
  return ''
}
const rangeValues = computed(() => {
  const value = props.modelValue
  if (!Array.isArray(value)) return ['', '']
  return [textOf(value[0]), textOf(value[1])]
})
const singleValue = computed(() => textOf(props.modelValue))
const updateRange = (index, value) => {
  const next = [...rangeValues.value]
  next[index] = typeof value === 'string' ? value : ''
  emit('update:modelValue', next[0] || next[1] ? next : null)
}
const updateSingle = value => {
  emit('update:modelValue', typeof value === 'string' ? value : '')
}
const singlePlaceholder = computed(() => props.placeholder || T('ServerDateTimePlaceholder'))
const rangeStartPlaceholder = computed(() => props.startPlaceholder || T('HistoryRangeFrom'))
const rangeEndPlaceholder = computed(() => props.endPlaceholder || T('HistoryRangeTo'))
const accessibleName = (...parts) => parts.map(part => String(part || '').trim()).filter(Boolean).join(' — ') || undefined
const singleAccessibleLabel = computed(() => accessibleName(props.label, singlePlaceholder.value))
const startAccessibleLabel = computed(() => accessibleName(props.label, rangeStartPlaceholder.value))
const endAccessibleLabel = computed(() => accessibleName(props.label, rangeEndPlaceholder.value))
const unavailableLabel = computed(() => T(serverTimeStateKey(state.value)))
</script>

<style scoped>
.server-date-time-picker {
  width: 100%;
  min-width: 0;
}
.server-date-time-picker__range {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  min-width: 0;
}
.server-date-time-picker__range :deep(.el-input) {
  flex: 1 1 150px;
  min-width: 0;
}
.server-date-time-picker__status {
  margin: var(--space-1) 0 0;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-body);
}
</style>
