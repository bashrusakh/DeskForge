<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { storeToRefs } from 'pinia'
import { useSessionStore } from '../store/session'
import { sessionFrameSink, onFrameFormat } from '../session/frame-bus'
import type { CanvasSurface } from '@core/frame-sink'
import { getCursor } from '../session/cursor-cache'
import { localCursor, remoteCursorRect } from '../session/cursor-presentation'
import { fitDisplayRect } from '../session/pointer'
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../session/options'
import { useI18n } from '../i18n'

const store = useSessionStore()
const { t } = useI18n()
const { remoteWidth, remoteHeight, cursor, cursorEmbedded } = storeToRefs(store)

const container = ref<HTMLDivElement>()
const remoteCanvas = ref<HTMLCanvasElement>()
const legacyCanvas = ref<HTMLCanvasElement>()
const surface = ref<CanvasSurface>('2d')
const frameSize = ref({ width: 0, height: 0 })
const hostSize = ref({ width: 0, height: 0 })
const pointerInside = ref(false)

let detachFormat: (() => void) | undefined
let resizeObserver: ResizeObserver | undefined

const displaySize = computed(() =>
  remoteWidth.value > 0 && remoteHeight.value > 0
    ? { width: remoteWidth.value, height: remoteHeight.value }
    : frameSize.value
)
const shape = computed(() => {
  // The bitmap cache is intentionally non-reactive; version invalidates it
  // even when a peer reuses the current cursor ID.
  void cursor.value.version
  return getCursor(cursor.value.id)
})
const pointerStyle = computed(() =>
  localCursor(!cursorEmbedded.value && store.permissions.keyboard ? shape.value : undefined)
)
const peerCursor = computed(() => {
  const image = shape.value
  // The native CSS pointer represents our own move while inside the canvas.
  // When it leaves for local chrome, retain the remote cursor at that position.
  if (!image || cursorEmbedded.value || !store.cursorPositionKnown ||
      (store.cursorPositionLocal && pointerInside.value && store.permissions.keyboard) ||
      !peerOptionFlag(store.settings, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT)) return
  const display = fitDisplayRect({ left: 0, top: 0, ...hostSize.value }, displaySize.value)
  const rect = remoteCursorRect(
    display, displaySize.value, { x: store.remoteX, y: store.remoteY }, cursor.value, image
  )
  if (!rect) return
  return {
    url: image.url,
    style: {
      transform: `translate(${rect.left}px, ${rect.top}px)`,
      width: `${rect.width}px`,
      height: `${rect.height}px`,
    },
  }
})

function measure(): void {
  const host = container.value
  if (host) hostSize.value = { width: host.clientWidth, height: host.clientHeight }
}

onMounted(() => {
  if (remoteCanvas.value) sessionFrameSink.attach(remoteCanvas.value, legacyCanvas.value)
  detachFormat = onFrameFormat((width, height, nextSurface) => {
    frameSize.value = { width, height }
    surface.value = nextSurface
  })
  resizeObserver = new ResizeObserver(measure)
  if (container.value) resizeObserver.observe(container.value)
  measure()
})

onBeforeUnmount(() => {
  detachFormat?.()
  resizeObserver?.disconnect()
  sessionFrameSink.detach()
})
</script>

<template>
  <div ref="container" class="remote-canvas" @pointerenter="pointerInside = true" @pointerleave="pointerInside = false">
    <canvas v-show="surface === '2d'" ref="remoteCanvas" class="remote-canvas__video" :style="{ cursor: pointerStyle }" :aria-label="t('RemoteScreen')"></canvas>
    <canvas v-show="surface === 'webgl'" ref="legacyCanvas" class="remote-canvas__video" :style="{ cursor: pointerStyle }" :aria-label="t('RemoteScreen')"></canvas>
    <img v-if="peerCursor" class="remote-canvas__cursor" :src="peerCursor.url" :style="peerCursor.style" alt="" aria-hidden="true" draggable="false">
  </div>
</template>

<style scoped>
.remote-canvas {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: hidden;
  background: #000;
}

.remote-canvas__video {
  display: block;
  width: 100%;
  height: 100%;
  object-fit: contain;
}

.remote-canvas__cursor {
  position: absolute;
  left: 0;
  top: 0;
  pointer-events: none;
}
</style>
