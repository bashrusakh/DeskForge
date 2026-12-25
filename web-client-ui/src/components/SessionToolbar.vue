<script setup lang="ts">
// Session chrome over the remote canvas. Every remote command goes through
// session-actions; mute and block-input stay local state (see the store).
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  ChatDotRound,
  CircleCheck,
  CircleClose,
  FullScreen,
  Headset,
  Lock,
  Monitor,
  MoreFilled,
  Mute,
  Position,
  Rank,
  Refresh,
  RefreshRight,
  Setting,
  SwitchButton,
} from '@element-plus/icons-vue'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { createChromeActions } from '../session/session-actions'
import { readLocalStorage, writeLocalStorage } from '../session/storage'
import { OVERLAY_SELECTOR } from '../session/overlay'
import { useI18n } from '../i18n'
import PermissionBadges from './PermissionBadges.vue'
import ChatDrawer from './ChatDrawer.vue'
import SettingsDrawer from './SettingsDrawer.vue'

const PIN_STORAGE_KEY = 'web-client-toolbar-pinned'
const AUTO_HIDE_MS = 2400
const POPPER_SELECTOR = '.el-popper, .el-select__popper'
const EMPTY_TRIGGER_KEYS: string[] = []

const props = defineProps<{ container?: HTMLElement; panMode?: boolean }>()
const emit = defineEmits<{ 'toggle-pan': [] }>()

const store = useSessionStore()
const { t } = useI18n()
const actions = createChromeActions(remoteSession, store)

const toolbarEl = ref<HTMLElement>()
const moreButton = ref<any>(null)
const chatOpen = ref(false)
const settingsOpen = ref(false)
const overflowOpen = ref(false)
const fullscreen = ref(false)
const pinned = ref(readLocalStorage(PIN_STORAGE_KEY) === '1')
const collapsed = ref(false)

const displays = computed(() => store.displays)
const quality = computed(() => store.settings['image-quality'] || 'balanced')
const unreadLabel = computed(() => (store.chatUnread > 99 ? '99+' : String(store.chatUnread)))
const chatAriaLabel = computed(() =>
  store.chatUnread
    ? t('ChatUnread', { count: store.chatUnread }, store.chatUnread)
    : t('Chat')
)
const pinLabel = computed(() => (pinned.value ? t('UnpinControls') : t('PinControls')))
const fullscreenLabel = computed(() => (fullscreen.value ? t('ExitFullscreen') : t('Fullscreen')))
const muteLabel = computed(() => (store.audioMuted ? t('UnmuteAudio') : t('MuteAudio')))

let hideTimer: ReturnType<typeof setTimeout> | undefined
let visibilityObserver: MutationObserver | undefined
let pointerOverToolbar = false
let pointerPosition: { x: number; y: number } | null = null
let focusInsideToolbar = false
let narrowQuery: MediaQueryList | undefined

function displayLabel(display: { name?: string; width: number; height: number }, index: number): string {
  return `${display.name || t('DisplayNumber', { index: index + 1 })} · ${display.width}×${display.height}`
}

async function toggleFullscreen(): Promise<void> {
  try {
    if (document.fullscreenElement) {
      await document.exitFullscreen()
    } else {
      await props.container?.requestFullscreen()
    }
  } catch {
    // Denied by the browser (policy, iframe, or no user gesture).
  }
}

function onFullscreenChange(): void {
  fullscreen.value = !!document.fullscreenElement
}

function screenElement(): HTMLElement | null {
  const scoped = props.container?.querySelector<HTMLElement>('.session-screen')
  if (scoped) return scoped
  const shell = toolbarEl.value?.closest<HTMLElement>('.session-shell')
  return shell?.querySelector<HTMLElement>('.session-screen')
    ?? document.querySelector<HTMLElement>('.session-screen')
}

function focusScreen(): void {
  screenElement()?.focus({ preventScroll: true })
}

function focusFirstControl(): void {
  const selector =
    'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), ' +
    'textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
  toolbarEl.value?.querySelector<HTMLElement>(selector)?.focus({ preventScroll: true })
}

function isVisibleElement(el: Element): boolean {
  if (!(el instanceof HTMLElement) || !el.isConnected) return false
  const style = getComputedStyle(el)
  if (style.display === 'none' || style.visibility === 'hidden' || style.visibility === 'collapse') return false
  return el.getClientRects().length > 0
}

