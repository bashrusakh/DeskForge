<script setup lang="ts">
// Peer/session settings. Toggles that exist on the wire go through
// Connection.toggleOption (which also persists in the peers record); local
// auto-login/OS-password values use setOption because the core keeps them
// browser-side. Read-only rows expose the decode path and current hosts.
import { computed } from 'vue'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { createChromeActions } from '../session/session-actions'
import { diagnostics } from '../session/diagnostics-controller'
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../session/options'
import { parseDecodePath } from '../session/decode-path'
import { matchViewerResolution, resolutionKey } from '../session/display-resolution'
import type { DisplayMode } from '../session/pointer'
import { CODEC_PREFERENCE, peerSupportsCodec } from '@core/webcodecs'
import { useI18n } from '../i18n'
import SettingsHint from './SettingsHint.vue'

defineProps<{ modelValue: boolean; closeOnEscape?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [boolean] }>()

const store = useSessionStore()
const { t } = useI18n()
const actions = createChromeActions(remoteSession, store)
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

function startDiagnostics(mode: 'session' | 'profile-sweep'): void {
  void diagnostics.start(mode)
}

function stopDiagnostics(): void {
  diagnostics.stop()
}

function downloadLastDiagnostics(): void {
  diagnostics.downloadLast()
}

const currentResolution = computed(() => store.remoteResolution ? resolutionKey(store.remoteResolution) : '')
const matchResolution = computed(() => matchViewerResolution(
  store.resolutionModes, store.viewerSize, store.peerInfo?.platform, store.activeDisplay?.scale
))
function selectResolution(key: string): void {
  const mode = store.resolutionModes.find(size => resolutionKey(size) === key)
  if (mode) actions.selectResolution(mode)
}

const qualityLabel = computed(() => {
  switch (store.settings['image-quality']) {
    case 'low': return t('QualityLow')
    case 'smooth': return t('QualitySmooth')
    case 'best': return t('QualityBest')
    default: return t('QualityBalanced')
  }
})
const codecPreference = computed(() => {
  const value = store.settings['codec-preference']
  return CODEC_PREFERENCE.includes(value) && peerSupportsCodec(store.peerInfo?.encoding, value)
    ? value : 'auto'
})
function codecEnabled(codec: string): boolean {
  return store.availableCodecs.includes(codec) && peerSupportsCodec(store.peerInfo?.encoding, codec)
}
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

