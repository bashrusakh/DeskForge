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
          <el-alert :title="T('MFAAdminRequired')" type="info" :closable="false" />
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

      <el-form v-else-if="!disablePwd" label-position="top" class="login-form">
        <el-form-item :label="T('Username')">
          <el-input v-model="form.username" type="username" class="login-input"></el-input>
        </el-form-item>

        <el-form-item :label="T('Password')">
          <el-input v-model="form.password" type="password" @keyup.enter.native="login" show-password
                    class="login-input"></el-input>
        </el-form-item>
        <el-form-item :label="T('Captcha')" v-if="captchaCode">
          <el-input v-model="form.captcha" @keyup.enter.native="login"  class="login-input captcha-input">
            <template #append>
              <img :src="captchaCode.b64" @click="loadCaptcha" class="captcha" alt="captcha"/>
            </template>
          </el-input>
        </el-form-item>
        <el-form-item>
          <el-button :loading="loginBusy" @click="login" type="primary" class="login-button">{{ T('Login') }}</el-button>
          <el-button v-if="allowRegister" :disabled="loginBusy" @click="register" class="login-button">{{ T('Register') }}</el-button>
        </el-form-item>
      </el-form>

      <div class="divider" v-if="!mfaChallenge && options.length > 0 && !disablePwd">
        <span>{{ T('or login in with') }}</span>
      </div>

      <div v-if="!mfaChallenge" class="oidc-options">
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

<script setup>
  import { reactive, onMounted, onBeforeUnmount, ref } from 'vue'
  import { useUserStore } from '@/store/user'
  import { ElMessage } from 'element-plus'
  import { T } from '@/utils/i18n'
  import { useRoute, useRouter, onBeforeRouteLeave } from 'vue-router'
  import { loginOptions, captcha } from '@/api/login'
  import { getCode, removeCode } from '@/utils/auth'

  const oauthInfo = ref({})
  const userStore = useUserStore()
  const route = useRoute()
  const router = useRouter()
  const options = reactive([]) // 存储 OIDC 登录选项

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

  const form = reactive({
    username: '',
    password: '',
    platform: platform,
    captcha: '',
    captcha_id: ''
  })

  const captchaCode = ref('')
  const redirect = route.query?.redirect
  const mfaChallenge = ref('')
  const mfaCode = ref('')
  const mfaEnrollment = ref(null)
  const mfaRecovery = ref([])
  const mfaBusy = ref(false)
  const loginBusy = ref(false)

  const acceptLogin = (res) => {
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
    router.push({ path: redirect || '/dashboard', replace: true })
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
    if (loginBusy.value || mfaChallenge.value) return
    loginBusy.value = true
    try {
      const res = await userStore.login(form).catch(e => e)
      if (res?.token || res?.mfa_required) {
        acceptLogin(res)
      } else if (res?.code === 110) {
        await loadCaptcha()
      }
    } finally {
      loginBusy.value = false
    }
  }

  const loadCaptcha = async () => {
    const captchaRes = await captcha().catch(_ => false)
    captchaCode.value = captchaRes.data.captcha
    form.captcha_id = captchaRes.data.captcha.id
  }

  const handleOIDCLogin = async (provider) => {
    if (loginBusy.value || mfaChallenge.value) return
    loginBusy.value = true
    try {
      await userStore.oidc(provider, platform, browser)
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

  const providerImageMap = {
    google: googleImage,
    github: githubImage,
    oidc: oidcImage,
    // WebAuth: webauthImage,
    default: defaultImage,
  }

  const getProviderImage = (provider) => {
    return providerImageMap[provider.toLowerCase()] || providerImageMap.default
  }

  const allowRegister = ref(false)
  const disablePwd = ref(false)
  const loadLoginOptions = async (allowAutoOIDC = true) => {
    try {
      const res = await loginOptions().catch(_ => false)
      if (!res || !res.data) return console.error('No valid response received')
      options.splice(0, options.length, ...res.data.ops.map(name => ({ name })))
      disablePwd.value = res.data.disable_pwd
      allowRegister.value = res.data.register
      if (allowAutoOIDC && res.data.auto_oidc && res.data.ops.length === 1) {
        handleOIDCLogin(res.data.ops[0])
      }
      if (res.data.need_captcha) {
        loadCaptcha()
      }
    } catch (error) {
      console.error('Error loading login options:', error.message)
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
        if (error?.code === 423) allowAutoOIDC = false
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
  const beforeUnload = event => {
    if (!blocksEnrollmentNavigation()) return
    event.preventDefault()
    event.returnValue = ''
  }
  onBeforeRouteLeave(() => !blocksEnrollmentNavigation())
  onMounted(() => window.addEventListener('beforeunload', beforeUnload))
  onBeforeUnmount(() => window.removeEventListener('beforeunload', beforeUnload))

  const register = () => {
    router.push('/register')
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
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.05em;
  text-transform: uppercase;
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
    font-family: var(--font-mono);
    font-size: 11px;
    text-transform: uppercase;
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

.login-form {
  margin-bottom: 20px;
}

.login-input {
  width: 100%;
  .captcha{
    cursor: pointer;
    width: 150px;
  }
}
.captcha-input{
  :deep(.el-input-group__append) {
    border-radius: 5px;
    padding: 0;
    overflow: hidden;
  }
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
      border: 1px solid var(--color-border);
      background: var(--color-bg);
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