function hasVisible(selector: string): boolean {
  return Array.from(document.querySelectorAll(selector)).some(isVisibleElement)
}

function hasOpenPopper(): boolean {
  return hasVisible(POPPER_SELECTOR)
}

function hasOpenOverlay(): boolean {
  return hasVisible(OVERLAY_SELECTOR)
}

// Tooltip poppers do not handle Escape themselves; select and other
// interactive Element Plus poppers own Escape and must close first.
function hasOpenEscapePopper(): boolean {
  return Array.from(document.querySelectorAll<HTMLElement>('.el-select__popper, .el-popper')).some((el) => {
    if (!isVisibleElement(el)) return false
    if (el.classList.contains('el-select__popper')) return true
    return el.getAttribute('role') !== 'tooltip' && !el.querySelector('[role="tooltip"]')
  })
}

function focusIsInToolbar(): boolean {
  const active = document.activeElement
  return focusInsideToolbar || (active instanceof Node && !!toolbarEl.value?.contains(active))
}

function pointInsideToolbar(x: number, y: number): boolean {
  const rect = toolbarEl.value?.getBoundingClientRect()
  if (!rect || rect.width === 0 || rect.height === 0) return false
  return x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom
}

function pointerInsideToolbarRect(): boolean {
  return (
    !!pointerPosition &&
    !collapsed.value &&
    pointInsideToolbar(pointerPosition.x, pointerPosition.y)
  )
}

function syncPointerOverToolbarState(): boolean {
  const over = pointerInsideToolbarRect()
  if (over === pointerOverToolbar) return false
  pointerOverToolbar = over
  return true
}

function refreshPointerOverToolbar(): void {
  if (!syncPointerOverToolbarState()) return
  if (pointerOverToolbar) clearHideTimer()
  else scheduleAutoHide()
}

function trackPointer(event: PointerEvent): void {
  pointerPosition = { x: event.clientX, y: event.clientY }
  refreshPointerOverToolbar()
}

function pointerIsOverToolbar(): boolean {
  return pointerOverToolbar || (toolbarEl.value?.matches(':hover') ?? false)
}

function persistentAutoHideBlocker(): boolean {
  return (
    pinned.value ||
    collapsed.value ||
    !store.captureReady ||
    focusIsInToolbar() ||
    pointerIsOverToolbar() ||
    chatOpen.value ||
    settingsOpen.value ||
    overflowOpen.value
  )
}

function autoHideBlocked(): boolean {
  return persistentAutoHideBlocker() || hasOpenPopper() || hasOpenOverlay()
}

function stopVisibilityObserver(): void {
  visibilityObserver?.disconnect()
  visibilityObserver = undefined
}

function checkVisibilityBlocker(): void {
  if (!visibilityObserver) return
  if (persistentAutoHideBlocker()) {
    stopVisibilityObserver()
    return
  }
  if (hasOpenPopper() || hasOpenOverlay()) return
  stopVisibilityObserver()
  scheduleAutoHide()
}

// Overlay/popper visibility is DOM-driven; wait for the close transition
// without polling while a dialog or overlay stays open.
function watchVisibilityBlocker(): void {
  if (visibilityObserver) return
  visibilityObserver = new MutationObserver(checkVisibilityBlocker)
  visibilityObserver.observe(document.body, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ['style', 'class', 'hidden'],
  })
}

function clearHideTimer(): void {
  if (hideTimer !== undefined) {
    clearTimeout(hideTimer)
    hideTimer = undefined
  }
  stopVisibilityObserver()
}

function scheduleAutoHide(): void {
  clearHideTimer()
  syncPointerOverToolbarState()
  if (persistentAutoHideBlocker()) return
  if (hasOpenPopper() || hasOpenOverlay()) {
    watchVisibilityBlocker()
    return
  }
  hideTimer = setTimeout(() => {
    hideTimer = undefined
    syncPointerOverToolbarState()
    if (autoHideBlocked()) {
      if (!persistentAutoHideBlocker()) scheduleAutoHide()
      return
    }
    collapsePanel()
  }, AUTO_HIDE_MS)
}

function onToolbarPointerEnter(event: PointerEvent): void {
  trackPointer(event)
}

function onToolbarPointerLeave(event: PointerEvent): void {
  trackPointer(event)
}

function onDocumentPointerMove(event: PointerEvent): void {
  trackPointer(event)
}

function onDocumentPointerLeave(): void {
  pointerPosition = null
  refreshPointerOverToolbar()
}

