import { defineStore, acceptHMRUpdate } from 'pinia'
import { parseOrgId, type OrgContextState } from '../utils/orgContext'
import { useTagsStore } from './tags'
import type { Organization, OrgDashboardStats, OrgLicenseStatus } from '../types/api'

export interface OrgPrincipal {
  organizations_enabled?: unknown
  organization_id?: unknown
  org_role?: unknown
  role?: unknown
}

interface OrgState {
  organizationsEnabled: boolean
  role: string
  organizationId: number
  orgRole: string
  selectedOrgId: number | null
  currentOrg: Organization | null
  contextState: OrgContextState
  contextError: string
  contextEpoch: number
  organizations: Organization[]
  organizationsLoading: boolean
  organizationsError: string
  organizationsLoaded: boolean
  organizationsStale: boolean
  dashboard: OrgDashboardStats | null
  dashboardLoading: boolean
  dashboardError: string
  dashboardLoadedAt: number
  dashboardStale: boolean
  license: OrgLicenseStatus | null
  licenseLoading: boolean
  licenseError: string
  licenseLoadedAt: number
  licenseStale: boolean
}

const initialState = (): OrgState => ({
  organizationsEnabled: false,
  role: '',
  organizationId: 0,
  orgRole: '',
  selectedOrgId: null,
  currentOrg: null,
  contextState: 'idle',
  contextError: '',
  contextEpoch: 0,
  organizations: [],
  organizationsLoading: false,
  organizationsError: '',
  organizationsLoaded: false,
  organizationsStale: false,
  dashboard: null,
  dashboardLoading: false,
  dashboardError: '',
  dashboardLoadedAt: 0,
  dashboardStale: false,
  license: null,
  licenseLoading: false,
  licenseError: '',
  licenseLoadedAt: 0,
  licenseStale: false,
})

const normalizePrincipal = (principal: OrgPrincipal) => ({
  organizationsEnabled: principal.organizations_enabled === true,
  role: typeof principal.role === 'string' ? principal.role : '',
  organizationId: parseOrgId(principal.organization_id) ?? 0,
  orgRole: typeof principal.org_role === 'string' ? principal.org_role : '',
})

