<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import type { TabPaneName } from 'element-plus'
import { useSessionStore } from '../store/session'
import { remoteSession } from '../session/remote-session'
import { getPeers } from '@core/peers-store'
import { login, logout } from '../api/account-login'
import { readLocalStorage, writeLocalStorage } from '../session/storage'
import { useI18n } from '../i18n'
import type { Lang } from '../i18n/lang'

const store = useSessionStore()
const { t } = useI18n()
// Guarded: a blocked-storage context must still mount the connect screen.
const remoteId = ref(readLocalStorage('remote-id') || '')
const remoteInput = ref<any>(null)
const connecting = computed(() => store.connecting)
// A dialog already reports the connecting state (spinner, text, Cancel);
// the inline notice would only duplicate it behind the modal.
const showConnecting = computed(() => connecting.value && !store.msgbox)
const username = ref('')
const password = ref('')
const loginBusy = ref(false)
const loginError = ref('')

// ElTabs models the active pane as TabPaneName (string | number); the store
// keeps the narrower pane names, so the setter ignores anything else.
const activeTab = computed<TabPaneName>({
  get: () => store.connectTab,
  set: (value) => {
    if (value === 'remote' || value === 'account') store.setConnectTab(value)
  },
})

const lang = computed({
  get: () => store.lang,
  set: (value: Lang) => store.setLang(value),
})

// Autonyms stay in their own language so a user who cannot read the current
// UI language can still find theirs.
const languageOptions = computed(() => [
  { value: 'en' as Lang, label: t('LanguageEnglish') },
  { value: 'ru' as Lang, label: t('LanguageRussian') },
  { value: 'zh' as Lang, label: t('LanguageChinese') },
])

const recent = computed(() => {
  void store.peersVersion
  return Object.entries(getPeers())
    .filter(([id, peer]) => !!id && !!peer.info)
    .sort((a, b) => (b[1].tm || 0) - (a[1].tm || 0))
    .slice(0, 8)
    .map(([id, peer]) => ({ id, label: peer.info?.hostname || peer.info?.username || id }))
})

// Peers fetched by the silent server-config refresh land asynchronously, so
// recompute the list whenever the Remote ID tab becomes visible again.
watch(activeTab, (tab) => {
  if (tab === 'remote') store.forgetPeer()
})

// A verified MFA code signs in from the dialog; drop the held password then
// (cancel keeps it so the user can retry without retyping).
watch(
  () => store.user,
  (user) => {
    if (user) password.value = ''
  }
)

function connect(id = remoteId.value): void {
  if (connecting.value) return
  const target = id.trim()
  if (!target) return
  remoteId.value = target
  writeLocalStorage('remote-id', target)
  remoteSession.connect(target)
}

function cancelConnect(): void {
  remoteSession.close()
  // The cancel control disappears with the connecting phase; return focus
  // to the ID input instead of dropping it to the document body.
  void nextTick(() => remoteInput.value?.focus())
}

// Element Plus types the keydown emit but not keyup (a native event it lets
// through), so the Enter handler lives on the native row. The button also
// activates on Enter keydown, hence the input-only guard to avoid connecting
// twice.
function onRemoteEnter(e: KeyboardEvent): void {
  if (e.target instanceof HTMLInputElement) connect()
}

function remove(id: string): void {
  remoteSession.removePeer(id)
}

async function submitLogin(): Promise<void> {
  const name = username.value.trim()
  if (!name || !password.value || loginBusy.value) return
  loginBusy.value = true
  loginError.value = ''
  const result = await login(name, password.value)
  loginBusy.value = false
  if (result.kind === 'session') {
    password.value = ''
    store.signedIn(result.session.user)
    store.leaveGuest()
    store.forgetPeer()
  } else if (result.kind === 'challenge') {
    // The challenge secret stays in account-login.ts memory; the store only
    // tracks the dialog. Keep the password for a cancel-and-retry.
    store.openMfa()
  } else {
    loginError.value = result.message
  }
}

async function submitLogout(): Promise<void> {
  await logout()
  store.signedOut()
}
</script>