function onToolbarFocusIn(): void {
  focusInsideToolbar = true
  clearHideTimer()
}

function onToolbarFocusOut(event: FocusEvent): void {
  const next = event.relatedTarget
  if (next instanceof Node && toolbarEl.value?.contains(next)) return
  focusInsideToolbar = false
  scheduleAutoHide()
}

function collapsePanel(): void {
  if (pinned.value || collapsed.value) return
  clearHideTimer()
  const active = document.activeElement
  const hadFocusInside = active instanceof Node && !!toolbarEl.value?.contains(active)
  collapsed.value = true
  syncPointerOverToolbarState()
  overflowOpen.value = false
  if (hadFocusInside) focusScreen()
}

async function onRevealClick(event: MouseEvent): Promise<void> {
  collapsed.value = false
  if (event.detail === 0) {
    await nextTick()
    focusFirstControl()
  } else {
    focusScreen()
  }
  scheduleAutoHide()
}

function togglePin(): void {
  pinned.value = !pinned.value
  writeLocalStorage(PIN_STORAGE_KEY, pinned.value ? '1' : '0')
}

function toggleOverflow(): void {
  if (overflowOpen.value) {
    closeOverflow()
    return
  }
  overflowOpen.value = true
}

function onDocumentPointerDown(event: PointerEvent): void {
  trackPointer(event)
  const target = event.target
  const inToolbar = target instanceof Node && !!toolbarEl.value?.contains(target)
  if (overflowOpen.value && !inToolbar) {
    overflowOpen.value = false
  }
  if (
    !collapsed.value &&
    !pinned.value &&
    !inToolbar &&
    target instanceof Element &&
    target.closest('.session-screen')
  ) {
    collapsePanel()
  }
}

function closeOverflow(): void {
  overflowOpen.value = false
  // Return focus to the trigger that owns aria-expanded/aria-controls.
  moreButton.value?.$el?.focus?.()
}

function onDocumentKeyDown(event: KeyboardEvent): void {
  if (event.key !== 'Escape') return
  // Browser fullscreen: leave Escape to the browser's fullscreen exit gesture.
  if (document.fullscreenElement) return
  const target = event.target
  // Dialogs and drawers own Escape while they are open; their own handlers
  // close the topmost surface (or ignore it in fullscreen).
  if (
    (target instanceof Element && target.closest(OVERLAY_SELECTOR)) ||
    hasOpenOverlay()
  ) {
    return
  }
  // Open select/other interactive poppers close through Element Plus.
  if (hasOpenEscapePopper()) return
  if (overflowOpen.value) {
    closeOverflow()
    return
  }
  if (collapsed.value) return
  const focusInToolbar =
    (target instanceof Node && !!toolbarEl.value?.contains(target)) ||
    (document.activeElement instanceof Node && !!toolbarEl.value?.contains(document.activeElement))
  if (!focusInToolbar) return
  // Prevent the Escape from being forwarded to the peer when focus moves to
  // the stage as part of closing the toolbar (or leaving it pinned open).
  event.preventDefault()
  event.stopPropagation()
  if (pinned.value) {
    focusScreen()
    return
  }
  collapsePanel()
  focusScreen()
}

watch(
  () => store.captureReady,
  (ready) => {
    if (ready) scheduleAutoHide()
    else clearHideTimer()
  }
)

watch([pinned, chatOpen, settingsOpen, overflowOpen], ([isPinned, chat, settings, overflow]) => {
  if (isPinned || chat || settings || overflow) clearHideTimer()
  else scheduleAutoHide()
})

function onNarrowQueryChange(event: MediaQueryListEvent): void {
  if (!event.matches) overflowOpen.value = false
}

onMounted(() => {
  document.addEventListener('fullscreenchange', onFullscreenChange)
  document.addEventListener('pointerdown', onDocumentPointerDown, true)
  document.addEventListener('pointermove', onDocumentPointerMove, { passive: true })
  document.addEventListener('keydown', onDocumentKeyDown, true)
  document.addEventListener('transitionend', checkVisibilityBlocker, true)
  document.addEventListener('animationend', checkVisibilityBlocker, true)
  document.documentElement.addEventListener('pointerleave', onDocumentPointerLeave)
  narrowQuery = window.matchMedia('(max-width: 767px)')
  narrowQuery.addEventListener('change', onNarrowQueryChange)
  if (store.captureReady) scheduleAutoHide()
})

