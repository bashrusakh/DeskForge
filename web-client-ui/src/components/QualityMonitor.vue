<script setup lang="ts">
import { computed } from 'vue'
import { useSessionStore } from '../store/session'
import { useI18n } from '../i18n'

const store = useSessionStore()
const { t } = useI18n()

const routeLabel = computed(() => {
  const ready = store.connectionReady
  if (!ready) return '—'
  const transport = ready.route?.transport
  if (transport === 'direct') return t('RouteDirect')
  if (transport === 'relay') return t('RouteRelay')
  if (ready.route) return '—'
  if (ready.direct === true) return t('RouteDirect')
  if (ready.direct === false) return t('RouteRelay')
  return '—'
})

function metric(value: number | null | undefined, unit = ''): string {
  return value == null ? '—' : unit ? `${value} ${unit}` : `${value}`
}
</script>

<template>
  <aside class="quality-monitor" :aria-label="t('QualityMonitor')">
    <strong>{{ t('QualityMonitor') }}</strong>
    <dl>
      <dt>{{ t('ConnectionRoute') }}</dt>
      <dd>{{ routeLabel }}</dd>
      <dt>{{ t('IncomingCodec') }}</dt>
      <dd>{{ store.qualityStatus?.codec.toUpperCase() || '—' }}</dd>
      <dt>{{ t('DecodedFps') }}</dt>
      <dd>{{ metric(store.qualityStatus?.decodedFps, 'fps') }}</dd>
      <dt>{{ t('PresentedFps') }}</dt>
      <dd>{{ metric(store.qualityStatus?.presentedFps, 'fps') }}</dd>
      <dt>{{ t('MaxDecodeQueue') }}</dt>
      <dd>{{ metric(store.qualityStatus?.maxDecodeQueueSize) }}</dd>
      <dt>{{ t('DroppedFrames') }}</dt>
      <dd>{{ metric(store.qualityStatus?.droppedFrames) }}</dd>
      <dt>{{ t('VideoBitrate') }}</dt>
      <dd>{{ metric(store.qualityStatus?.videoKbps, 'kbps') }}</dd>
      <dt>{{ t('NetworkDelay') }}</dt>
      <dd>{{ metric(store.qualityStatus?.delayMs, 'ms') }}</dd>
      <dt>{{ t('TargetBitrate') }}</dt>
      <dd>{{ metric(store.qualityStatus?.targetKbps, 'kbps') }}</dd>
    </dl>
  </aside>
</template>

<style scoped>
.quality-monitor {
  padding: 8px 12px;
  border-radius: 8px;
  background: rgb(0 0 0 / 75%);
  color: #fff;
  font-size: 12px;
  pointer-events: none;
  font-variant-numeric: tabular-nums;
}
.quality-monitor dl {
  display: grid;
  grid-template-columns: auto auto;
  gap: 3px 14px;
  margin: 6px 0 0;
}
.quality-monitor dd {
  margin: 0;
  text-align: right;
}
</style>
