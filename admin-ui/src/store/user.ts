import { defineStore, acceptHMRUpdate } from 'pinia'
import { currentUser as current, userLogin as login, userLogout as logoutRequest } from '@/api/client'
import { getToken, setToken, removeToken, setCode, removeCode, setOidcRedirect, removeOidcRedirect } from '@/utils/auth'
import { useRouteStore } from '@/store/router'
import { useOrgStore } from '@/store/org'
import { useTagsStore } from '@/store/tags'
import { useAppStore } from '@/store/app'
import { oidcAuth, oidcQuery, verifyMFA } from '@/api/client'
import { parseOrgId, safeInternalRedirect } from '@/utils/orgContext'
import { normalizeOrgPermissions, type OrgPermission } from '@/utils/orgPermissions'
import { normalizeOrgAssignableRoles } from '@/utils/orgRoles'
import type { CurrentUser, LoginBody } from '@/types/api'

type UserState = {
  id: number
  has_local_password: boolean | null
  nickname: string
  username: string
  email: string
  token: string
  role: string
  avatar: string
  route_names: string[]
  organizations_enabled: boolean
  organization_id: number
  org_role: string
  org_permissions: OrgPermission[]
  org_assignable_roles: string[]
}

let pendingLogout: Promise<boolean> | null = null

const normalizeOrgFields = (userData: CurrentUser) => {
  const organizationsEnabled = userData.organizations_enabled === true
  return {
    organizations_enabled: organizationsEnabled,
    organization_id: parseOrgId(userData.organization_id) ?? 0,
    org_role: typeof userData.org_role === 'string' ? userData.org_role : '',
    org_permissions: organizationsEnabled ? normalizeOrgPermissions(userData.org_permissions) : [],
    org_assignable_roles: organizationsEnabled ? normalizeOrgAssignableRoles(userData.org_assignable_roles) : [],
  }
}

const principalFrom = (userData: CurrentUser) => {
  const fields = normalizeOrgFields(userData)
  return {
    role: typeof userData.role === 'string' ? userData.role : '',
    organization_id: fields.organization_id,
    org_role: fields.org_role,
    organizations_enabled: fields.organizations_enabled,
    org_permissions: fields.org_permissions,
    org_assignable_roles: fields.org_assignable_roles,
  }
}

const resetSessionStores = () => {
  useRouteStore().resetRoutes()
  useOrgStore().reset()
  useTagsStore().resetTags()
}

export const useUserStore = defineStore('user', {
  state: (): UserState => ({
    id: 0,
    has_local_password: null,
    nickname: '',
    username: '',
    email: '',
    token: '',
    role: '',
    avatar: '',
    route_names: [],
    organizations_enabled: false,
    organization_id: 0,
    org_role: '',
    org_permissions: [],
    org_assignable_roles: [],
  }),

  actions: {
    async logout (): Promise<boolean> {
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
          removeOidcRedirect()
          localStorage.removeItem('user_info')
          resetSessionStores()
          this.$reset()
          pendingLogout = null
        }
        return revoked
      })()

      return pendingLogout
    },

    saveUserData (userData: CurrentUser) {
      setToken(userData.token!)
      localStorage.setItem('user_info', JSON.stringify({ name: userData.username }))
      resetSessionStores()
      this.$reset()
      const orgFields = normalizeOrgFields(userData)
      this.$patch({
        ...userData,
        ...orgFields,
      })
      useOrgStore().applyPrincipal(principalFrom(userData))
      if (userData.route_names && userData.route_names.length) {
        useRouteStore().addRoutes(userData.route_names, {
          organizationsEnabled: orgFields.organizations_enabled,
        })
      }
    },

    async login (form: LoginBody) {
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
    async verifyMFA (challenge: string, code: string, proof?: string) {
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
      const res = await current().catch((): false => false)
      if (res) {
        useAppStore().loadConfig()
        const userData = res.data!
        setToken(userData.token!)
        resetSessionStores()
        this.$reset()
        const orgFields = normalizeOrgFields(userData)
        this.$patch({
          ...userData,
          ...orgFields,
        })
        useOrgStore().applyPrincipal(principalFrom(userData))
        useRouteStore().addRoutes(userData.route_names ?? [], {
          organizationsEnabled: orgFields.organizations_enabled,
        })
        return userData
      }
      return false
    },
    async oidc (provider: string, platform: string, browser: string, redirect?: unknown) {
      const safeRedirect = safeInternalRedirect(redirect)
      if (safeRedirect) setOidcRedirect(safeRedirect)
      else removeOidcRedirect()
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
      const res = await oidcAuth(data).catch((): false => false)
      if (res) {
        const { code, url } = res.data!
        setCode(code)
        if (provider == 'webauth') {
          window.open(url)
        } else {
          window.location.href = url
        }
      }
    },
    async query (code: string) {
      const params = { 'code': code, uuid: '' }
      let res
      try {
        res = await oidcQuery(params)
      } catch (error) {
        // Matches optional chaining on any non-null value, including primitives.
        const code = error == null ? undefined : (error as { code?: unknown }).code
        if (code === 423) throw error
        return false
      }
      if (res) {
        removeCode()
        const userData = res.data!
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