onBeforeUnmount(() => {
  clearHideTimer()
  document.removeEventListener('fullscreenchange', onFullscreenChange)
  document.removeEventListener('pointerdown', onDocumentPointerDown, true)
  document.removeEventListener('pointermove', onDocumentPointerMove)
  document.removeEventListener('keydown', onDocumentKeyDown, true)
  document.removeEventListener('transitionend', checkVisibilityBlocker, true)
  document.removeEventListener('animationend', checkVisibilityBlocker, true)
  document.documentElement.removeEventListener('pointerleave', onDocumentPointerLeave)
  narrowQuery?.removeEventListener('change', onNarrowQueryChange)
  narrowQuery = undefined
})
</script>

<template>
  <!-- A labeled navigation landmark: controls keep individual tab stops
       instead of an incomplete composite toolbar keyboard model. -->
  <div class="session-chrome">
    <nav
      id="toolbar"
      ref="toolbarEl"
      class="toolbar"
      :class="{ 'toolbar--collapsed': collapsed }"
      :aria-label="t('SessionControls')"
      :aria-hidden="collapsed"
      :inert="collapsed"
      @pointerenter="onToolbarPointerEnter"
      @pointerleave="onToolbarPointerLeave"
      @focusin="onToolbarFocusIn"
      @focusout="onToolbarFocusOut"
    >
      <div class="toolbar__group toolbar__group--primary">
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="pinLabel"
          placement="bottom"
        >
          <el-button
            class="toolbar__pin"
            size="small"
            circle
            :aria-pressed="pinned"
            :aria-label="pinLabel"
            @click="togglePin"
          >
            <svg
              class="toolbar__pin-icon"
              viewBox="0 0 16 16"
              fill="none"
              stroke="currentColor"
              stroke-width="1.5"
              stroke-linecap="round"
              stroke-linejoin="round"
              aria-hidden="true"
            >
              <path d="M5.5 2.75h5l-.75 4 1.75 2H4.5l1.75-2-.75-4Z" />
              <path d="M8 8.75v4.5" />
            </svg>
          </el-button>
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('Disconnect')"
          placement="bottom"
        >
          <el-button
            size="small"
            type="danger"
            circle
            :icon="SwitchButton"
            :aria-label="t('Disconnect')"
            @click="actions.disconnect()"
          />
        </el-tooltip>
        <PermissionBadges />
        <span class="toolbar__chat-wrap">
          <el-tooltip
            :teleported="false"
            :trigger-keys="EMPTY_TRIGGER_KEYS"
            :content="t('Chat')"
            placement="bottom"
          >
            <el-button
              size="small"
              circle
              :icon="ChatDotRound"
              :aria-label="chatAriaLabel"
              @click="chatOpen = true"
            />
          </el-tooltip>
          <span v-if="store.chatUnread" class="toolbar__badge" aria-hidden="true">{{ unreadLabel }}</span>
        </span>
        <el-tooltip
          v-if="store.displayMode === 'actual'"
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('PanViewport')"
          placement="bottom"
        >
          <el-button size="small" circle :icon="panMode ? Rank : Position"
            :type="panMode ? 'primary' : undefined" :aria-pressed="!!panMode"
            :aria-label="t('PanViewport')" @click="emit('toggle-pan')" />
        </el-tooltip>
      </div>

      <div class="toolbar__spacer"></div>

      <!-- ElTooltip manages aria-expanded/aria-controls on its direct trigger,
           so wrap the More button to keep the button's own ARIA attributes. -->
      <el-tooltip
        :teleported="false"
        :trigger-keys="EMPTY_TRIGGER_KEYS"
        :content="t('MoreActions')"
        placement="bottom"
      >
        <span class="toolbar__more-wrap">
          <el-button
            ref="moreButton"
            class="toolbar__more"
            size="small"
            circle
            :icon="MoreFilled"
            :aria-label="t('MoreActions')"
            :aria-expanded="overflowOpen"
            aria-controls="toolbar-secondary"
            @click="toggleOverflow"
          />
        </span>
      </el-tooltip>

      <div
        id="toolbar-secondary"
        class="toolbar__group toolbar__group--secondary"
        :class="{ 'toolbar__group--open': overflowOpen }"
        role="group"
        :aria-label="t('MoreActions')"
      >
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('Reconnect')"
          placement="bottom"
        >
          <el-button
            size="small"
            circle
            :icon="RefreshRight"
            :aria-label="t('Reconnect')"
            @click="actions.reconnect()"
          />
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('RefreshScreen')"
          placement="bottom"
        >
          <el-button
            size="small"
            circle
            :icon="Refresh"
            :aria-label="t('RefreshScreen')"
            @click="actions.refresh()"
          />
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="fullscreenLabel"
          placement="bottom"
        >
          <el-button
            class="toolbar__action"
            size="small"
            :type="fullscreen ? 'primary' : undefined"
            :icon="fullscreen ? FullScreen : Monitor"
            :aria-label="fullscreenLabel"
            :aria-pressed="fullscreen"
            @click="toggleFullscreen"
          >
            <span class="toolbar__label">{{ fullscreenLabel }}</span>
          </el-button>
        </el-tooltip>
        <el-select
          v-if="displays.length"
          class="toolbar__select toolbar__select--display"
          size="small"
          :teleported="false"
          :model-value="store.captureConfirmed ? store.currentDisplay : undefined"
          :disabled="!displays.length || (displays.length < 2 && store.captureConfirmed)"
          :aria-label="t('Display')"
          @change="actions.selectDisplay"
        >
          <el-option
            v-for="(display, index) in displays"
            :key="index"
            :label="displayLabel(display, index)"
            :value="index"
          />
        </el-select>
        <el-select
          class="toolbar__select"
          size="small"
          :teleported="false"
          :model-value="quality"
          :aria-label="t('ImageQuality')"
          @change="actions.selectQuality"
        >
          <el-option :label="t('QualityLow')" value="low" />
          <el-option :label="t('QualityBalanced')" value="balanced" />
          <el-option :label="t('QualitySmooth')" value="smooth" />
          <el-option :label="t('QualityBest')" value="best" />
        </el-select>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('Settings')"
          placement="bottom"
        >
          <el-button
            size="small"
            circle
            :icon="Setting"
            :aria-label="t('Settings')"
            @click="settingsOpen = true"
          />
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('LockRemoteScreen')"
          placement="bottom"
        >
          <el-button
            size="small"
            circle
            :icon="Lock"
            :aria-label="t('LockRemoteScreen')"
            @click="actions.lockScreen()"
          />
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="t('CtrlAltDelHint')"
          placement="bottom"
        >
          <el-button size="small" :aria-label="t('CtrlAltDel')" @click="actions.ctrlAltDel()">
            Ctrl+Alt+Del
          </el-button>
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="store.inputBlocked ? t('UnblockRemoteInput') : t('BlockRemoteInput')"
          placement="bottom"
        >
          <el-button
            size="small"
            circle
            :type="store.inputBlocked ? 'danger' : undefined"
            :icon="store.inputBlocked ? CircleClose : CircleCheck"
            :aria-label="store.inputBlocked ? t('UnblockRemoteInput') : t('BlockRemoteInput')"
            :aria-pressed="store.inputBlocked"
            @click="actions.toggleBlockInput()"
          />
        </el-tooltip>
        <el-tooltip
          :teleported="false"
          :trigger-keys="EMPTY_TRIGGER_KEYS"
          :content="muteLabel"
          placement="bottom"
        >
          <el-button
            class="toolbar__action"
            size="small"
            :type="store.audioMuted ? 'warning' : undefined"
            :icon="store.audioMuted ? Mute : Headset"
            :aria-label="muteLabel"
            :aria-pressed="store.audioMuted"
            @click="actions.toggleMute()"
          >
            <span class="toolbar__label">{{ muteLabel }}</span>
          </el-button>
        </el-tooltip>
      </div>
    </nav>

    <button
      type="button"
      class="toolbar-reveal toolbar__reveal"
      :class="{ 'toolbar-reveal--visible': collapsed }"
      :aria-label="t('ShowControls')"
      :title="t('ShowControls')"
      aria-controls="toolbar"
      aria-expanded="false"
      :aria-hidden="!collapsed"
      :inert="!collapsed"
      @click="onRevealClick"
    >
      <span class="toolbar-reveal__bar" aria-hidden="true"></span>
    </button>

    <ChatDrawer v-model="chatOpen" :close-on-escape="!fullscreen" />
    <SettingsDrawer v-model="settingsOpen" :close-on-escape="!fullscreen" />
  </div>
