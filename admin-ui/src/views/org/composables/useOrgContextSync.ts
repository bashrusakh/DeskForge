import { onScopeDispose, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useUserStore } from '@/store/user'
import { useOrgStore } from '@/store/org'
import { orgCurrent, organizationList } from '@/api/client'
import { getToken } from '@/utils/auth'
import { isOrgRoute, matchesOrgId, organizationGateStatus, parseOrgId, stripOrgQuery } from '@/utils/orgContext'
import { ORG_PERMISSION } from '@/utils/orgPermissions'
import type { Organization } from '@/types/api'
import { loadOrgLicense } from './orgLicenseCache'

const ORGANIZATION_PAGE_SIZE = 10000

const identityKey = (orgStore: ReturnType<typeof useOrgStore>): string =>
  `${orgStore.organizationsEnabled ? 1 : 0}|${orgStore.role}|${orgStore.organizationId}|${orgStore.orgRole}` +
  `|${orgStore.orgPermissions.join(',')}|${orgStore.orgAssignableRoles.join(',')}`

let organizationsRequest: { identity: string; promise: Promise<boolean> } | null = null
let organizationsGeneration = 0

export async function loadOrganizations (force = false): Promise<boolean> {
  const orgStore = useOrgStore()
  if (!orgStore.isGlobalAdmin) return false
  if (!force && orgStore.organizationsLoaded && !orgStore.organizationsError && !orgStore.organizationsStale) {
    return true
  }
  const identity = identityKey(orgStore)
  if (!force && organizationsRequest?.identity === identity) return organizationsRequest.promise
  // A forced reload supersedes an in-flight load so stale rows from before a
  // management mutation cannot overwrite the refreshed list or switcher cache.
  if (force) organizationsGeneration += 1
  const generation = organizationsGeneration
  orgStore.setOrganizationsLoading(true)
  orgStore.setOrganizationsError('')
  const request = (async () => {
    try {
      const all: Organization[] = []
      let page = 1
      let total = Number.POSITIVE_INFINITY
      for (;;) {
        const res = await organizationList({ page, page_size: ORGANIZATION_PAGE_SIZE })
        const data = res?.data
        const rows = Array.isArray(data?.list) ? data.list : []
        all.push(...rows)
        const reported = typeof data?.total === 'number' && Number.isFinite(data.total) && data.total >= 0
          ? data.total
          : all.length
        total = reported
        if (!rows.length || all.length >= total) break
        page += 1
      }
      const current = useOrgStore()
      if (!current.isGlobalAdmin || identityKey(current) !== identity ||
          generation !== organizationsGeneration) return false
      // Retain enabled and disabled organizations so the gate can distinguish a
      // known-disabled organization from an unknown id; the switcher filters.
      current.setOrganizations(all)
      current.setOrganizationsStale(false)
      current.setOrganizationsError('')
      return true
    } catch (_) {
      const current = useOrgStore()
      if (!current.isGlobalAdmin || identityKey(current) !== identity ||
          generation !== organizationsGeneration) return false
      current.setOrganizationsStale(current.organizations.length > 0 || current.organizationsLoaded)
      current.setOrganizationsError('OrgSwitcherLoadFailed')
      return false
    }
  })()
  const entry = { identity, promise: request }
  organizationsRequest = entry
  try {
    return await request
  } finally {
    if (organizationsRequest === entry) {
      organizationsRequest = null
      orgStore.setOrganizationsLoading(false)
    }
  }
}

const isForbiddenError = (error: unknown): boolean => {
  if (typeof error !== 'object' || error === null) return false
  const record = error as { response?: { status?: unknown }, code?: unknown }
  return record.response?.status === 403 || record.code === 403 || record.code === '403'
}

type OrgContextSync = (force?: boolean) => Promise<void>

// The layout owns the single sync watcher; header retry actions reuse it.
let activeSync: OrgContextSync | null = null

export function syncOrgContext (): Promise<void> {
  return activeSync ? activeSync(false) : Promise.resolve()
}

export function retryOrgContext (): Promise<void> {
  return activeSync ? activeSync(true) : Promise.resolve()
}

