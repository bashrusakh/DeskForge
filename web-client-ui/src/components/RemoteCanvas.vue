<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { storeToRefs } from 'pinia'
import type { CanvasSurface } from '@core/frame-sink'
import { useSessionStore } from '../store/session'
import { sessionFrameSink } from '../session/frame-bus'
import { getCursor } from '../session/cursor-cache'
import { localCursor, remoteCursorRect } from '../session/cursor-presentation'
import { actualDisplaySize, displayRect } from '../session/pointer'
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../session/options'
import { useI18n } from '../i18n'

const props = defineProps<{ panMode?: boolean }>()
const store = useSessionStore()
const { t } = useI18n()
const { remoteWidth, remoteHeight, cursor, cursorEmbedded } = storeToRefs(store)

const container = ref<HTMLDivElement>()
const remoteCanvas = ref<HTMLCanvasElement>()
const legacyCanvas = ref<HTMLCanvasElement>()
const surface = ref<CanvasSurface>('2d')
const activeCanvas = computed(() => surface.value === '2d' ? remoteCanvas.value : legacyCanvas.value)
const frameSize = ref({ width: 0, height: 0 })
const stage = ref<HTMLDivElement>()
const stageSize = ref({ width: 0, height: 0 })
const dpr = ref(window.devicePixelRatio || 1)
let dprQuery: MediaQueryList | undefined
const pointerInside = ref(false)

let detachFormat: (() => void) | undefined
let resizeObserver: ResizeObserver | undefined

const displaySize = computed(() =>
  remoteWidth.value > 0 && remoteHeight.value > 0
    ? { width: remoteWidth.value, height: remoteHeight.value }
    : frameSize.value
)
// Render the decoded frame's aspect ratio, while coordinates use the peer's
// display dimensions. No second object-fit transform may letterbox the canvas.
const imageSize = computed(() => frameSize.value.width > 0 && frameSize.value.height > 0
  ? frameSize.value : displaySize.value)
const actualSize = computed(() => actualDisplaySize(imageSize.value, dpr.value))
const stageStyle = computed(() => store.displayMode === 'actual'
  ? { width: `${actualSize.value.width}px`, height: `${actualSize.value.height}px` }
  : { width: '100%', height: '100%' })
const geometry = computed(() => displayRect(
  { left: 0, top: 0, ...stageSize.value }, imageSize.value, store.displayMode, dpr.value
))
// The canvas backing store remains owned by the frame sink. Input reads the
// rendered rectangle (including scrolling), not a second fit calculation.
defineExpose({
  getDisplayRect: () => store.captureReady ? activeCanvas.value?.getBoundingClientRect() : undefined,
  focusViewport: () => container.value?.focus({ preventScroll: true }),
})
const shape = computed(() => {
  // The bitmap cache is intentionally non-reactive; version invalidates it
  // even when a peer reuses the current cursor ID.
  void cursor.value.version
  return getCursor(cursor.value.id)
})
const pointerStyle = computed(() =>
  localCursor(!props.panMode && !cursorEmbedded.value && store.canSendDesktopInput ? shape.value : undefined)
)
const peerCursor = computed(() => {
  const image = shape.value
  // The native CSS pointer represents our own move while inside the canvas.
  // When it leaves for local chrome, retain the remote cursor at that position.
  if (!store.captureReady || !image || cursorEmbedded.value || !store.cursorPositionKnown ||
      (store.cursorPositionLocal && pointerInside.value && store.permissions.keyboard && !props.panMode) ||
      !peerOptionFlag(store.settings, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT)) return
  const display = geometry.value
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
  const bounds = stage.value?.getBoundingClientRect()
  if (bounds) stageSize.value = { width: bounds.width, height: bounds.height }
  if (host) store.viewerSize = { width: Math.round(host.offsetWidth * dpr.value), height: Math.round(host.offsetHeight * dpr.value) }
}

function measureDpr(): void {
  dprQuery?.removeEventListener('change', measureDpr)
  dpr.value = window.devicePixelRatio || 1
  dprQuery = window.matchMedia(`(resolution: ${dpr.value}dppx)`)
  dprQuery.addEventListener('change', measureDpr)
  measure()
}

// Synchronous invalidation discards queued software conversion replies
// before they can mark a different capture ready.
function updateCapture(): void {
  sessionFrameSink.setGeneration(store.captureGeneration)
}
watch(() => store.captureGeneration, updateCapture, { flush: 'sync' })

onMounted(() => {
  if (remoteCanvas.value) sessionFrameSink.attach(remoteCanvas.value, legacyCanvas.value)
  updateCapture()
  detachFormat = sessionFrameSink.onFormat(async ({ width, height, generation, surface: nextSurface }) => {
    frameSize.value = { width, height }
    surface.value = nextSurface
    // Wait for the new stage size and canvas CSS geometry, not only decode.
    await nextTick()
    if (generation !== store.captureGeneration || !store.captureConfirmed || !activeCanvas.value) return
    measure()
    await nextTick()
    if (activeCanvas.value) store.markCapturePresented(generation)
  })
  resizeObserver = new ResizeObserver(measure)
  if (container.value) resizeObserver.observe(container.value)
  if (stage.value) resizeObserver.observe(stage.value)
  measureDpr()
})

onBeforeUnmount(() => {
  dprQuery?.removeEventListener('change', measureDpr)
  detachFormat?.()
  resizeObserver?.disconnect()
  sessionFrameSink.detach()
})
</script>

<template>
  <div ref="container" class="remote-canvas"
    :class="{ 'remote-canvas--actual': store.displayMode === 'actual', 'remote-canvas--pan': panMode }"
    :tabindex="panMode ? 0 : -1" :role="panMode ? 'region' : undefined"
    :aria-label="panMode ? t('PanViewport') : undefined">
    <div ref="stage" class="remote-canvas__stage" :style="stageStyle">
      <canvas v-show="surface === '2d'" ref="remoteCanvas" class="remote-canvas__video"
        :style="{ cursor: pointerStyle, left: geometry.left + 'px', top: geometry.top + 'px', width: geometry.width + 'px', height: geometry.height + 'px' }"
        :aria-label="t('RemoteScreen')" @pointerenter="pointerInside = true" @pointerleave="pointerInside = false"></canvas>
      <canvas v-show="surface === 'webgl'" ref="legacyCanvas" class="remote-canvas__video"
        :style="{ cursor: pointerStyle, left: geometry.left + 'px', top: geometry.top + 'px', width: geometry.width + 'px', height: geometry.height + 'px' }"
        :aria-label="t('RemoteScreen')" @pointerenter="pointerInside = true" @pointerleave="pointerInside = false"></canvas>
      <img v-if="peerCursor" class="remote-canvas__cursor" :src="peerCursor.url" :style="peerCursor.style" alt="" aria-hidden="true" draggable="false">
    </div>
  </div>
</template>

<style scoped>
.remote-canvas {
  position: relative;
  width: 100%;
  height: 100%;
  overflow: hidden;
  touch-action: none;
  background: #000;
}

.remote-canvas--actual { overflow: auto; }
.remote-canvas--pan { touch-action: pan-x pan-y; cursor: grab; }
.remote-canvas--pan:focus-visible { outline: 2px solid var(--color-primary); outline-offset: -2px; }
.remote-canvas__stage {
  position: relative;
  min-width: 100%;
  min-height: 100%;
  overflow: hidden;
}
.remote-canvas__video {
  position: absolute;
  display: block;
  object-fit: fill;
}

.remote-canvas__cursor {
  position: absolute;
  left: 0;
  top: 0;
  pointer-events: none;
}
</style>