</template>

<style scoped>
.session-chrome {
  position: absolute;
  inset: 0;
  z-index: 10;
  pointer-events: none;
}

.session-chrome :deep(.el-overlay) {
  pointer-events: auto;
}

.session-chrome :deep(.el-drawer) {
  pointer-events: auto;
}

.toolbar {
  position: absolute;
  z-index: 10;
  top: max(12px, env(safe-area-inset-top));
  left: 50%;
  display: flex;
  align-items: center;
  gap: 3px;
  width: max-content;
  max-width: calc(100% - 16px);
  padding: 5px;
  color: #f4f4f5;
  background: rgba(18, 18, 22, 0.62);
  -webkit-backdrop-filter: blur(12px) saturate(140%);
  backdrop-filter: blur(12px) saturate(140%);
  border: 1px solid rgba(255, 255, 255, 0.16);
  border-radius: 18px;
  box-shadow:
    0 8px 32px rgba(0, 0, 0, 0.36),
    inset 0 1px 0 rgba(255, 255, 255, 0.14);
  transform: translateX(-50%) translateY(0) scaleX(1) scaleY(1);
  transform-origin: center top;
  opacity: 1;
  visibility: visible;
  pointer-events: none;
  transition:
    opacity 0.18s ease,
    transform 0.32s cubic-bezier(0.22, 1, 0.36, 1),
    visibility 0s linear 0s;
}

