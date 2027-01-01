<template>
  <div class="login-container">
    <theme-switch class="auth-theme" />
    <section class="auth-visual">
      <div class="visual-kicker">Remote access server</div>
      <h1>Operate your DeskForge network from one console.</h1>
      <p>Sign in to manage devices, users, security events, server controls, and custom client builds.</p>
    </section>

    <div class="login-card">
      <img src="@/assets/logo.png" alt="logo" class="login-logo"/>
      <h2>{{ T(mfaChallenge ? 'MFATitle' : 'Login') }}</h2>

      <div v-if="mfaRecovery.length" class="login-form">
        <h3>{{ T('MFARecovery') }}</h3>
        <p>{{ T('MFARecoveryNotice') }}</p>
        <el-input type="textarea" :rows="10" :model-value="mfaRecovery.join('\n')" readonly />
        <el-button type="primary" class="login-button" @click="acknowledgeEnrollment">{{ T('MFASaved') }}</el-button>
      </div>
      <el-form v-else-if="mfaChallenge" label-position="top" class="login-form" @submit.prevent="completeMFA">
        <template v-if="mfaEnrollment">
          <el-alert :title="T('MFAEnrollmentRequired')" type="info" :closable="false" />
          <p>{{ T('MFAScan') }}</p>
          <img :src="mfaEnrollment.qr" alt="TOTP QR" width="200" height="200" />
          <el-form-item :label="T('MFAManualSecret')">
            <el-input :model-value="mfaEnrollment.secret" readonly />
          </el-form-item>
        </template>
        <el-form-item :label="T('MFACode')">
          <el-input v-model="mfaCode" autocomplete="one-time-code" maxlength="64"
                    @keyup.enter="completeMFA" class="login-input" />
        </el-form-item>
        <el-form-item>
          <el-button :loading="mfaBusy" type="primary" class="login-button" @click="completeMFA">{{ T('Confirm') }}</el-button>
          <el-button :disabled="mfaBusy" class="login-button" @click="cancelMFA">{{ T('Cancel') }}</el-button>
        </el-form-item>
      </el-form>

      <template v-else>
        <el-alert
            v-if="organizationDisabled"
            class="login-alert"
            type="error"
            role="alert"
            :closable="false"
            show-icon
            :title="T('LoginOrganizationDisabled')"
        />
        <div v-if="loginOptionsState !== 'ready'" class="login-options-status" role="status">
          <p>{{ T(loginOptionsState === 'error' ? 'LoginOptionsFailed' : 'LoginOptionsLoading') }}</p>
          <el-button v-if="loginOptionsState === 'error'" :disabled="loginBusy" @click="loadLoginOptions(false)">{{ T('Retry') }}</el-button>
        </div>
        <el-form v-if="loginOptionsState !== 'ready' || !disablePwd" label-position="top" class="login-form" @submit.prevent="login" :disabled="loginBusy">
          <el-form-item :label="T('Username')">
            <el-input v-model="form.username" autocomplete="username" class="login-input" @input="clearOrganizationDisabled"></el-input>
          </el-form-item>

          <el-form-item :label="T('Password')">
            <el-input v-model="form.password" type="password" autocomplete="current-password" show-password
                      class="login-input" @input="clearOrganizationDisabled"></el-input>
          </el-form-item>
          <el-form-item :label="T('Captcha')" v-if="captchaRequired">
            <el-input v-model="form.captcha" :disabled="captchaState !== 'ready'" class="login-input" @input="clearOrganizationDisabled"/>
            <div class="captcha-actions">
              <img v-if="captchaCode" :src="captchaCode.b64" class="captcha" :alt="T('Captcha')" @error="invalidateCaptcha"/>
              <span v-if="captchaState !== 'ready'" role="status">{{ T(captchaState === 'error' ? 'LoginCaptchaFailed' : 'DashboardLoading') }}</span>
              <el-button :loading="captchaState === 'loading'" :disabled="loginBusy" @click="retryCaptcha">{{ T('LoginCaptchaRefresh') }}</el-button>
            </div>
          </el-form-item>
          <el-form-item>
            <el-button :loading="loginBusy" :disabled="captchaRequired && captchaState !== 'ready'" native-type="submit" type="primary" class="login-button">{{ T('Login') }}</el-button>
            <el-button v-if="allowRegister" :disabled="loginBusy" @click="register" class="login-button">{{ T('Register') }}</el-button>
          </el-form-item>
        </el-form>
      </template>

      <div class="divider" v-if="!mfaChallenge && loginOptionsState === 'ready' && options.length > 0 && !disablePwd">
        <span>{{ T('or login in with') }}</span>
      </div>

      <p v-if="!mfaChallenge && loginOptionsState === 'ready' && disablePwd && !options.length" role="status">{{ T('LoginNoMethods') }} <el-button @click="loadLoginOptions(false)">{{ T('Retry') }}</el-button></p>
      <div v-if="!mfaChallenge && loginOptionsState === 'ready'" class="oidc-options">
        <div v-for="(option, index) in options" :key="index" class="oidc-option">
          <el-button :disabled="loginBusy" @click="handleOIDCLogin(option.name)" class="oidc-btn">
            <img :src="getProviderImage(option.name)" alt="provider" class="oidc-icon"/>
            <span>{{ T(option.name) }}</span>
          </el-button>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
  import { reactive, onMounted, onBeforeUnmount, ref } from 'vue'
  import { useUserStore } from '@/store/user'
  import { ElMessage } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useRoute, useRouter, onBeforeRouteLeave } from 'vue-router'
  import { loginOptions, captcha } from '@/api/client'
  import { consumeOidcRedirect, getCode, removeCode } from '@/utils/auth'
  import { defaultLandingRoute, readAuthRedirect } from '@/utils/orgContext'
  import { isOrganizationDisabledLoginError, loginFailureMessage, loginPolicyMessageKey } from './loginErrors'

  interface LoginForm {
    username: string
    password: string
    platform: string
    captcha: string
    captcha_id: string
  }

  interface CaptchaChallenge {
    id: string
    b64: string
  }

  interface MfaEnrollment {
    qr?: string
    secret?: string
    proof?: string
  }

  interface LoginOptionsPayload {
    ops: string[]
    disable_pwd: boolean
    register: boolean
    need_captcha: boolean
    auto_oidc: boolean
  }

  interface LoginOutcome {
    token?: string
    mfa_required?: boolean
    challenge?: string
    enrollment?: MfaEnrollment | null
    recovery_codes?: string[]
  }

  const oauthInfo = ref({})
  const userStore = useUserStore()
  const route = useRoute()
  const router = useRouter()
  const options = reactive<Array<{ name: string }>>([]) // 存储 OIDC 登录选项

  let platform = window.navigator.platform
  if (navigator.platform.indexOf('Mac') === 0) {
    platform = 'mac'
  } else if (navigator.platform.indexOf('Win') === 0) {
    platform = 'windows'
  } else if (navigator.platform.indexOf('Linux armv') === 0) {
    platform = 'android'
  } else if (navigator.platform.indexOf('Linux') === 0) {
    platform = 'linux'
  }
  const userAgent = navigator.userAgent
  let browser = 'Unknown Browser'
  if (/chrome|crios/i.test(userAgent)) browser = 'Chrome'
  else if (/firefox|fxios/i.test(userAgent)) browser = 'Firefox'
  else if (/safari/i.test(userAgent) && !/chrome/i.test(userAgent)) browser = 'Safari'
  else if (/edg/i.test(userAgent)) browser = 'Edge'

  const form = reactive<LoginForm>({
    username: '',
    password: '',
    platform: platform,
    captcha: '',
    captcha_id: ''
  })

  const captchaCode = ref<CaptchaChallenge | null>(null)
  const captchaRequired = ref(false)
  const captchaState = ref('idle')
  let captchaGeneration = 0
  const mfaChallenge = ref('')
  const mfaCode = ref('')
  const mfaEnrollment = ref<MfaEnrollment | null>(null)
  const mfaRecovery = ref<string[]>([])
  const mfaBusy = ref(false)
  const loginBusy = ref(false)
  const organizationDisabled = ref(false)
  const clearOrganizationDisabled = () => {
    organizationDisabled.value = false
  }

  const acceptLogin = (res: LoginOutcome | undefined) => {
    if (res?.mfa_required && res.challenge) {
      mfaChallenge.value = res.challenge
      mfaEnrollment.value = res.enrollment || null
      mfaCode.value = ''
      form.password = ''
      return
    }
    if (mfaEnrollment.value && Array.isArray(res?.recovery_codes) && res.recovery_codes.length === 10 && !res.token) {
      mfaRecovery.value = res.recovery_codes
      mfaEnrollment.value = null
      mfaCode.value = ''
      return
    }
    if (!res?.token) return
    ElMessage.success(T('LoginSuccess'))
    const storedRedirect = consumeOidcRedirect()
    const explicitRedirect = readAuthRedirect(route.query) ?? storedRedirect
    const target = defaultLandingRoute({
      role: userStore.role,
      orgRole: userStore.org_role,
      organizationsEnabled: userStore.organizations_enabled,
      routeNames: userStore.route_names,
    }, explicitRedirect)
    router.push(target)
  }
  const completeMFA = async () => {
    if (mfaBusy.value || mfaRecovery.value.length || !mfaCode.value.trim() ||
        (mfaEnrollment.value && !/^\d{6}$/.test(mfaCode.value.trim()))) return
    mfaBusy.value = true
    try {
      acceptLogin(await userStore.verifyMFA(mfaChallenge.value, mfaCode.value.trim(), mfaEnrollment.value?.proof))
    } catch (_) {
      mfaCode.value = ''
    } finally {
      mfaBusy.value = false
    }
  }
  const cancelMFA = () => {
    if (mfaBusy.value || mfaRecovery.value.length) return
    mfaChallenge.value = ''
    mfaCode.value = ''
    mfaEnrollment.value = null
    return loadLoginOptions(false)
  }
  const login = async () => {
    if (loginBusy.value || mfaChallenge.value || (loginOptionsState.value === 'ready' && disablePwd.value) ||
        (captchaRequired.value && (captchaState.value !== 'ready' || !form.captcha.trim()))) return
    loginBusy.value = true
    clearOrganizationDisabled()
    try {
      const res = await userStore.login({ ...form }).catch(e => e)
      if (res?.token || res?.mfa_required) {
        acceptLogin(res)
      } else if (isOrganizationDisabledLoginError(res)) {
        organizationDisabled.value = true
        if (captchaRequired.value) await loadCaptcha()
      } else {
        const policyKey = loginPolicyMessageKey(res)
        const message = policyKey ? T(policyKey) : loginFailureMessage(res)
        if (message) ElMessage({ message, type: 'error', duration: 5 * 1000 })
        if (res?.code === 110 || captchaRequired.value) {
          captchaRequired.value = true
          await loadCaptcha()
        }
      }
    } finally {
      loginBusy.value = false
    }
  }

  const invalidateCaptcha = () => {
    captchaGeneration++
    captchaCode.value = null
    form.captcha = ''
    form.captcha_id = ''
    captchaState.value = 'error'
  }
  const loadCaptcha = async () => {
    if (captchaState.value === 'loading') return
    invalidateCaptcha()
    const generation = captchaGeneration
    captchaState.value = 'loading'
    const res = await captcha().catch(() => false) as { code?: number; data?: { captcha?: CaptchaChallenge } }
    if (generation !== captchaGeneration) return
    const challenge = res?.data?.captcha
    if (res?.code !== 0 || !challenge || typeof challenge.id !== 'string' || !challenge.id ||
        typeof challenge.b64 !== 'string' || !challenge.b64) {
      captchaState.value = 'error'
      return
    }
    captchaCode.value = challenge
    form.captcha_id = challenge.id
    captchaState.value = 'ready'
  }
  const retryCaptcha = async () => {
    if (loginBusy.value || captchaState.value === 'loading') return
    // Re-read server policy: CAPTCHA may have expired while the page was open.
    await loadLoginOptions(false)
  }

  const handleOIDCLogin = async (provider: string) => {
    if (loginBusy.value || mfaChallenge.value || loginOptionsState.value !== 'ready' || !options.some(o => o.name === provider)) return
    loginBusy.value = true
    try {
      const redirect = readAuthRedirect(route.query)
      await userStore.oidc(provider, platform, browser, redirect)
    } finally {
      loginBusy.value = false
    }
  }

  import googleImage from '@/assets/google.png'
  import githubImage from '@/assets/github.png'
  import oidcImage from '@/assets/oidc.png'
  import webauthImage from '@/assets/webauth.png'
  import defaultImage from '@/assets/oidc.png'
  import ThemeSwitch from '@/components/ui/ThemeSwitch.vue'

  const providerImageMap: Record<string, string> = {
    google: googleImage,
    github: githubImage,
    oidc: oidcImage,
    // WebAuth: webauthImage,
    default: defaultImage,
  }

  const getProviderImage = (provider: string) => {
    return providerImageMap[provider.toLowerCase()] || providerImageMap.default
  }

  const allowRegister = ref(false)
  const disablePwd = ref(false)
  const loginOptionsState = ref('idle')
  const loadLoginOptions = async (allowAutoOIDC = true) => {
    if (loginOptionsState.value === 'loading') return
    loginOptionsState.value = 'loading'
    options.splice(0)
    allowRegister.value = false
    disablePwd.value = false
    try {
      const res = await loginOptions()
      const data = res?.data as LoginOptionsPayload | undefined
      if (res?.code !== 0 || !Array.isArray(data?.ops) || !data.ops.every(name => typeof name === 'string' && name.trim()) ||
          !(['disable_pwd', 'register', 'need_captcha', 'auto_oidc'] as const).every(key => typeof data[key] === 'boolean')) {
        throw new Error('Invalid login options')
      }
      options.splice(0, options.length, ...data.ops.map(name => ({ name })))
      disablePwd.value = data.disable_pwd
      allowRegister.value = data.register
      captchaRequired.value = data.need_captcha && !data.disable_pwd
      invalidateCaptcha()
      captchaState.value = 'idle'
      if (captchaRequired.value) await loadCaptcha()
      loginOptionsState.value = 'ready'
      if (allowAutoOIDC && data.auto_oidc && data.ops.length === 1) {
        await handleOIDCLogin(data.ops[0])
      }
    } catch (_) {
      loginOptionsState.value = 'error'
    }
  }

  onMounted(async () => {
    const code = getCode()
    let allowAutoOIDC = true
    if (code) {
      // Do not race an OIDC callback exchange against a manual login.
      loginBusy.value = true
      try {
        const res = await userStore.query(code)
        if (res) {
          removeCode()
          acceptLogin(res)
          return
        }
      } catch (error) {
        // The interceptor already displays the translated lockout message.
        // Matches optional chaining on any non-null value, including primitives.
        const code = error == null ? undefined : (error as { code?: unknown }).code
        if (code === 423) allowAutoOIDC = false
      } finally {
        loginBusy.value = false
      }
      removeCode()
    }
    return loadLoginOptions(allowAutoOIDC)
  })

  const acknowledgeEnrollment = () => {
    mfaRecovery.value = []
    mfaChallenge.value = ''
    mfaCode.value = ''
    return loadLoginOptions(false)
  }
  const blocksEnrollmentNavigation = () =>
    (mfaBusy.value && !!mfaEnrollment.value) || mfaRecovery.value.length > 0
  const beforeUnload = (event: BeforeUnloadEvent) => {
    if (!blocksEnrollmentNavigation()) return
    event.preventDefault()
    event.returnValue = ''
  }
  onBeforeRouteLeave(() => !blocksEnrollmentNavigation())
  onMounted(() => window.addEventListener('beforeunload', beforeUnload))
  onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload))

  const register = () => {
    if (loginBusy.value || loginOptionsState.value !== 'ready' || !allowRegister.value) return
    const redirect = readAuthRedirect(route.query)
    router.push(redirect ? { path: '/register', query: { redirect } } : '/register')
  }
