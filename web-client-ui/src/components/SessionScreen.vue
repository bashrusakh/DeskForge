<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import RemoteCanvas from './RemoteCanvas.vue'
import SessionToolbar from './SessionToolbar.vue'
import QualityMonitor from './QualityMonitor.vue'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { diagnostics } from '../session/diagnostics-controller'
import { diagnosticsAnnouncement, type DiagnosticsAnnouncementState } from '../session/diagnostics-announcements'
import { useI18n } from '../i18n'
import { OVERLAY_SELECTOR } from '../session/overlay'
import {
  ForwardedPointer,
  mapPointer,
  modifiersFrom,
  wheelDelta,
} from '../session/pointer'
import { keyDownFlags, keyNameForCode, mapKeyEvent } from '../session/keymap'
import { canCaptureKey, compositionInput, releasesCapture } from '../session/capture'

const store = useSessionStore()
const { t } = useI18n()
const diagnosticsState = diagnostics.state
const diagnosticsSecondsLeft = computed(() => Math.max(0, Math.ceil(diagnosticsState.remainingMs / 1000)))
const diagnosticsStatus = computed(() => {
  if (!diagnosticsState.active) return ''
  if (diagnosticsState.mode === 'profile-sweep') {
    return t('DiagnosticsRecordingProfiles', {
      profile: qualityLabelFor(diagnosticsState.profile),
      seconds: diagnosticsSecondsLeft.value,
    })
  }
  return t('DiagnosticsRecordingSession', { seconds: diagnosticsSecondsLeft.value })
})

function qualityLabelFor(profile: string | null): string {
  switch (profile) {
    case 'low': return t('QualityLow')
    case 'smooth': return t('QualitySmooth')
    case 'best': return t('QualityBest')
    default: return t('QualityBalanced')
  }
}

const diagnosticsAnnouncementText = ref('')
let previousDiagnostics: DiagnosticsAnnouncementState = {
  active: diagnosticsState.active,
  mode: diagnosticsState.mode,
  profile: diagnosticsState.profile,
}
watch(
  () => ({
    active: diagnosticsState.active,
    mode: diagnosticsState.mode,
    profile: diagnosticsState.profile,
  }),
  (next) => {
    const event = diagnosticsAnnouncement(previousDiagnostics, next)
    previousDiagnostics = next
    if (event === 'session-started') diagnosticsAnnouncementText.value = t('DiagnosticsAnnounceSessionStarted')
    else if (event === 'profiles-started') diagnosticsAnnouncementText.value = t('DiagnosticsAnnounceProfilesStarted')
    else if (event === 'profile-changed') {
      diagnosticsAnnouncementText.value = t('DiagnosticsAnnounceProfile', { profile: qualityLabelFor(next.profile) })
    } else if (event === 'stopped') diagnosticsAnnouncementText.value = t('DiagnosticsAnnounceStopped')
  },
)

const shellEl = ref<HTMLDivElement>()
const rootEl = ref<HTMLDivElement>()
const canvasView = ref<InstanceType<typeof RemoteCanvas>>()
const focused = ref(false)
const panMode = ref(false)
// Set after the Escape release: the canvas leaves the tab order so Tab can
// reach the toolbar, until a click captures the keyboard again.
const released = ref(false)
const composing = ref(false)
const forwarded = new Set<string>()
const pointer = new ForwardedPointer((mask, x, y, mods) => remoteSession.inputMouse(mask, x, y, mods))

function editableTarget(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLElement &&
    !!target.closest('input, textarea, select, [contenteditable="true"]')
  )
}

// Dialogs and drawers own the keyboard while focus is inside them: without
// this guard Escape would close the overlay and also reach the peer, and
// Enter/Space on an overlay button would be forwarded as remote input.
function inOverlay(target: EventTarget | null): boolean {
  return target instanceof HTMLElement && !!target.closest(OVERLAY_SELECTOR)
}