.toolbar--collapsed {
  opacity: 0;
  visibility: hidden;
  pointer-events: none;
  transform: translateX(-50%) translateY(-6px) scaleX(0.16) scaleY(0.18);
  transition:
    opacity 0.18s ease 0.1s,
    transform 0.28s cubic-bezier(0.32, 0, 0.2, 1),
    visibility 0s linear 0.28s;
}

.toolbar--collapsed :deep(*) {
  pointer-events: none !important;
}

.toolbar__group,
.toolbar__more,
.toolbar :deep(.el-popper),
.toolbar :deep(.el-select__popper) {
  pointer-events: auto;
}

.toolbar__group {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
  min-width: 0;
}

.toolbar :deep(.el-button) {
  --el-button-size: 24px;
  --el-button-bg-color: transparent;
  --el-button-border-color: transparent;
  --el-button-text-color: rgba(244, 244, 245, 0.9);
  --el-button-hover-bg-color: rgba(255, 255, 255, 0.14);
  --el-button-hover-border-color: transparent;
  --el-button-hover-text-color: #fff;
  --el-button-active-bg-color: rgba(255, 255, 255, 0.2);
  --el-button-active-border-color: transparent;
  --el-button-active-text-color: #fff;
  --el-button-disabled-bg-color: transparent;
  --el-button-disabled-border-color: transparent;
  --el-button-disabled-text-color: rgba(244, 244, 245, 0.4);
  /* The flex gap owns spacing. Element Plus adds an adjacent-button margin
     that changes when non-teleported tooltip poppers are inserted/removed. */
  margin-left: 0;
  transition:
    color 0.12s ease,
    background-color 0.12s ease,
    border-color 0.12s ease,
    box-shadow 0.12s ease;
}

.toolbar :deep(.el-button.is-circle) {
  width: 24px;
  padding: 0;
}

.toolbar :deep(.el-button.toolbar__action) {
  padding: 0 9px;
  border-radius: 999px;
  font-size: 12px;
}

.toolbar__label {
  display: inline-block;
  line-height: 1;
  white-space: nowrap;
}

.toolbar :deep(.el-button:focus-visible) {
  outline: 2px solid #93c5fd;
  outline-offset: 2px;
}

.toolbar :deep(.el-button[aria-pressed='true']) {
  --el-button-bg-color: rgba(59, 130, 246, 0.28);
  --el-button-text-color: #dbeafe;
  --el-button-hover-bg-color: rgba(59, 130, 246, 0.38);
  --el-button-hover-text-color: #fff;
  --el-button-active-bg-color: rgba(59, 130, 246, 0.46);
  --el-button-active-text-color: #fff;
}

.toolbar :deep(.el-button.el-button--primary) {
  --el-button-bg-color: rgba(59, 130, 246, 0.28);
  --el-button-border-color: transparent;
  --el-button-text-color: #dbeafe;
  --el-button-hover-bg-color: rgba(59, 130, 246, 0.38);
  --el-button-hover-border-color: transparent;
  --el-button-hover-text-color: #fff;
  --el-button-active-bg-color: rgba(59, 130, 246, 0.46);
  --el-button-active-border-color: transparent;
  --el-button-active-text-color: #fff;
}

