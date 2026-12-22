<script setup lang="ts">
// Session chrome over the remote canvas. Every remote command goes through
// session-actions; mute and block-input stay local state (see the store).
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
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
import { useI18n } from '../i18n'
import PermissionBadges from './PermissionBadges.vue'
import ChatDrawer from './ChatDrawer.vue'
import SettingsDrawer from './SettingsDrawer.vue'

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

const displays = computed(() => store.displays)
const quality = computed(() => store.settings['image-quality'] || 'balanced')
const unreadLabel = computed(() => (store.chatUnread > 99 ? '99+' : String(store.chatUnread)))
const chatAriaLabel = computed(() =>
  store.chatUnread
    ? t('ChatUnread', { count: store.chatUnread }, store.chatUnread)
    : t('Chat')
)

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

function onDocumentPointerDown(event: PointerEvent): void {
  if (!overflowOpen.value) return
  if (toolbarEl.value && event.target instanceof Node && toolbarEl.value.contains(event.target)) return
  overflowOpen.value = false
}

function closeOverflow(): void {
  overflowOpen.value = false
  // Return focus to the trigger that owns aria-expanded/aria-controls.
  moreButton.value?.$el?.focus?.()
}

function onDocumentKeyDown(event: KeyboardEvent): void {
  if (!overflowOpen.value || event.key !== 'Escape') return
  // Dialogs and drawers are above the toolbar: Escape closes them first.
  if (
    event.target instanceof HTMLElement &&
    event.target.closest('.el-overlay, .el-dialog, .el-drawer, [role="dialog"]')
  ) {
    return
  }
  closeOverflow()
}

onMounted(() => {
  document.addEventListener('fullscreenchange', onFullscreenChange)
  document.addEventListener('pointerdown', onDocumentPointerDown, true)
  document.addEventListener('keydown', onDocumentKeyDown)
})

onBeforeUnmount(() => {
  document.removeEventListener('fullscreenchange', onFullscreenChange)
  document.removeEventListener('pointerdown', onDocumentPointerDown, true)
  document.removeEventListener('keydown', onDocumentKeyDown)
})
</script>

<template>
  <!-- A labeled group: controls keep individual tab stops instead of an
       incomplete composite toolbar keyboard model. -->
  <div ref="toolbarEl" class="toolbar" role="group" :aria-label="t('SessionControls')">
    <div class="toolbar__group toolbar__group--primary">
      <el-tooltip :teleported="false" :content="t('Disconnect')" placement="bottom">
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
        <el-tooltip :teleported="false" :content="t('Chat')" placement="bottom">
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
      <el-tooltip v-if="store.displayMode === 'actual'" :teleported="false" :content="t('PanViewport')" placement="bottom">
        <el-button size="small" circle :icon="panMode ? Rank : Position"
          :type="panMode ? 'primary' : undefined" :aria-pressed="!!panMode"
          :aria-label="t('PanViewport')" @click="emit('toggle-pan')" />
      </el-tooltip>
    </div>

    <div class="toolbar__spacer"></div>

    <el-tooltip :teleported="false" :content="t('MoreActions')" placement="bottom">
      <el-button
        ref="moreButton"
        class="toolbar__more"
        size="small"
        circle
        :icon="MoreFilled"
        :aria-label="t('MoreActions')"
        :aria-expanded="overflowOpen"
        aria-controls="toolbar-secondary"
        @click="overflowOpen = !overflowOpen"
      />
    </el-tooltip>

    <div
      id="toolbar-secondary"
      class="toolbar__group toolbar__group--secondary"
      :class="{ 'toolbar__group--open': overflowOpen }"
      role="group"
      :aria-label="t('MoreActions')"
    >
      <el-tooltip :teleported="false" :content="t('Reconnect')" placement="bottom">
        <el-button
          size="small"
          circle
          :icon="RefreshRight"
          :aria-label="t('Reconnect')"
          @click="actions.reconnect()"
        />
      </el-tooltip>
      <el-tooltip :teleported="false" :content="t('RefreshScreen')" placement="bottom">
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
        :content="fullscreen ? t('ExitFullscreen') : t('Fullscreen')"
        placement="bottom"
      >
        <el-button
          size="small"
          circle
          :type="fullscreen ? 'primary' : undefined"
          :icon="fullscreen ? FullScreen : Monitor"
          :aria-label="fullscreen ? t('ExitFullscreen') : t('Fullscreen')"
          :aria-pressed="fullscreen"
          @click="toggleFullscreen"
        />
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
      <el-tooltip :teleported="false" :content="t('Settings')" placement="bottom">
        <el-button
          size="small"
          circle
          :icon="Setting"
          :aria-label="t('Settings')"
          @click="settingsOpen = true"
        />
      </el-tooltip>
      <el-tooltip :teleported="false" :content="t('LockRemoteScreen')" placement="bottom">
        <el-button
          size="small"
          circle
          :icon="Lock"
          :aria-label="t('LockRemoteScreen')"
          @click="actions.lockScreen()"
        />
      </el-tooltip>
      <el-tooltip :teleported="false" :content="t('CtrlAltDelHint')" placement="bottom">
        <el-button size="small" :aria-label="t('CtrlAltDel')" @click="actions.ctrlAltDel()">
          Ctrl+Alt+Del
        </el-button>
      </el-tooltip>
      <el-tooltip
        :teleported="false"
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
        :content="store.audioMuted ? t('UnmuteAudio') : t('MuteAudio')"
        placement="bottom"
      >
        <el-button
          size="small"
          circle
          :type="store.audioMuted ? 'warning' : undefined"
          :icon="store.audioMuted ? Mute : Headset"
          :aria-label="store.audioMuted ? t('UnmuteAudio') : t('MuteAudio')"
          :aria-pressed="store.audioMuted"
          @click="actions.toggleMute()"
        />
      </el-tooltip>
    </div>

    <ChatDrawer v-model="chatOpen" :close-on-escape="!fullscreen" />
    <SettingsDrawer v-model="settingsOpen" :close-on-escape="!fullscreen" />
  </div>
</template>

<style scoped>
.toolbar {
  position: absolute;
  inset: 0 0 auto;
  z-index: 10;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  background: linear-gradient(rgb(0 0 0 / 55%), transparent);
  pointer-events: none;
}

.toolbar__group,
.toolbar__more {
  pointer-events: auto;
}

.toolbar :deep(.el-overlay) {
  pointer-events: auto;
}

.toolbar__group {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.toolbar__group :deep(.el-button) {
  /* The flex gap owns spacing. Element Plus adds an adjacent-button margin
     that changes when non-teleported tooltip poppers are inserted/removed. */
  margin-left: 0;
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

.toolbar__more {
  display: none;
}

@media (max-width: 767px) {
  .toolbar {
    flex-wrap: wrap;
  }

  .toolbar__spacer {
    display: none;
  }

  .toolbar__more {
    display: inline-flex;
    margin-left: auto;
  }

  .toolbar__group--secondary {
    display: none;
    order: 10;
    width: 100%;
    padding: 8px;
    border: 1px solid var(--color-border);
    border-radius: 10px;
    background: var(--color-surface);
  }

  .toolbar__group--secondary.toolbar__group--open {
    display: flex;
  }

  .toolbar__select--display {
    width: 100%;
  }
}
</style>