function canCapture(e: KeyboardEvent | CompositionEvent): boolean {
  if (panMode.value || !store.canSendDesktopInput) return false
  return canCaptureKey({
    phase: store.phase,
    focused: focused.value,
    released: released.value,
    composing: ('isComposing' in e && !!e.isComposing) || composing.value,
    hasMsgbox: !!store.msgbox,
    inOverlay: inOverlay(e.target),
    editable: editableTarget(e.target),
  })
}

function onKeyDown(e: KeyboardEvent): void {
  // In fullscreen, Esc is the browser's exit gesture: leave it alone instead
  // of forwarding it or closing a drawer.
  if (e.key === 'Escape' && document.fullscreenElement) return
  if (!canCapture(e)) return
  // A key held through a capture change must be pressed again; its repeat
  // must not implicitly start a new key-down on the replacement target.
  if (e.repeat && !forwarded.has(e.code)) return
  const key = mapKeyEvent(e)
  if (!key) return
  e.preventDefault()
  forwarded.add(e.code)
  // First key-down is a state change, auto-repeat is a click (press); the
  // key-up is a plain release. Mirrors the desktop client's legacy mode.
  const flags = keyDownFlags(e)
  pointer.flushHover()
  remoteSession.inputKey(key.name, flags.down, flags.press, key.alt, key.ctrl, key.shift, key.command)
  if (releasesCapture(e.code, !!document.fullscreenElement)) releaseKeyboard()
}

function onKeyUp(e: KeyboardEvent): void {
  // Only release keys whose keydown was forwarded; otherwise the peer would
  // receive a spurious key-up (e.g. after a browser-reserved chord).
  if (!forwarded.has(e.code)) return
  forwarded.delete(e.code)
  const name = keyNameForCode(e.code)
  if (!name) return
  e.preventDefault()
  pointer.flushHover()
  remoteSession.inputKey(name, false, false, e.altKey, e.ctrlKey, e.shiftKey, e.metaKey)
}

function onFocus(): void {
  if (!released.value) focused.value = true
}

function onBlur(): void {
  focused.value = false
  releaseInput()
}

function captureKeyboard(): void {
  panMode.value = false
  released.value = false
  rootEl.value?.focus({ preventScroll: true })
}

// Escape has just been forwarded to the peer; now hand the keyboard back to
// the local UI. Releasing forwarded keys keeps the peer from seeing a stuck
// modifier or Escape.
function releaseKeyboard(): void {
  released.value = true
  focused.value = false
  rootEl.value?.blur()
  releaseInput()
}

// In actual-size mode, let the browser scroll natively using touch, wheel
// or keyboard without forwarding those gestures to the remote desktop.
async function togglePan(): Promise<void> {
  if (panMode.value) {
    captureKeyboard()
    return
  }
  releaseKeyboard()
  panMode.value = true
  await nextTick()
  if (panMode.value) canvasView.value?.focusViewport()
}

watch(() => store.displayMode, (mode) => {
  if (mode === 'fit') panMode.value = false
  pointer.cancelHover()
}, { flush: 'sync' })

function onCompositionStart(e: CompositionEvent): void {
  composing.value = canCapture(e)
}

function onCompositionEnd(e: CompositionEvent): void {
  const started = composing.value
  composing.value = false
  const text = compositionInput(e.data, started && canCapture(e))
  if (text) {
    pointer.flushHover()
    remoteSession.inputString(text)
  }
}

function releaseForwarded(): void {
  for (const code of forwarded) {
    const name = keyNameForCode(code)
    try {
      if (name) remoteSession.inputKey(name, false, false, false, false, false, false)
    } catch {
      // The transport can close before the UI observes the phase change.
    }
  }
  forwarded.clear()
}

function releaseInput(): void {
  pointer.cancelHover()
  releaseForwarded()
  pointer.cancel()
  composing.value = false
}