// Guest sessions never persist peer options in this browser (the core skips
// setPeer when guest), so hints that mention saved settings need a qualifier.
function helpText(key: string): string {
  return store.guest ? `${t(key)} ${t('GuestNotSaved')}` : t(key)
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
      <div class="settings__list">
        <div class="settings__row">
          <span class="settings__label">
            {{ t('DisplayScaling') }}
            <SettingsHint v-if="store.displayMode === 'actual'" :label="t('DisplayScaling')"
              :text="t('DisplayActualHelp')" />
          </span>
          <el-select class="settings__select" :teleported="false" :model-value="store.displayMode"
            :aria-label="t('DisplayScaling')" @change="store.setDisplayMode($event as DisplayMode)">
            <el-option :label="t('DisplayFit')" value="fit" />
            <el-option :label="t('DisplayActual')" value="actual" />
          </el-select>
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('RemoteResolution') }}</span>
          <span class="settings__value">{{ currentResolution || t('Unknown') }}</span>
        </div>
        <template v-if="store.canChangeResolution && currentResolution">
          <div class="settings__row">
            <span class="settings__label">
              {{ t('ChangeResolution') }}
              <SettingsHint :label="t('ChangeResolution')" :text="t('RemoteResolutionHelp')" />
            </span>
            <el-select class="settings__select" :teleported="false" :model-value="currentResolution"
              :disabled="!!store.resolutionRequest" :aria-label="t('ChangeResolution')" @change="selectResolution">
              <el-option v-if="!store.resolutionModes.some(mode => resolutionKey(mode) === currentResolution)"
                :label="currentResolution" :value="currentResolution" disabled />
              <el-option v-for="mode in store.resolutionModes" :key="resolutionKey(mode)"
                :label="resolutionKey(mode)" :value="resolutionKey(mode)" />
            </el-select>
          </div>
          <div class="settings__row">
            <span class="settings__label">{{ t('FitToWindow') }}</span>
            <span class="settings__value">{{ matchResolution ? resolutionKey(matchResolution) : t('Unknown') }}</span>
            <el-button :disabled="!matchResolution || !!store.resolutionRequest || resolutionKey(matchResolution) === currentResolution"
              @click="matchResolution && actions.selectResolution(matchResolution)">{{ t('MatchViewer') }}</el-button>
          </div>
        </template>
        <p v-else class="settings__help">{{ t('ResolutionUnavailable') }}</p>
        <p v-if="store.resolutionRequest" role="status" class="settings__help">{{ t('ResolutionPending', { size: resolutionKey(store.resolutionRequest) }) }}</p>
        <p v-else-if="store.unconfirmedResolution" role="status" class="settings__help">{{ t('ResolutionUnconfirmed', { size: resolutionKey(store.unconfirmedResolution) }) }}</p>
      </div>
    </section>

    <section class="settings__section">
      <h3>{{ t('RemoteOptions') }}</h3>
      <div class="settings__list">
        <div class="settings__row">
          <span class="settings__label">
            {{ t('ImageQuality') }}
            <SettingsHint :label="t('ImageQuality')" :text="helpText('QualityProfileHelp')" />
          </span>
          <span class="settings__value">{{ qualityLabel }}</span>
        </div>
        <div class="settings__row">
          <span class="settings__label">
            {{ t('CodecPreference') }}
            <SettingsHint :label="t('CodecPreference')" :text="helpText('CodecPreferenceHelp')" />
          </span>
          <el-select
            class="settings__select"
            :teleported="false"
            :model-value="codecPreference"
            :aria-label="t('CodecPreference')"
            @change="actions.selectCodec"
          >
            <el-option :label="t('CodecAuto')" value="auto" />
            <el-option v-for="codec in CODEC_PREFERENCE" :key="codec"
              :label="codec.toUpperCase()" :value="codec" :disabled="!codecEnabled(codec)" />
          </el-select>
        </div>
        <p v-if="webCodecsRequiresHttps" class="settings__help">{{ t('CodecSecureContext') }}</p>
        <div class="settings__row">
          <span class="settings__label">{{ t('QualityMonitor') }}</span>
          <el-switch
            :model-value="store.showQualityMonitor"
            :aria-label="t('QualityMonitor')"
            @update:model-value="store.showQualityMonitor = $event === true"
          />
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('ShowRemoteCursor') }}</span>
          <el-switch
            :model-value="peerOptionFlag(store.settings, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT)"
            :aria-label="t('ShowRemoteCursor')"
            @change="actions.togglePeerOption('show-remote-cursor')"
          />
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('PrivacyMode') }}</span>
          <el-switch
            :model-value="flag('privacy-mode')"
            :aria-label="t('PrivacyMode')"
            @change="actions.togglePeerOption('privacy-mode')"
          />
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('LockAfterSessionEnd') }}</span>
          <el-switch
            :model-value="flag('lock-after-session-end')"
            :aria-label="t('LockAfterSessionEnd')"
            @change="actions.togglePeerOption('lock-after-session-end')"
          />
        </div>
      </div>
    </section>

    <section class="settings__section">
      <h3>{{ t('AutoLogin') }}</h3>
      <div class="settings__list">
        <div class="settings__row">
          <span class="settings__label">
            {{ t('AutoLogin') }}
            <SettingsHint :label="t('AutoLogin')" :text="helpText('AutoLoginHelp')" />
          </span>
          <el-switch
            :model-value="flag('auto-login')"
            :aria-label="t('AutoLogin')"
            @change="actions.setPeerOption('auto-login', $event)"
          />
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('OsPassword') }}</span>
          <el-input
            class="settings__password"
            type="password"
            show-password
            :aria-label="t('OsPassword')"
            :model-value="store.settings['os-password'] || ''"
            @change="actions.setPeerOption('os-password', $event)"
          />
        </div>
      </div>
    </section>

    <section class="settings__section">
      <h3>
        {{ t('Channels') }}
        <SettingsHint :label="t('Channels')" :text="helpText('ChannelsHelp')" />
      </h3>
      <div class="settings__list">
        <div class="settings__row">
          <span class="settings__label">{{ t('DisableRemoteAudio') }}</span>
          <el-switch
            :model-value="flag('disable-audio')"
            :aria-label="t('DisableRemoteAudio')"
            @change="actions.togglePeerOption('disable-audio')"
          />
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('DisableClipboard') }}</span>
          <el-switch
            :model-value="flag('disable-clipboard')"
            :aria-label="t('DisableClipboard')"
            @change="actions.togglePeerOption('disable-clipboard')"
          />
        </div>
      </div>
    </section>

    <section class="settings__section">
      <h3>{{ t('Diagnostics') }}</h3>
      <div class="settings__list">
        <p class="settings__help">{{ t('DiagnosticsPrivacy') }}</p>
        <div class="settings__row">
          <span class="settings__label">{{ t('DiagnosticsSessionLabel') }}</span>
          <el-button :disabled="diagnosticsState.active" @click="startDiagnostics('session')">
            {{ t('DiagnosticsRecord60') }}
          </el-button>
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('DiagnosticsProfileSweepLabel') }}</span>
          <el-button :disabled="diagnosticsState.active" @click="startDiagnostics('profile-sweep')">
            {{ t('DiagnosticsTestProfiles') }}
          </el-button>
        </div>
        <div v-if="diagnosticsState.active" class="settings__row">
          <span class="settings__label">{{ diagnosticsStatus }}</span>
          <el-button type="primary" @click="stopDiagnostics">{{ t('DiagnosticsStopDownload') }}</el-button>
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('DiagnosticsLastReport') }}</span>
          <el-button :disabled="!diagnosticsState.hasLastReport" @click="downloadLastDiagnostics">
            {{ t('DiagnosticsDownloadLast') }}
          </el-button>
        </div>
      </div>
    </section>

    <section class="settings__section">
      <h3>{{ t('SessionInfo') }}</h3>
      <div class="settings__list">
        <div class="settings__row">
          <span class="settings__label">
            {{ t('DecodePath') }}
            <SettingsHint :label="t('DecodePath')" :text="store.decodePath || t('Unknown')" />
          </span>
          <el-tag size="small" type="info">
            {{ decodePathLabel || t('Unknown') }}
          </el-tag>
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('IncomingCodec') }}</span>
          <span class="settings__value">{{ store.qualityStatus?.codec.toUpperCase() || t('Unknown') }}</span>
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('ApiServer') }}</span>
          <span class="settings__value">{{ hostLabel(storedHost('api-server')) }}</span>
        </div>
        <div class="settings__row">
          <span class="settings__label">{{ t('RendezvousServer') }}</span>
          <span class="settings__value">{{ hostLabel(rendezvousHost()) }}</span>
        </div>
      </div>
    </section>
  </el-drawer>
</template>

<style scoped>
.settings__section {
  margin-bottom: 24px;
}

.settings__section h3 {
  display: flex;
  align-items: center;
  gap: 4px;
  margin: 0 0 8px;
  font-size: 13px;
  text-transform: uppercase;
  letter-spacing: 0.04em;
  color: var(--color-muted);
}

.settings__list {
  display: flex;
  flex-direction: column;
}

.settings__list > * + *:not(.settings__help) {
  border-top: 1px solid var(--color-border);
}

.settings__row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 12px;
  min-height: 36px;
  padding: 6px 0;
}

.settings__label {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  overflow-wrap: anywhere;
}

.settings__select {
  flex: 0 1 160px;
  width: 160px;
  max-width: 100%;
  min-width: 0;
}

.settings__password {
  flex: 0 1 200px;
  width: 200px;
  max-width: 100%;
}

.settings__help {
  margin: 0;
  padding: 8px 0;
  color: var(--color-muted);
  font-size: 12px;
  line-height: 1.45;
}

.settings__value {
  min-width: 0;
  max-width: 100%;
  color: var(--color-muted);
  overflow-wrap: anywhere;
}
</style>