</script>

<style scoped lang="scss">
.login-container {
  position: relative;
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 420px) minmax(0, 1fr);
  gap: 34px;
  align-items: center;
  min-height: 100vh;
  padding: clamp(20px, 5vw, 64px);
  background:
    radial-gradient(circle at 18% 14%, color-mix(in srgb, var(--color-primary) 22%, transparent), transparent 28rem),
    radial-gradient(circle at 84% 78%, color-mix(in srgb, var(--color-success) 12%, transparent), transparent 24rem),
    var(--color-bg);
}

.auth-theme {
  position: absolute;
  top: 20px;
  right: 20px;
}

.auth-visual {
  max-width: 680px;
  color: var(--color-text);
}

.visual-kicker {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 16px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-weight: 600;
  line-height: var(--line-height-secondary);
  letter-spacing: 0.01em;
}

.auth-visual h1 {
  max-width: 640px;
  margin: 0;
  font-size: clamp(32px, 3.2vw, 64px);
  line-height: 0.95;
  letter-spacing: -0.06em;
}

.auth-visual p {
  max-width: 520px;
  margin: 20px 0 0;
  color: var(--color-muted);
  font-size: 16px;
  line-height: 1.7;
}

.signal-card {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 10px;
  max-width: 520px;
  margin-top: 34px;

  div {
    padding: 16px;
    border: 1px solid var(--color-border);
    border-radius: var(--radius-lg);
    background: color-mix(in srgb, var(--color-surface) 86%, transparent);
  }

  span,
  strong {
    display: block;
  }

  span {
    color: var(--color-muted);
    font-size: var(--font-size-secondary);
    line-height: var(--line-height-secondary);
  }

  strong {
    margin-top: 8px;
    color: var(--color-success);
    font-size: 18px;
  }
}