.toolbar :deep(.el-button.el-button--danger) {
  --el-button-bg-color: rgba(239, 68, 68, 0.2);
  --el-button-border-color: transparent;
  --el-button-text-color: #fecaca;
  --el-button-hover-bg-color: rgba(239, 68, 68, 0.34);
  --el-button-hover-border-color: transparent;
  --el-button-hover-text-color: #fff;
  --el-button-active-bg-color: rgba(239, 68, 68, 0.44);
  --el-button-active-border-color: transparent;
  --el-button-active-text-color: #fff;
}

.toolbar :deep(.el-button.el-button--warning) {
  --el-button-bg-color: rgba(245, 158, 11, 0.22);
  --el-button-border-color: transparent;
  --el-button-text-color: #fde68a;
  --el-button-hover-bg-color: rgba(245, 158, 11, 0.34);
  --el-button-hover-border-color: transparent;
  --el-button-hover-text-color: #fff;
  --el-button-active-bg-color: rgba(245, 158, 11, 0.44);
  --el-button-active-border-color: transparent;
  --el-button-active-text-color: #fff;
}

.toolbar__pin-icon {
  width: 15px;
  height: 15px;
  flex: none;
  transform: rotate(35deg);
  transition: transform 0.18s ease;
}

.toolbar__pin[aria-pressed='true'] .toolbar__pin-icon {
  transform: rotate(0deg);
}

.toolbar__spacer {
  flex: 1;
}

.toolbar__chat-wrap {
  position: relative;
  display: inline-flex;
}

.toolbar__badge {
  position: absolute;
  top: -6px;
  right: -6px;
  min-width: 16px;
  height: 16px;
  padding: 0 4px;
  border-radius: 999px;
  background: var(--el-color-danger, #f56c6c);
  color: #fff;
  font-size: 10px;
  font-weight: 600;
  line-height: 16px;
  text-align: center;
  pointer-events: none;
}

.toolbar__select {
  width: 136px;
}

.toolbar__select--display {
  width: 172px;
}

.toolbar :deep(.el-select__wrapper) {
  min-height: 24px;
  padding: 2px 8px;
  border-radius: 999px;
  background-color: rgba(255, 255, 255, 0.08);
  box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.14) inset;
  color: #f4f4f5;
  font-size: 12px;
  line-height: 20px;
}

.toolbar :deep(.el-select__wrapper.is-hovering:not(.is-focused)),
.toolbar :deep(.el-select__wrapper:hover) {
  background-color: rgba(255, 255, 255, 0.14);
  box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.24) inset;
}

.toolbar :deep(.el-select__wrapper.is-focused) {
  background-color: rgba(255, 255, 255, 0.14);
  box-shadow:
    0 0 0 1px #93c5fd inset,
    0 0 0 2px rgba(96, 165, 250, 0.35);
}

.toolbar :deep(.el-select__wrapper.is-disabled) {
  background-color: rgba(255, 255, 255, 0.04);
  color: rgba(244, 244, 245, 0.55);
  box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.1) inset;
}

.toolbar :deep(.el-select__selected-item) {
  color: inherit;
}

.toolbar :deep(.el-select__placeholder) {
  color: #f4f4f5;
}

.toolbar :deep(.el-select__placeholder.is-transparent) {
  color: rgba(244, 244, 245, 0.78);
}

.toolbar :deep(.el-select__wrapper.is-disabled .el-select__selected-item),
.toolbar :deep(.el-select__wrapper.is-disabled .el-select__placeholder) {
  color: rgba(244, 244, 245, 0.55);
}

.toolbar :deep(.el-select__caret) {
  color: rgba(244, 244, 245, 0.8);
}

.toolbar :deep(.el-select__input) {
  color: #f4f4f5;
}

.toolbar__more-wrap {
  display: none;
}

.toolbar__more {
  display: inline-flex;
}

.toolbar-reveal {
  position: absolute;
  z-index: 11;
  top: max(5px, env(safe-area-inset-top));
  left: 50%;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 56px;
  min-height: 24px;
  padding: 0;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: #f4f4f5;
  cursor: pointer;
  opacity: 0;
  visibility: hidden;
  pointer-events: none;
  transform: translateX(-50%);
  transition:
    opacity 0.16s ease,
    visibility 0s linear 0.16s;
}

