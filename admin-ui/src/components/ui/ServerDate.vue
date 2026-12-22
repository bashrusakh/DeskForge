<template>
  <CellText
      v-if="ready && shortText && fullText"
      :text="shortText"
      :detail="fullText"
      :empty="empty"
      :label="label"
      always-hint
  />
  <span v-else-if="loading" class="server-date__state server-date__state--loading">
    <span aria-hidden="true">…</span>
    <span class="visually-hidden">{{ T('ServerTimeLoading') }}</span>
  </span>
  <CellText
      v-else-if="legacyText"
      :text="legacyText"
      :empty="empty"
      :label="label"
  />
  <span v-else-if="unavailable" class="server-date__state server-date__state--unavailable" :data-state="state">
    <CellText :text="unavailableLabel" :label="unavailableLabel" />
  </span>
  <CellText v-else :text="''" :empty="empty" :label="label" />
</template>

<script setup>
import { computed } from 'vue'
import CellText from './CellText.vue'
import { useServerTime } from '@/composables/useServerTime'
import { isBlankServerDate, readLegacyWallTime, serverTimeStateKey } from '@/utils/serverTime.mjs'
import { T } from '@/utils/i18n'

const props = defineProps({
  value: {
    type: [String, Number, Date],
    default: null,
  },
  unit: {
    type: String,
    default: 'seconds',
  },
  empty: {
    type: String,
    default: '—',
  },
  legacy: {
    type: Boolean,
    default: false,
  },
  unknownLabel: {
    type: String,
    default: '',
  },
  label: {
    type: String,
    default: '',
  },
})

const {
  state,
  ready,
  formatShort: formatServerShort,
  formatFull: formatServerFull,
  formatLegacy: formatServerLegacy,
} = useServerTime()

const hasValue = computed(() => !isBlankServerDate(props.value))
const loading = computed(() => state.value === 'loading' && hasValue.value)
const unavailable = computed(() => state.value !== 'loading' && !ready.value && hasValue.value)

const shortText = computed(() => {
  if (!ready.value || !hasValue.value) return ''
  return formatServerShort(props.value, { unit: props.unit }) || ''
})
const fullText = computed(() => {
  if (!ready.value || !hasValue.value) return ''
  return formatServerFull(props.value, { unit: props.unit }) || ''
})
// Legacy wall-clock strings do not depend on the server zone: they stay
// visible as raw wall time with an explicit unknown-timezone note even when
// the server time configuration is unavailable.
const legacyText = computed(() => {
  if (!props.legacy || !hasValue.value) return ''
  const text = readLegacyWallTime(props.value)
  if (!text) return ''
  const unknown = String(props.unknownLabel || '').trim() || T('AuditUnknownTimezone')
  return formatServerLegacy(text, unknown) || ''
})
const unavailableLabel = computed(() => T(serverTimeStateKey(state.value)))
</script>

<style scoped>
.server-date__state {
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
.server-date__state--loading,
.server-date__state--unavailable {
  color: var(--color-muted);
}
</style>