export const useOrgStore = defineStore('org', {
  state: (): OrgState => initialState(),

  getters: {
    isGlobalAdmin: (state): boolean =>
      state.organizationsEnabled && state.role === 'admin',
    isOrgAdmin: (state): boolean =>
      state.organizationsEnabled && state.role === 'self-service' && state.orgRole === 'org_admin',
    contextOrgId: (state): number | null => {
      if (!state.organizationsEnabled) return null
      if (state.role === 'admin') return parseOrgId(state.selectedOrgId)
      if (state.role === 'self-service' && state.orgRole === 'org_admin') {
        return parseOrgId(state.organizationId)
      }
      return null
    },
    // Only a global administrator sends org_id; org_admin addresses the
    // persisted own organization and never sends a query selection.
    requestOrgId: (state): number | null => {
      if (!(state.organizationsEnabled && state.role === 'admin')) return null
      return parseOrgId(state.selectedOrgId)
    },
    // Informational derivation only. The server rejects expired mutations with
    // 402; cached state must not pre-disable controls as authoritative policy.
    mutationBlockedByLicense: (state): boolean =>
      state.license?.enforced === true && state.license?.state === 'expired',
    enabledOrganizations: (state): Organization[] =>
      state.organizations.filter(org => org.status === 1 && parseOrgId(org.id) !== null),
  },

  actions: {
    applyPrincipal (principal: OrgPrincipal) {
      const next = normalizePrincipal(principal)
      const previous = {
        organizationsEnabled: this.organizationsEnabled,
        role: this.role,
        organizationId: this.organizationId,
        orgRole: this.orgRole,
      }
      const hadPrincipal = previous.role !== '' || previous.organizationId !== 0 ||
        previous.orgRole !== '' || previous.organizationsEnabled
      const identityChanged = hadPrincipal && (
        previous.organizationsEnabled !== next.organizationsEnabled ||
        previous.role !== next.role ||
        previous.organizationId !== next.organizationId ||
        previous.orgRole !== next.orgRole
      )
      if (identityChanged) {
        const nextEpoch = this.contextEpoch + 1
        this.$patch({ ...initialState(), ...next, contextEpoch: nextEpoch })
        this.contextState = 'idle'
        useTagsStore().resetTags()
      } else {
        this.$patch(next)
      }
      if (next.organizationsEnabled && next.role === 'self-service' &&
          next.orgRole === 'org_admin' && next.organizationId > 0) {
        this.selectedOrgId = next.organizationId
      } else if (!(next.organizationsEnabled && next.role === 'admin')) {
        this.selectedOrgId = null
      }
    },

    setSelectedOrgId (orgId: unknown) {
      this.selectedOrgId = parseOrgId(orgId)
    },

    // Changes the active organization. A real change clears org-specific
    // caches, tags and context epoch before any new org data is loaded.
    setSelection (orgId: unknown): boolean {
      const next = parseOrgId(orgId)
      if (next === this.selectedOrgId) return false
      this.clearOrgCaches()
      this.selectedOrgId = next
      this.contextEpoch += 1
      this.contextState = 'idle'
      this.contextError = ''
      useTagsStore().clearOrgTags()
      return true
    },

    setCurrentOrg (org: Organization | null) {
      this.currentOrg = org
    },
    setContextState (state: OrgContextState) {
      this.contextState = state
    },
    setContextError (error: string) {
      this.contextError = error
    },
    setContextEpoch (epoch: number) {
      this.contextEpoch = epoch
    },
    bumpContextEpoch () {
      this.contextEpoch += 1
    },

    setOrganizations (organizations: Organization[]) {
      this.organizations = organizations
      this.organizationsLoaded = true
    },
    setOrganizationsLoading (loading: boolean) {
      this.organizationsLoading = loading
    },
    setOrganizationsError (error: string) {
      this.organizationsError = error
    },
    setOrganizationsStale (stale: boolean) {
      this.organizationsStale = stale
    },
    clearOrganizations () {
      this.organizations = []
      this.organizationsLoading = false
      this.organizationsError = ''
      this.organizationsLoaded = false
      this.organizationsStale = false
    },

    // Reconciles one organization returned by a global management mutation.
    // Returns true when an active selection was cleared because the selected
    // organization is no longer enabled.
    applyOrganizationSnapshot (org: Organization): boolean {
      const id = parseOrgId(org.id)
      if (id === null) return false
      const index = this.organizations.findIndex(entry => parseOrgId(entry.id) === id)
      if (index >= 0) this.organizations.splice(index, 1, org)
      else this.organizations.push(org)
      const selected = this.selectedOrgId === id || parseOrgId(this.currentOrg?.id) === id
      if (!selected) return false
      if (org.status !== 1) return this.clearOrganizationSelection()
      this.currentOrg = { ...(this.currentOrg ?? {}), ...org }
      return false
    },

    removeOrganization (orgId: unknown): boolean {
      const id = parseOrgId(orgId)
      if (id === null) return false
      this.organizations = this.organizations.filter(entry => parseOrgId(entry.id) !== id)
      if (this.selectedOrgId !== id && parseOrgId(this.currentOrg?.id) !== id) return false
      return this.clearOrganizationSelection()
    },

    clearOrganizationSelection (): boolean {
      if (this.selectedOrgId === null && this.currentOrg === null) return false
      if (this.selectedOrgId !== null) {
        this.setSelection(null)
        return true
      }
      this.clearOrgCaches()
      this.contextEpoch += 1
      this.contextState = 'idle'
      this.contextError = ''
      useTagsStore().clearOrgTags()
      return true
    },

    setDashboardCache (data: OrgDashboardStats | null, loadedAt = Date.now()) {
      this.dashboard = data
      this.dashboardLoadedAt = loadedAt
      this.dashboardError = ''
      this.dashboardStale = false
    },
    setDashboardLoading (loading: boolean) {
      this.dashboardLoading = loading
    },
    setDashboardError (error: string) {
      this.dashboardError = error
    },
    invalidateDashboard () {
      this.dashboardStale = true
    },
    clearDashboardCache () {
      this.dashboard = null
      this.dashboardLoading = false
      this.dashboardError = ''
      this.dashboardLoadedAt = 0
      this.dashboardStale = false
    },

    setLicenseCache (data: OrgLicenseStatus | null, loadedAt = Date.now()) {
      this.license = data
      this.licenseLoadedAt = loadedAt
      this.licenseError = ''
      this.licenseStale = false
    },
    setLicenseLoading (loading: boolean) {
      this.licenseLoading = loading
    },
    setLicenseError (error: string) {
      this.licenseError = error
    },
    invalidateLicense () {
      this.licenseStale = true
    },
    clearLicenseCache () {
      this.license = null
      this.licenseLoading = false
      this.licenseError = ''
      this.licenseLoadedAt = 0
      this.licenseStale = false
    },
    invalidateMutationCaches () {
      this.dashboardStale = true
      this.licenseStale = true
    },

    clearOrgCaches () {
      this.currentOrg = null
      this.clearDashboardCache()
      this.clearLicenseCache()
      this.contextError = ''
    },

    reset () {
      const nextEpoch = this.contextEpoch + 1
      this.$patch({ ...initialState(), contextEpoch: nextEpoch })
      useTagsStore().resetTags()
    },
  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useOrgStore, import.meta.hot))
}