<template>
  <main class="connect">
    <section class="connect__card">
      <h1>{{ t('AppTitle') }}</h1>
      <el-alert
        v-if="store.guest"
        class="connect__guest"
        type="info"
        :title="t('GuestSession')"
        :description="t('GuestSessionDescription', { id: store.guest.remoteId })"
        closable
        @close="store.leaveGuest()"
      />
      <el-tabs v-model="activeTab">
        <el-tab-pane :label="t('RemoteId')" name="remote">
          <div class="connect__notice">
            <p class="connect__hint" :class="{ 'connect__hint--hidden': connecting }">
              {{ t('RemoteIdHint') }}
            </p>
            <div class="connect__status">
              <span class="connect__status-live" role="status" aria-live="polite" aria-atomic="true">
                <template v-if="showConnecting">
                  <span class="connect__spinner" aria-hidden="true"></span>
                  <span class="connect__status-text">{{ t('ConnectingTo', { id: store.remoteId }) }}</span>
                </template>
              </span>
              <el-button
                v-if="showConnecting"
                class="connect__cancel"
                link
                size="small"
                @click="cancelConnect"
              >
                {{ t('Cancel') }}
              </el-button>
            </div>
          </div>
          <div class="connect__row" @keyup.enter="onRemoteEnter">
            <el-input
              ref="remoteInput"
              v-model="remoteId"
              :placeholder="t('RemoteId')"
              :aria-label="t('RemoteId')"
            />
            <el-button
              class="connect__submit"
              type="primary"
              :aria-disabled="connecting"
              @click="connect()"
            >
              {{ t('Connect') }}
            </el-button>
          </div>
          <div v-if="recent.length" class="connect__recent">
            <h2>{{ t('Recent') }}</h2>
            <div v-for="peer in recent" :key="peer.id" class="connect__peer">
              <el-button
                class="connect__peer-open"
                text
                :aria-disabled="connecting"
                @click="connect(peer.id)"
              >
                {{ peer.label }} · {{ peer.id }}
              </el-button>
              <el-button class="connect__peer-remove" text type="danger" @click="remove(peer.id)">
                {{ t('Remove') }}
              </el-button>
            </div>
          </div>
        </el-tab-pane>
        <el-tab-pane :label="t('Account')" name="account">
          <template v-if="store.user">
            <div class="connect__account">
              <el-tag type="success" size="large">{{ store.user.name || t('SignedIn') }}</el-tag>
              <el-button @click="submitLogout">{{ t('SignOut') }}</el-button>
            </div>
          </template>
          <template v-else>
            <p class="connect__hint">{{ t('AccountHint') }}</p>
            <div class="connect__field">
              <el-input v-model="username" :placeholder="t('Username')" :aria-label="t('Username')" />
            </div>
            <div class="connect__field" @keyup.enter="submitLogin">
              <el-input
                v-model="password"
                type="password"
                show-password
                :placeholder="t('Password')"
                :aria-label="t('Password')"
              />
            </div>
            <p v-if="loginError" class="connect__error" role="alert">{{ loginError }}</p>
            <el-button type="primary" :loading="loginBusy" @click="submitLogin">
              {{ t('SignIn') }}
            </el-button>
          </template>
        </el-tab-pane>
      </el-tabs>
      <footer class="connect__footer">
        <el-select
          v-model="lang"
          class="connect__lang"
          size="small"
          :aria-label="t('Language')"
        >
          <el-option
            v-for="option in languageOptions"
            :key="option.value"
            :label="option.label"
            :value="option.value"
          />
        </el-select>
      </footer>
    </section>
  </main>
</template>

<style scoped>
.connect {
  min-height: 100vh;
  display: grid;
  place-items: center;
  padding: 24px;
}

.connect__card {
  width: min(92vw, 440px);
  padding: 32px;
  border: 1px solid var(--color-border);
  border-radius: 12px;
  background: var(--color-surface);
}

.connect__card h1 {
  margin: 0 0 8px;
  font-size: 22px;
}

.connect__guest {
  margin: 12px 0;
}

.connect__hint {
  margin: 0 0 16px;
  color: var(--color-muted);
}

/* The hint keeps its box while connecting and the status is drawn over it,
   so a short status does not move the card; a taller one still grows the row. */
.connect__notice {
  display: grid;
}

.connect__notice > * {
  grid-area: 1 / 1;
}

.connect__hint--hidden {
  visibility: hidden;
}

.connect__status {
  display: flex;
  align-items: center;
  gap: 8px;
  align-self: start;
  min-width: 0;
  color: var(--color-text);
}

.connect__status-live {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  flex: 1 1 auto;
  min-width: 0;
}

/* A long ID or a long locale string wraps inside the card instead of
   running under the Cancel control or past the card edge. */
.connect__status-text {
  min-width: 0;
  overflow-wrap: anywhere;
}

.connect__cancel {
  flex: none;
}

.connect__spinner {
  flex: none;
  width: 14px;
  height: 14px;
  border: 2px solid var(--color-muted);
  border-top-color: var(--color-primary);
  border-radius: 50%;
  animation: connect-spin 0.8s linear infinite;
}

/* Busy controls stay focusable: native disabled drops keyboard focus to the
   body, leaving the next dialog no meaningful element to return to. The
   connect guard prevents repeat submissions instead. */
.connect__submit[aria-disabled='true'],
.connect__peer-open[aria-disabled='true'] {
  opacity: 0.6;
  cursor: not-allowed;
}

@keyframes connect-spin {
  to {
    transform: rotate(360deg);
  }
}

.connect__row {
  display: flex;
  gap: 8px;
}

.connect__row .el-input {
  min-width: 0;
}

.connect__footer {
  display: flex;
  justify-content: flex-end;
  margin-top: 16px;
}

.connect__lang {
  width: 132px;
}

.connect__field {
  margin: 0 0 12px;
}

.connect__recent {
  margin-top: 24px;
}

.connect__recent h2 {
  margin: 0 0 8px;
  font-size: 14px;
  color: var(--color-muted);
  font-weight: 600;
}

.connect__peer {
  display: flex;
  align-items: center;
  gap: 4px;
  margin: 0 0 6px;
}

.connect__peer-open {
  flex: 1;
  min-width: 0;
  justify-content: flex-start;
  overflow: hidden;
  text-overflow: ellipsis;
}

.connect__peer-remove {
  flex: none;
}

.connect__account {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.connect__error {
  margin: 0 0 12px;
  color: var(--el-color-danger, #f56c6c);
}

/* 320px sanity: keep the card inside the viewport and let the ID row wrap. */
@media (max-width: 380px) {
  .connect {
    padding: 12px;
  }

  .connect__card {
    width: 100%;
    padding: 20px 16px;
  }

  .connect__row {
    flex-wrap: wrap;
  }

  .connect__row .el-button {
    width: 100%;
  }
}
</style>
