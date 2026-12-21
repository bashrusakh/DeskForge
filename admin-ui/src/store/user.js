import { defineStore, acceptHMRUpdate } from 'pinia'
import { currentUser as current, userLogin as login, userLogout as logoutRequest } from '@/api/client'
import { getToken, setToken, removeToken, setCode, removeCode } from '@/utils/auth'
import { useRouteStore } from '@/store/router'
import { useAppStore } from '@/store/app'
import { oidcAuth, oidcQuery, verifyMFA } from '@/api/client'

let pendingLogout = null

export const useUserStore = defineStore('user', {
  state: () => ({
    id: 0,
    has_local_password: null,
    nickname: '',
    username: '',
    email: '',
    token: '',
    role: '',
    avatar: '',
    route_names: [],
  }),

  actions: {
    async logout () {
      if (pendingLogout) {
        return pendingLogout
      }

      const token = this.token || getToken()
      pendingLogout = (async () => {
        let revoked = true
        try {
          if (token) {
            await logoutRequest()
          }
        } catch (_) {
          // Local cleanup is the fallback when the server cannot revoke the session.
          revoked = false
        } finally {
          removeToken()
          removeCode()
          localStorage.removeItem('user_info')
          this.$reset()
          pendingLogout = null
        }
        return revoked
      })()

      return pendingLogout
    },

    saveUserData (userData) {
      // useAppStore().getAppConfig()
      setToken(userData.token)
      //
      localStorage.setItem('user_info', JSON.stringify({ name: userData.username }))
      this.$patch({
        ...userData,
      })
      if (userData.route_names && userData.route_names.length) {
        useRouteStore().addRoutes(userData.route_names)
      }
    },

    async login (form) {
      const res = await login(form).catch(e => e)
      if (!res.code) {
        const userData = res.data
        if (userData.mfa_required) return userData
        if (!userData.token) throw new Error('Missing access token')
        this.saveUserData(userData)
        useAppStore().loadConfig()
        return userData
      } else {
        return Promise.reject(res)
      }
    },
    async verifyMFA (challenge, code, proof) {
      const res = await verifyMFA({ challenge, code, ...(proof ? { proof } : {}) })
      // Required enrollment is not a login. Never persist its challenge or
      // recovery codes as account data; a separate full login follows.
      if (proof) {
        if (Array.isArray(res.data?.recovery_codes) && res.data.recovery_codes.length === 10 && !res.data.token) return res.data
        throw new Error('Invalid enrollment response')
      }
      if (!res.data?.token) throw new Error('Missing access token')
      this.saveUserData(res.data)
      useAppStore().loadConfig()
      return res.data
    },
    async info () {
      const res = await current().catch(_ => false)
      if (res) {
        useAppStore().loadConfig()
        const userData = res.data
        setToken(userData.token)
        this.$patch({
          ...userData,
        })
        useRouteStore().addRoutes(userData.route_names)
        return userData
      }
      return false
    },
    async oidc (provider, platform, browser) {
      // oidc data need to be implement
      const data = {
        deviceInfo: {
          name: navigator.userAgent, // 使用浏览器的 User-Agent 作为设备名
          os: platform, // 获取操作系统信息
          type: 'webadmin', // any vaule
        },
        id: `${platform}-${browser}`,
        op: provider, // 传入的 provider
        uuid: '',//crypto.randomUUID(), // 自动生成 UUID
      }
      const res = await oidcAuth(data).catch(_ => false)
      if (res) {
        const { code, url } = res.data
        setCode(code)
        if (provider == 'webauth') {
          window.open(url)
        } else {
          window.location.href = url
        }
      }
    },
    async query (code) {
      const params = { 'code': code, uuid: '' }
      const res = await oidcQuery(params).catch(error => {
        if (error?.code === 423) throw error
        return false
      })
      if (res) {
        removeCode()
        const userData = res.data
        if (userData.mfa_required) return userData
        if (!userData.token) throw new Error('Missing access token')
        this.saveUserData(userData)
        useAppStore().loadConfig()
        return userData
      }
      return false
    },
  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useUserStore, import.meta.hot))
}
