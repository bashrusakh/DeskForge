<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { storeToRefs } from 'pinia'
import { useSessionStore } from '../store/session'
import { sessionFrameSink } from '../session/frame-bus'
import { getCursor } from '../session/cursor-cache'
import { fitDisplayRect } from '../session/pointer'
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../session/options'
import { useI18n } from '../i18n'

const store = useSessionStore()
const { t } = useI18n()
const { remoteWidth, remoteHeight, cursor, cursorEmbedded } = storeToRefs(store)

const container = ref<HTMLDivElement>()
const remoteCanvas = ref<HTMLCanvasElement>()
const cursorCanvas = ref<HTMLCanvasElement>()
const frameSize = ref({ width: 0, height: 0 })

let detachFormat: (() => void) | undefined
let resizeObserver: ResizeObserver | undefined

const displaySize = computed(() =>
  remoteWidth.value > 0 && remoteHeight.value > 0
    ? { width: remoteWidth.value, height: remoteHeight.value }
    : frameSize.value
)
const showCursor = computed(
  () =>
    !cursorEmbedded.value &&
    peerOptionFlag(store.settings, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT)
)

function drawCursor(): void {
  const canvas = cursorCanvas.value
  const host = container.value
  if (!canvas || !host) return
  const dpr = window.devicePixelRatio || 1
  const width = Math.max(1, Math.round(host.clientWidth))
  const height = Math.max(1, Math.round(host.clientHeight))
  if (canvas.width !== Math.round(width * dpr) || canvas.height !== Math.round(height * dpr)) {
    canvas.width = Math.round(width * dpr)
    canvas.height = Math.round(height * dpr)
    canvas.style.width = width + 'px'
    canvas.style.height = height + 'px'
  }
  const ctx = canvas.getContext('2d')
  if (!ctx) return
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0)
  ctx.clearRect(0, 0, width, height)

  const image = showCursor.value ? getCursor(cursor.value.id) : undefined
  if (remoteCanvas.value) remoteCanvas.value.style.cursor = image ? 'none' : 'default'
  if (!image) return
  const display = fitDisplayRect(
    { left: 0, top: 0, width, height },
    displaySize.value
  )
  if (!display.width || !display.height) return
  const scale = display.width / (displaySize.value.width || 1)
  ctx.drawImage(
    image.canvas,
    display.left + cursor.value.x * scale - image.hotx * scale,
    display.top + cursor.value.y * scale - image.hoty * scale,
    image.width * scale,
    image.height * scale
  )
}

onMounted(() => {
  if (remoteCanvas.value) sessionFrameSink.attach(remoteCanvas.value)
  detachFormat = sessionFrameSink.onFormat((frame) => {
    frameSize.value = {
      width: frame.format.displayWidth,
      height: frame.format.displayHeight,
    }
    drawCursor()
  })
  resizeObserver = new ResizeObserver(() => drawCursor())
  if (container.value) resizeObserver.observe(container.value)
  drawCursor()
})

onBeforeUnmount(() => {
  detachFormat?.()
  resizeObserver?.disconnect()
  sessionFrameSink.detach()
})

watch(
  [
    () => cursor.value.id,
    () => cursor.value.x,
    () => cursor.value.y,
    () => cursor.value.version,
    cursorEmbedded,
    showCursor,
    displaySize,
  ],
  drawCursor
)
</script>

<template>
  <div ref="container" class="remote-canvas">
    <canvas ref="remoteCanvas" class="remote-canvas__video" :aria-label="t('RemoteScreen')"></canvas>
    <canvas ref="cursorCanvas" class="remote-canvas__cursor" aria-hidden="true"></canvas>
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
  inset: 0;
  pointer-events: none;
}
</style>