// Release already forwarded input before another target can accept input.
// A release never depends on the new geometry or permission state.
watch(() => store.canSendDesktopInput, (ready) => {
  if (!ready) releaseInput()
}, { flush: 'sync' })

function remoteCoords(e: PointerEvent | WheelEvent): { x: number; y: number } | null {
  const el = rootEl.value
  if (!el || !store.canSendDesktopInput) return null
  const remote = { width: store.remoteWidth, height: store.remoteHeight }
  const rect = canvasView.value?.getDisplayRect()
  if (!rect || !rect.width || !rect.height) return null
  return mapPointer(e.clientX, e.clientY, rect, remote, { x: store.remoteX, y: store.remoteY })
}

function isVideoTarget(e: Event): boolean {
  return !panMode.value && (store.displayMode === 'fit' || e.target instanceof HTMLCanvasElement)
}

function onPointerDown(e: PointerEvent): void {
  if (!store.canSendDesktopInput) {
    pointer.cancelHover()
    return
  }
  if (!isVideoTarget(e) || e.button < 0 || e.button > 2) {
    pointer.flushHover()
    return
  }
  const pos = remoteCoords(e)
  if (!pos) {
    pointer.cancelHover()
    return
  }
  // A click always recaptures, including after the Escape release.
  released.value = false
  rootEl.value?.focus({ preventScroll: true })
  try {
    ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
  } catch {
    // Pointer already released.
  }
  e.preventDefault()
  // The host applies button events at the last absolute move, not at their
  // x/y fields. A click after using the local toolbar needs a fresh move.
  store.recordLocalCursorPosition(pos)
  pointer.down(e.pointerId, e.button, pos, modifiersFrom(e))
}

function onPointerUp(e: PointerEvent): void {
  pointer.up(e.pointerId, e.button, e.buttons, modifiersFrom(e))
}

function onPointerCancel(e: PointerEvent): void {
  pointer.cancel(e.pointerId)
}

function onPointerMove(e: PointerEvent): void {
  if (panMode.value) return
  if (!isVideoTarget(e) && !rootEl.value?.hasPointerCapture(e.pointerId)) return
  if (!store.permissions.keyboard) return
  const pos = remoteCoords(e)
  if (!pos) return
  if (pointer.move(e.pointerId, e.buttons, pos, modifiersFrom(e))) {
    store.recordLocalCursorPosition(pos)
  }
}

function onWheel(e: WheelEvent): void {
  if (!isVideoTarget(e)) {
    pointer.flushHover()
    return
  }
  e.preventDefault()
  if (!store.permissions.keyboard) {
    pointer.cancelHover()
    return
  }
  const pos = remoteCoords(e)
  if (!pos) {
    pointer.cancelHover()
    return
  }
  store.recordLocalCursorPosition(pos)
  const delta = wheelDelta(e.deltaX, e.deltaY)
  pointer.wheel(pos, delta, modifiersFrom(e))
}

onMounted(() => {
  window.addEventListener('keydown', onKeyDown)
  window.addEventListener('keyup', onKeyUp)
  window.addEventListener('blur', releaseInput)
  if (!store.msgbox) rootEl.value?.focus({ preventScroll: true })
})

// The success dialog can be open when the session screen mounts; restore
// keyboard capture once it closes unless the user already focused an editor.
watch(
  () => store.msgbox,
  (value) => {
    if (value || released.value) return
    const active = document.activeElement
    if (!active || active === document.body || active === rootEl.value) {
      rootEl.value?.focus({ preventScroll: true })
    }
  }
)

onBeforeUnmount(() => {
  releaseInput()
  window.removeEventListener('keydown', onKeyDown)
  window.removeEventListener('keyup', onKeyUp)
  window.removeEventListener('blur', releaseInput)
})
</script>

