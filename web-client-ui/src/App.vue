<script setup lang="ts">
import { computed, onMounted, watch } from 'vue'
import { useSessionStore } from './store/session'
import { useI18n } from './i18n'
import { elementLocale } from './i18n/element-locale'
import ConnectScreen from './components/ConnectScreen.vue'
import SessionScreen from './components/SessionScreen.vue'
import MsgBoxDialog from './components/MsgBoxDialog.vue'
import MfaDialog from './components/MfaDialog.vue'
import { remoteSession } from './session/remote-session'
import { parseConnectHash, resolveHashConnect } from './session/connect-flow'
import { apiBase } from './api/account-login'
import { exchangeShareToken } from '@core/share'
import { fetchServerConf } from '@core/server-conf'
import { initZstd } from '@core/common'

const store = useSessionStore()
store.boot()
const { t } = useI18n()
const elLocale = computed(() => elementLocale(store.lang))

// Keep the document metadata in lockstep with the catalog language.
watch(
  () => store.lang,
  (lang) => {
    document.documentElement.lang = lang
    document.title = t('AppTitle')
  },
  { immediate: true }
)

// Child setup runs before the parent's onMounted, so the hash id must be
// written synchronously here to prefill ConnectScreen's remote-id input.
// The exchange and auto-connect decision stay in onMounted below.
const hash = window.location.hash
const initial = parseConnectHash(hash)
if (initial.id) {
  try {
    window.localStorage.setItem('remote-id', initial.id)
  } catch {
    // Storage unavailable: keep the in-memory input default.
  }
}

function accessToken(): string {
  try {
    return window.localStorage.getItem('access_token') || ''
  } catch {
    return ''
  }
}

onMounted(async () => {
  try {
    // Warm the zstd decoder before any connect can decompress a frame.
    await initZstd()
  } catch {
    // The core decompressor retries initialization on first use.
  }
  const result = await resolveHashConnect(hash, {
    exchange: (token) => exchangeShareToken(token, apiBase()),
    readRemoteId: () => {
      try {
        return window.localStorage.getItem('remote-id') || ''
      } catch {
        return ''
      }
    },
    writeRemoteId: (id) => {
      try {
        window.localStorage.setItem('remote-id', id)
      } catch {
        // Storage unavailable: nothing to prefill.
      }
    },
    stripHash: () =>
      window.history.replaceState(null, '', window.location.pathname + window.location.search),
  })
  if (result.kind === 'guest') {
    store.enterGuest(result.remoteId)
    remoteSession.connect(result.remoteId)
  } else if (result.kind === 'failed') {
    store.setConnectTab('remote')
    store.pushMsgbox({
      type: 'error',
      title: t('ShareError'),
      text: t('ShareLinkInvalid'),
    })
  }
  const token = accessToken()
  if (result.kind !== 'guest' && token) {
    fetchServerConf(token, apiBase(), { reloadOnNewPeers: false })
  }
})
</script>

<template>
  <el-config-provider :locale="elLocale">
    <div class="app" :class="{ 'app--session': store.phase === 'session' }">
      <SessionScreen v-if="store.phase === 'session'" />
      <ConnectScreen v-else />
      <MsgBoxDialog />
      <MfaDialog />
    </div>
  </el-config-provider>
</template>

<style scoped>
.app {
  min-height: 100vh;
}

.app--session {
  height: 100vh;
  overflow: hidden;
}
</style>
