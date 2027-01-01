import { defineStore, acceptHMRUpdate } from 'pinia'
import { parseOrgId, type OrgContextState } from '../utils/orgContext'
import { normalizeOrgPermissions, type OrgPermission } from '../utils/orgPermissions'
import { isValidOrgRole, normalizeOrgAssignableRoles } from '../utils/orgRoles'
import { useTagsStore } from './tags'
import type { Organization, OrgDashboardStats, OrgLicenseStatus } from '../types/api'

export interface OrgPrincipal {
  organizations_enabled?: unknown
  organization_id?: unknown
  org_role?: unknown
  org_permissions?: unknown
  org_assignable_roles?: unknown
  role?: unknown
}

interface OrgState {
  organizationsEnabled: boolean
  role: string
  organizationId: number
  orgRole: string
  orgPermissions: OrgPermission[]
  orgAssignableRoles: string[]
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
  orgPermissions: [],
  orgAssignableRoles: [],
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

const normalizePrincipal = (principal: OrgPrincipal) => {
  const organizationsEnabled = principal.organizations_enabled === true
  return {
    organizationsEnabled,
    role: typeof principal.role === 'string' ? principal.role : '',
    organizationId: parseOrgId(principal.organization_id) ?? 0,
    orgRole: typeof principal.org_role === 'string' ? principal.org_role : '',
    orgPermissions: organizationsEnabled ? normalizeOrgPermissions(principal.org_permissions) : [],
    orgAssignableRoles: organizationsEnabled ? normalizeOrgAssignableRoles(principal.org_assignable_roles) : [],
  }
}

type OrgPrincipalState = Pick<
  OrgState,
  'organizationsEnabled' | 'role' | 'organizationId' | 'orgRole' | 'orgPermissions'
>

const isOrgPrincipalState = (state: OrgPrincipalState): boolean =>
  state.organizationsEnabled &&
  state.role === 'self-service' &&
  isValidOrgRole(state.orgRole) &&
  parseOrgId(state.organizationId) !== null &&
  state.orgPermissions.length > 0

const sameStringList = (a: readonly string[], b: readonly string[]): boolean =>
  a.length === b.length && a.every((value, index) => value === b[index])

export const useOrgStore = defineStore('org', {
  state: (): OrgState => initialState(),

  getters: {
    isGlobalAdmin: (state): boolean =>
      state.organizationsEnabled && state.role === 'admin',
    // A portal principal is a flag-on self-service account with a valid org
    // role, its own organization id and a non-empty permission projection.
    // org_member and unknown/empty-permission roles stay on the personal path.
    isOrgPrincipal: (state): boolean => isOrgPrincipalState(state),
    isOrgAdmin: (state): boolean =>
      state.organizationsEnabled && state.role === 'self-service' && state.orgRole === 'org_admin',
    can: (state) => (permission: OrgPermission): boolean => {
      if (state.organizationsEnabled && state.role === 'admin') return true
      return state.organizationsEnabled && state.orgPermissions.includes(permission)
    },
    contextOrgId: (state): number | null => {
      if (!state.organizationsEnabled) return null
      if (state.role === 'admin') return parseOrgId(state.selectedOrgId)
      if (isOrgPrincipalState(state)) return parseOrgId(state.organizationId)
      return null
    },
    // Only a global administrator sends org_id; an organization principal
    // addresses the persisted own organization and never sends a selection.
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
        orgPermissions: [...this.orgPermissions],
        orgAssignableRoles: [...this.orgAssignableRoles],
      }
      const hadPrincipal = previous.role !== '' || previous.organizationId !== 0 ||
        previous.orgRole !== '' || previous.organizationsEnabled ||
        previous.orgPermissions.length > 0 || previous.orgAssignableRoles.length > 0
      const identityChanged = hadPrincipal && (
        previous.organizationsEnabled !== next.organizationsEnabled ||
        previous.role !== next.role ||
        previous.organizationId !== next.organizationId ||
        previous.orgRole !== next.orgRole ||
        !sameStringList(previous.orgPermissions, next.orgPermissions) ||
        !sameStringList(previous.orgAssignableRoles, next.orgAssignableRoles)
      )
      if (identityChanged) {
        const nextEpoch = this.contextEpoch + 1
        this.$patch({ ...initialState(), ...next, contextEpoch: nextEpoch })
        this.contextState = 'idle'
        useTagsStore().resetTags()
      } else {
        this.$patch(next)
      }
      if (isOrgPrincipalState(next)) {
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