.toolbar-reveal--visible {
  opacity: 0.82;
  visibility: visible;
  pointer-events: auto;
  transition:
    opacity 0.16s ease 0.1s,
    visibility 0s linear 0s;
}

.toolbar-reveal__bar {
  position: relative;
  display: block;
  width: 56px;
  height: 12px;
  border: 1px solid rgba(255, 255, 255, 0.26);
  border-radius: 999px;
  background-color: rgba(18, 18, 22, 0.56);
  -webkit-backdrop-filter: blur(10px) saturate(140%);
  backdrop-filter: blur(10px) saturate(140%);
  box-shadow:
    0 1px 4px rgba(0, 0, 0, 0.36),
    0 0 0 1px rgba(0, 0, 0, 0.22),
    inset 0 1px 0 rgba(255, 255, 255, 0.14);
  transition:
    background-color 0.2s ease,
    border-color 0.2s ease,
    box-shadow 0.2s ease,
    transform 0.2s ease;
}

.toolbar-reveal__bar::after {
  content: '';
  position: absolute;
  top: 50%;
  left: 50%;
  width: 32px;
  height: 3px;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.88);
  transform: translate(-50%, -50%);
  transition: background-color 0.2s ease;
}

.toolbar-reveal--visible:hover .toolbar-reveal__bar,
.toolbar-reveal--visible:focus-visible .toolbar-reveal__bar {
  background-color: rgba(16, 16, 20, 0.88);
  border-color: rgba(255, 255, 255, 0.58);
  box-shadow:
    0 3px 12px rgba(0, 0, 0, 0.46),
    0 0 0 1px rgba(0, 0, 0, 0.44),
    inset 0 1px 0 rgba(255, 255, 255, 0.24);
}

.toolbar-reveal--visible:hover .toolbar-reveal__bar::after,
.toolbar-reveal--visible:focus-visible .toolbar-reveal__bar::after {
  background: #fff;
}

.toolbar-reveal:focus-visible {
  outline: 2px solid #93c5fd;
  outline-offset: 2px;
}

@media (max-width: 1100px) {
  .toolbar {
    flex-wrap: wrap;
  }
}

@media (max-width: 767px) {
  .toolbar__spacer {
    display: none;
  }

  .toolbar__more-wrap {
    display: inline-flex;
    margin-left: auto;
    pointer-events: auto;
  }

  .toolbar__more {
    margin-left: 0;
  }

  .toolbar__group--secondary {
    display: none;
    order: 10;
    width: 100%;
    padding: 8px;
    border: 1px solid rgba(255, 255, 255, 0.14);
    border-radius: 16px;
    background: rgba(255, 255, 255, 0.06);
  }

  .toolbar__group--secondary.toolbar__group--open {
    display: flex;
  }

  .toolbar__select--display {
    width: 100%;
  }
}

@media (any-pointer: coarse), (max-width: 720px) {
  .toolbar {
    gap: 2px;
    padding: 4px;
    border-radius: 16px;
  }

  .toolbar__group {
    gap: 2px;
  }

  .toolbar :deep(.el-button) {
    --el-button-size: 40px;
    min-width: 40px;
    min-height: 40px;
    padding: 0 10px;
  }

  .toolbar :deep(.el-button.is-circle) {
    width: 40px;
    padding: 0;
  }

  .toolbar :deep(.el-button.toolbar__action) {
    width: 40px;
    padding: 0;
  }

  .toolbar__label {
    display: none;
  }

  .toolbar :deep(.el-select__wrapper) {
    min-height: 40px;
    padding: 8px 12px;
    font-size: 13px;
    line-height: 22px;
  }

  .toolbar__more-wrap {
    width: 40px;
    min-width: 40px;
  }

  .toolbar__more {
    width: 40px;
    min-width: 40px;
    padding: 0;
  }

  .toolbar-reveal {
    top: max(8px, env(safe-area-inset-top));
    min-width: 84px;
    min-height: 40px;
  }

  .toolbar-reveal__bar {
    width: 46px;
    height: 5px;
    border: 0;
    background: rgba(255, 255, 255, 0.84);
    -webkit-backdrop-filter: none;
    backdrop-filter: none;
    box-shadow:
      0 1px 4px rgba(0, 0, 0, 0.4),
      0 0 0 0.5px rgba(0, 0, 0, 0.24);
  }

  .toolbar-reveal__bar::after {
    content: none;
  }
}
</style>