export function useOrgContextSync () {
  const route = useRoute()
  const router = useRouter()
  const userStore = useUserStore()
  const orgStore = useOrgStore()

  let pendingOrgId: number | null = null
  let pendingPromise: Promise<void> | null = null

  const syncPrincipal = () => {
    orgStore.applyPrincipal({
      role: userStore.role,
      organization_id: userStore.organization_id,
      org_role: userStore.org_role,
      organizations_enabled: userStore.organizations_enabled,
      org_permissions: userStore.org_permissions,
      org_assignable_roles: userStore.org_assignable_roles,
    })
  }

  const redirectNotFound = async () => {
    if (route.path !== '/404') await router.replace('/404')
  }

  const stripOrgIdQuery = async (): Promise<boolean> => {
    if (!Object.prototype.hasOwnProperty.call(route.query, 'org_id')) return false
    await router.replace({
      path: route.path,
      query: stripOrgQuery(route.query),
      hash: route.hash,
    })
    return true
  }

  const loadCurrentOrg = async (targetOrgId: number): Promise<void> => {
    if (pendingPromise && pendingOrgId === targetOrgId) {
      await pendingPromise
      return
    }
    const epoch = orgStore.contextEpoch
    pendingOrgId = targetOrgId
    orgStore.setContextState('loading')
    orgStore.setContextError('')
    const promise = (async () => {
      try {
        const res = await orgCurrent()
        if (orgStore.contextEpoch !== epoch || orgStore.selectedOrgId !== targetOrgId) return
        const organization = res?.data
        if (!organization || !matchesOrgId(organization, targetOrgId)) {
          orgStore.setCurrentOrg(null)
          orgStore.setContextState('error')
          orgStore.setContextError('OrgContextErrorHelp')
          return
        }
        orgStore.setCurrentOrg(organization)
        orgStore.setContextState('ready')
        orgStore.setContextError('')
      } catch (error) {
        if (orgStore.contextEpoch !== epoch || orgStore.selectedOrgId !== targetOrgId) return
        orgStore.setCurrentOrg(null)
        if (isForbiddenError(error)) {
          orgStore.setContextState('forbidden')
          orgStore.setContextError('OrgContextForbiddenHelp')
        } else {
          orgStore.setContextState('error')
          orgStore.setContextError('OrgContextErrorHelp')
        }
      } finally {
        if (pendingOrgId === targetOrgId) {
          pendingOrgId = null
          pendingPromise = null
        }
      }
    })()
    pendingPromise = promise
    await promise
  }

  const sync = async (force = false): Promise<void> => {
    if (!getToken()) return
    const onOrgRoute = isOrgRoute(route)
    if (!onOrgRoute) {
      if (userStore.organizations_enabled === true) {
        syncPrincipal()
        if (orgStore.isGlobalAdmin || orgStore.isOrgPrincipal) {
          if (await stripOrgIdQuery()) return
        }
        if (orgStore.isOrgPrincipal) {
          const ownOrgId = parseOrgId(orgStore.organizationId)
          if (ownOrgId !== null && !matchesOrgId(orgStore.currentOrg, ownOrgId) && pendingOrgId !== ownOrgId) {
            if (orgStore.selectedOrgId !== ownOrgId) orgStore.setSelection(ownOrgId)
            void loadCurrentOrg(ownOrgId)
          }
        }
      }
      return
    }

    if (userStore.organizations_enabled !== true) {
      orgStore.setCurrentOrg(null)
      orgStore.setContextState('idle')
      orgStore.setContextError('')
      await redirectNotFound()
      return
    }

    syncPrincipal()

    if (orgStore.isOrgPrincipal) {
      if (await stripOrgIdQuery()) return
      const ownOrgId = parseOrgId(orgStore.organizationId)
      if (ownOrgId === null) {
        orgStore.setCurrentOrg(null)
        orgStore.setContextState('invalid')
        orgStore.setContextError('OrgContextInvalidHelp')
        return
      }
      if (orgStore.selectedOrgId !== ownOrgId) orgStore.setSelection(ownOrgId)
      if (!force && orgStore.contextState === 'ready' && matchesOrgId(orgStore.currentOrg, ownOrgId)) return
      if (!force && orgStore.contextState === 'loading' && pendingOrgId === ownOrgId) return
      await loadCurrentOrg(ownOrgId)
      return
    }

    if (!orgStore.isGlobalAdmin) {
      orgStore.setCurrentOrg(null)
      orgStore.setContextState('idle')
      orgStore.setContextError('')
      await redirectNotFound()
      return
    }

    const hasOrgId = Object.prototype.hasOwnProperty.call(route.query, 'org_id')
    const rawOrgId = route.query.org_id
    const missing = !hasOrgId || rawOrgId === undefined || rawOrgId === null || rawOrgId === ''
    if (missing) {
      orgStore.setSelection(null)
      orgStore.setCurrentOrg(null)
      orgStore.setContextState('select')
      orgStore.setContextError('OrgContextSelectHelp')
      void loadOrganizations(false)
      return
    }

    const parsedOrgId = parseOrgId(rawOrgId)
    if (parsedOrgId === null) {
      orgStore.setSelection(null)
      orgStore.setCurrentOrg(null)
      orgStore.setContextState('invalid')
      orgStore.setContextError('OrgContextInvalidHelp')
      void loadOrganizations(false)
      return
    }

    if (!orgStore.organizationsLoaded || orgStore.organizationsError || force) {
      const loaded = await loadOrganizations(force || !orgStore.organizationsLoaded)
      if (!loaded && orgStore.organizations.length === 0) {
        orgStore.setSelection(null)
        orgStore.setCurrentOrg(null)
        orgStore.setContextState('error')
        orgStore.setContextError('OrgContextErrorHelp')
        return
      }
    }

    const status = organizationGateStatus(orgStore.organizations, parsedOrgId)
    if (status !== 'enabled') {
      orgStore.setSelection(null)
      orgStore.setCurrentOrg(null)
      orgStore.setContextState('invalid')
      orgStore.setContextError(status === 'disabled' ? 'OrgContextDisabledHelp' : 'OrgContextInvalidHelp')
      return
    }

    if (orgStore.selectedOrgId !== parsedOrgId) orgStore.setSelection(parsedOrgId)
    if (!force && orgStore.contextState === 'ready' && matchesOrgId(orgStore.currentOrg, parsedOrgId)) return
    if (!force && orgStore.contextState === 'loading' && pendingOrgId === parsedOrgId) return
    await loadCurrentOrg(parsedOrgId)
  }

  activeSync = sync
  onScopeDispose(() => {
    if (activeSync === sync) activeSync = null
  })

  watch(
    () => [
      route.fullPath,
      userStore.organizations_enabled,
      userStore.role,
      userStore.organization_id,
      userStore.org_role,
      userStore.org_permissions.join(','),
      userStore.org_assignable_roles.join(','),
    ],
    () => {
      void sync()
    },
    { immediate: true, flush: 'post' },
  )

  watch(
    () => [route.fullPath, orgStore.contextState, orgStore.contextEpoch] as const,
    () => {
      if (!getToken() || !isOrgRoute(route) || orgStore.contextState !== 'ready' ||
          !orgStore.can(ORG_PERMISSION.licenseRead)) return
      void loadOrgLicense()
    },
    { immediate: true, flush: 'post' },
  )

  return {
    syncOrgContext,
    retryOrgContext,
  }
}
