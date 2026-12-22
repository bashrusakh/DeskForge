import { computed } from 'vue'
import { useAppStore } from '@/store/app'
import {
  formatServerCsv,
  formatServerFull,
  formatServerLegacy,
  formatServerShort,
  parseServerWallTime,
  readInstantFromRow,
  serverWallDate,
} from '@/utils/serverTime.mjs'

export function useServerTime () {
  const store = useAppStore()
  const serverTime = computed(() => store.setting.serverTime || {
    state: 'loading',
    zone: null,
    name: null,
    offsetSeconds: null,
  })
  const state = computed(() => serverTime.value.state || 'loading')
  const zone = computed(() => serverTime.value.zone || null)
  const name = computed(() => serverTime.value.name ?? null)
  const offsetSeconds = computed(() => serverTime.value.offsetSeconds ?? null)
  const ready = computed(() => state.value === 'ready' && Boolean(zone.value))
  const withZone = format => (value, options) => zone.value ? format(value, zone.value, options) : null
  const formatShort = withZone(formatServerShort)
  const formatFull = withZone(formatServerFull)
  const formatCsv = withZone(formatServerCsv)
  const parseWallTime = text => zone.value
    ? parseServerWallTime(text, zone.value)
    : { ok: false, error: 'unsupported' }
  const wallDate = now => zone.value ? serverWallDate(zone.value, now) : null
  return {
    state,
    zone,
    name,
    offsetSeconds,
    ready,
    formatShort,
    formatFull,
    formatCsv,
    formatLegacy: formatServerLegacy,
    parseWallTime,
    wallDate,
    readInstantFromRow,
  }
}