.login-card {
  grid-column: 2;
  justify-self: center;
  width: 100%;
  max-width: 420px;
  padding: 34px;
  border: 1px solid var(--color-border);
  border-radius: 24px;
  background: color-mix(in srgb, var(--color-surface) 94%, transparent);
  box-shadow: var(--shadow-card);
  text-align: center;
  backdrop-filter: blur(18px);
}

h2 {
  margin: 0 0 24px;
  color: var(--color-text);
  font-size: 24px;
  font-weight: 700;
}

.login-form,
.login-options-status {
  margin-bottom: 20px;
}

.login-alert {
  margin-bottom: var(--space-4);
  text-align: start;
}

.login-input { width: 100%; }
.captcha-actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 8px;
  .captcha { max-width: 150px; }
}

.login-button {
  width: 100%;
  height: 40px;
  margin-bottom: 20px;
  margin-left: 0;
}

.divider {
  display: flex;
  align-items: center;
  margin: 20px 0;
  font-size: 14px;
  color: var(--color-muted);

  &::before,
  &::after {
    content: '';
    flex: 1;
    height: 1px;
    background-color: var(--color-border);
  }

  &::before {
    margin-right: 10px;
  }

  &::after {
    margin-left: 10px;
  }
}

.oidc-options {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.oidc-btn {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 10px;
  width: 100%;
  height: 50px;
  background-color: var(--color-surface);
  border: 1px solid var(--color-border);
  border-radius: 4px;
  color: var(--color-text);
  font-size: 14px;
  box-shadow: 0 2px 4px var(--shadow-card);
}

.oidc-icon {
  width: 24px;
  height: 24px;
  margin-right: 10px;
}

.login-logo {
  width: 80px;
  height: 80px;
  margin: 0 auto 20px;
  display: block;
}

.el-form-item {
  ::v-deep(.el-form-item__label) {
    color: var(--color-text);
    font-weight: 600;
  }

  .el-input {
    ::v-deep(.el-input__wrapper) {
      border: 1px solid var(--color-input-border);
      background: var(--color-input-bg);
    }

    ::v-deep(input) {
      color: var(--color-text);
    }
  }
}

@media (max-width: 1280px) {
  .login-container {
    grid-template-columns: 1fr;
  }

  .auth-visual {
    display: none;
  }

  .login-card {
    grid-column: 1;
  }
}

@media (max-width: 520px) {
  .login-container {
    padding: 76px 16px 20px;
  }

  .login-card {
    padding: 24px;
  }
}
</style>