<template>
  <div ref="shellEl" class="session-shell">
    <SessionToolbar :container="shellEl" :pan-mode="panMode" @toggle-pan="togglePan" />
    <div
      ref="rootEl"
      class="session-screen"
      :class="{ 'session-screen--pan': panMode }"
      :tabindex="released ? -1 : 0"
      role="application"
      :aria-label="t('RemoteDesktopSession')"
      @focus="onFocus"
      @blur="onBlur"
      @pointerdown="onPointerDown"
      @pointerup="onPointerUp"
      @pointercancel="onPointerCancel"
      @lostpointercapture="onPointerCancel"
      @pointermove="onPointerMove"
      @wheel="onWheel"
      @compositionstart="onCompositionStart"
      @compositionend="onCompositionEnd"
      @contextmenu="!panMode && $event.preventDefault()"
    >
      <RemoteCanvas ref="canvasView" :pan-mode="panMode" />
    </div>
    <div class="session-shell__bottom">
      <QualityMonitor v-if="store.showQualityMonitor" />
      <p v-if="diagnosticsState.active" class="session-shell__recording" aria-hidden="true">
        {{ diagnosticsStatus }}
      </p>
      <p v-if="!store.captureReady" class="session-shell__escape-hint" role="status">
        {{ t(store.captureConfirmed ? 'CaptureWaiting' : 'CaptureUnavailable') }}
      </p>
      <p v-else-if="panMode" class="session-shell__escape-hint" role="status">{{ t('PanActive') }}</p>
      <button
        v-else-if="!focused && store.canSendDesktopInput && !store.msgbox"
        type="button"
        class="session-shell__hint"
        @click="captureKeyboard"
      >
        {{ t('ClickToCaptureKeyboard') }}
      </button>
      <p v-else-if="!panMode && focused && store.canSendDesktopInput && !store.msgbox" class="session-shell__escape-hint">
        {{ t('EscapeReleasesKeyboard') }}
      </p>
    </div>
    <p class="session-shell__sr" role="status" aria-live="polite" aria-atomic="true">{{ diagnosticsAnnouncementText }}</p>
  </div>
</template>

<style scoped>
.session-shell {
  position: relative;
  width: 100%;
  height: 100%;
  min-height: 0;
  overflow: hidden;
}

.session-screen {
  position: absolute;
  inset: 0;
  background: #000;
  outline: none;
  touch-action: none;
  user-select: none;
}

.session-screen--pan { touch-action: pan-x pan-y; }

.session-screen:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: -2px;
}

.session-shell__bottom {
  position: absolute;
  inset: auto 0 0;
  z-index: 5;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding: 12px 12px 24px;
  pointer-events: none;
}

.session-shell__bottom :deep(.quality-monitor) {
  align-self: flex-end;
  max-width: 100%;
}

.session-shell__hint {
  max-width: 100%;
  padding: 8px 14px;
  border: 1px solid var(--color-border);
  border-radius: 999px;
  background: var(--color-surface);
  color: var(--color-text);
  font: inherit;
  cursor: pointer;
  pointer-events: auto;
  box-shadow: 0 4px 16px rgb(0 0 0 / 25%);
}

.session-shell__hint:focus-visible {
  outline: 2px solid var(--color-primary);
  outline-offset: 2px;
}

/* Non-interactive while captured: keeps the hint visible without stealing
   pointer events from the remote canvas. */
.session-shell__escape-hint,
.session-shell__recording {
  max-width: 100%;
  margin: 0;
  padding: 6px 12px;
  border-radius: 999px;
  background: rgb(0 0 0 / 55%);
  color: #fff;
  font-size: 12px;
  pointer-events: none;
}

.session-shell__recording {
  text-align: center;
  overflow-wrap: anywhere;
  font-variant-numeric: tabular-nums;
}

/* Visually hidden live region for recording lifecycle announcements. */
.session-shell__sr {
  position: absolute;
  width: 1px;
  height: 1px;
  margin: -1px;
  padding: 0;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
  pointer-events: none;
}
</style>
