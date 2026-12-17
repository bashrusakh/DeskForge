<script setup lang="ts">
// Peer/session settings. Toggles that exist on the wire go through
// Connection.toggleOption (which also persists in the peers record); local
// auto-login/OS-password values use setOption because the core keeps them
// browser-side. Read-only rows expose the decode path and current hosts.
import { computed } from 'vue'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { createChromeActions } from '../session/session-actions'
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../session/options'
import { parseDecodePath } from '../session/decode-path'
import { matchViewerResolution, resolutionKey } from '../session/display-resolution'
import type { DisplayMode } from '../session/pointer'
import { CODEC_PREFERENCE } from '@core/webcodecs'
import { useI18n } from '../i18n'

defineProps<{ modelValue: boolean; closeOnEscape?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const store = useSessionStore()
const { t } = useI18n()
const actions = createChromeActions(remoteSession, store)

const currentResolution = computed(() => store.remoteResolution ? resolutionKey(store.remoteResolution) : '')
const matchResolution = computed(() => matchViewerResolution(store.resolutionModes, store.viewerSize))
function selectResolution(key: string): void {
  const mode = store.resolutionModes.find(size => resolutionKey(size) === key)
  if (mode) actions.selectResolution(mode)
}

const quality = computed(() => store.settings['image-quality'] || 'balanced')
const codecPreference = computed(() => CODEC_PREFERENCE.includes(store.settings['codec-preference'])
  ? store.settings['codec-preference'] : 'auto')
const webCodecsRequiresHttps = !globalThis.isSecureContext


// Show every codec the core reports; the raw value stays available as a title
// so an unknown future path is never silently lost.
const decodePathLabel = computed(() => {
  const info = parseDecodePath(store.decodePath)
  if (!info) return ''
  const codecs = info.codecs.join(' + ')
  return info.kind === 'webcodecs'
    ? `${t('DecodePathWebCodecs')}: ${codecs}`
    : `${t('DecodePathOgvFallback')}: ${codecs}`
})

function flag(name: string): boolean {
  return !!store.settings[name]
}


function storedHost(name: string): string {
  try {
    return localStorage.getItem(name) || 'default'
  } catch {
    return 'unavailable'
  }
}

// 'default'/'unavailable' are internal sentinels; only the display is translated.
function hostLabel(value: string): string {
  if (value === 'default') return t('DefaultValue')
  if (value === 'unavailable') return t('Unavailable')
  return value
}

function rendezvousHost(): string {
  const custom = storedHost('custom-rendezvous-server')
  return custom === 'default' ? storedHost('rendezvous-server') : custom
}
</script>

<template>
  <el-drawer
    :model-value="modelValue"
    :title="t('SessionSettings')"
    direction="rtl"
    size="min(92vw, 380px)"
    :close-on-press-escape="closeOnEscape !== false"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <section class="settings__section">
      <h3>{{ t('Display') }}</h3>
      <div class="settings__row">
        <span>{{ t('DisplayScaling') }}</span>
        <el-select class="settings__select" :teleported="false" :model-value="store.displayMode"
          :aria-label="t('DisplayScaling')" @change="store.setDisplayMode($event as DisplayMode)">
          <el-option :label="t('DisplayFit')" value="fit" />
          <el-option :label="t('DisplayActual')" value="actual" />
        </el-select>
      </div>
      <p v-if="store.displayMode === 'actual'" class="settings__help">{{ t('DisplayActualHelp') }}</p>
      <div class="settings__row">
        <span>{{ t('RemoteResolution') }}</span>
        <span class="settings__value">{{ currentResolution || t('Unknown') }}</span>
      </div>
      <template v-if="store.canChangeResolution && currentResolution">
        <div class="settings__row">
          <span>{{ t('ChangeResolution') }}</span>
          <el-select class="settings__select" :teleported="false" :model-value="currentResolution"
            :disabled="!!store.resolutionRequest" :aria-label="t('ChangeResolution')" @change="selectResolution">
            <el-option v-if="!store.resolutionModes.some(mode => resolutionKey(mode) === currentResolution)"
              :label="currentResolution" :value="currentResolution" disabled />
            <el-option v-for="mode in store.resolutionModes" :key="resolutionKey(mode)"
              :label="resolutionKey(mode)" :value="resolutionKey(mode)" />
          </el-select>
        </div>
        <div class="settings__row">
          <span>{{ matchResolution ? resolutionKey(matchResolution) : t('Unknown') }}</span>
          <el-button :disabled="!matchResolution || !!store.resolutionRequest || resolutionKey(matchResolution) === currentResolution"
            @click="matchResolution && actions.selectResolution(matchResolution)">{{ t('MatchViewer') }}</el-button>
        </div>
        <p class="settings__help">{{ t('RemoteResolutionHelp') }}</p>
      </template>
      <p v-else class="settings__help">{{ t('ResolutionUnavailable') }}</p>
      <p v-if="store.resolutionRequest" role="status" class="settings__help">{{ t('ResolutionPending') }}</p>
      <p v-else-if="store.resolutionUnconfirmed" role="status" class="settings__help">{{ t('ResolutionUnconfirmed') }}</p>
    </section>

    <section class="settings__section">
      <h3>{{ t('RemoteOptions') }}</h3>
      <div class="settings__row">
        <span>{{ t('ImageQuality') }}</span>
        <el-select
          class="settings__select"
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
      </div>
      <p class="settings__help">{{ t('QualityProfileHelp') }}</p>
      <div class="settings__row">
        <span>{{ t('CodecPreference') }}</span>
        <el-select
          class="settings__select"
          :teleported="false"
          :model-value="codecPreference"
          :aria-label="t('CodecPreference')"
          @change="actions.selectCodec"
        >
          <el-option :label="t('CodecAuto')" value="auto" />
          <el-option v-for="codec in CODEC_PREFERENCE" :key="codec"
            :label="codec.toUpperCase()" :value="codec" :disabled="!store.availableCodecs.includes(codec)" />
        </el-select>
      </div>
      <p class="settings__help">{{ t('CodecPreferenceHelp') }}</p>
      <p v-if="webCodecsRequiresHttps" class="settings__help">{{ t('CodecSecureContext') }}</p>
      <div class="settings__row">
        <span>{{ t('QualityMonitor') }}</span>
        <el-switch
          :model-value="store.showQualityMonitor"
          :aria-label="t('QualityMonitor')"
          @update:model-value="store.showQualityMonitor = $event === true"
        />
      </div>
      <div class="settings__row">
        <span>{{ t('ShowRemoteCursor') }}</span>
        <el-switch
          :model-value="peerOptionFlag(store.settings, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT)"
          :aria-label="t('ShowRemoteCursor')"
          @change="actions.togglePeerOption('show-remote-cursor')"
        />
      </div>
      <div class="settings__row">
        <span>{{ t('PrivacyMode') }}</span>
        <el-switch
          :model-value="flag('privacy-mode')"
          :aria-label="t('PrivacyMode')"
          @change="actions.togglePeerOption('privacy-mode')"
        />
      </div>
      <div class="settings__row">
        <span>{{ t('LockAfterSessionEnd') }}</span>
        <el-switch
          :model-value="flag('lock-after-session-end')"
          :aria-label="t('LockAfterSessionEnd')"
          @change="actions.togglePeerOption('lock-after-session-end')"
        />
      </div>
    </section>

    <section class="settings__section">
      <h3>{{ t('AutoLogin') }}</h3>
      <div class="settings__row">
        <span>{{ t('AutoLogin') }}</span>
        <el-switch
          :model-value="flag('auto-login')"
          :aria-label="t('AutoLogin')"
          @change="actions.setPeerOption('auto-login', $event)"
        />
      </div>
      <el-input
        class="settings__password"
        type="password"
        show-password
        :placeholder="t('OsPassword')"
        :aria-label="t('OsPassword')"
        :model-value="store.settings['os-password'] || ''"
        @change="actions.setPeerOption('os-password', $event)"
      />
      <p class="settings__help">{{ t('AutoLoginHelp') }}</p>
    </section>

    <section class="settings__section">
      <h3>{{ t('Channels') }}</h3>
      <div class="settings__row">
        <span>{{ t('DisableRemoteAudio') }}</span>
        <el-switch
          :model-value="flag('disable-audio')"
          :aria-label="t('DisableRemoteAudio')"
          @change="actions.togglePeerOption('disable-audio')"
        />
      </div>
      <div class="settings__row">
        <span>{{ t('DisableClipboard') }}</span>
        <el-switch
          :model-value="flag('disable-clipboard')"
          :aria-label="t('DisableClipboard')"
          @change="actions.togglePeerOption('disable-clipboard')"
        />
      </div>
      <p class="settings__help">{{ t('ChannelsHelp') }}</p>
    </section>

    <section class="settings__section">
      <h3>{{ t('SessionInfo') }}</h3>
      <div class="settings__row">
        <span>{{ t('DecodePath') }}</span>
        <!-- ElTag does not type the native title attribute; the wrapper keeps
             the raw path discoverable without changing what is rendered. -->
        <span :title="store.decodePath">
          <el-tag size="small" type="info">
            {{ decodePathLabel || t('Unknown') }}
          </el-tag>
        </span>
      </div>
      <div class="settings__row">
        <span>{{ t('IncomingCodec') }}</span>
        <span class="settings__value">{{ store.qualityStatus?.codec.toUpperCase() || t('Unknown') }}</span>
      </div>
      <div class="settings__row">
        <span>{{ t('ApiServer') }}</span>
        <span class="settings__value">{{ hostLabel(storedHost('api-server')) }}</span>
      </div>
      <div class="settings__row">
        <span>{{ t('RendezvousServer') }}</span>
        <span class="settings__value">{{ hostLabel(rendezvousHost()) }}</span>
      </div>
    </section>
  </el-drawer>
</template>

<style scoped>
.settings__section {
  margin-bottom: 24px;
}

.settings__section h3 {
  margin: 0 0 10px;
  font-size: 13px;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--color-muted);
}

.settings__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  min-height: 32px;
  flex-wrap: wrap;
}

.settings__row > span:first-child { flex: 1 1 100px; min-width: 0; overflow-wrap: anywhere; }

.settings__select {
  flex: 0 1 160px;
  width: 160px;
  max-width: 55%;
  min-width: 0;
}

.settings__password {
  margin-top: 8px;
}

.settings__help {
  margin: 8px 0 0;
  color: var(--color-muted);
  font-size: 12px;
  line-height: 1.45;
}

.settings__value {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 60%;
  color: var(--color-muted);
}
</style>
