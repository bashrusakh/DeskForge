import { useOrgStore } from '@/store/org'
import { orgLicense } from '@/api/client'
import { ORG_ERROR_FALLBACK, orgErrorKey } from '../orgErrors'

let licenseRequest: { store: unknown; epoch: number; promise: Promise<void> } | null = null

// Hydrates the organization license cache for the current org context. The
// server stays authoritative: expiry drives informational banners and 402
// mapping only, and a failed read never blocks the context gate or org lists.
// Responses from another context epoch or store instance are discarded.
export function loadOrgLicense (force = false): Promise<void> {
  const orgStore = useOrgStore()
  if (licenseRequest && licenseRequest.store === orgStore &&
      licenseRequest.epoch === orgStore.contextEpoch) {
    return licenseRequest.promise
  }
  if (!force && orgStore.license && !orgStore.licenseStale) return Promise.resolve()
  const epoch = orgStore.contextEpoch
  orgStore.setLicenseLoading(true)
  orgStore.setLicenseError('')
  if (force) orgStore.invalidateLicense()
  const promise = (async () => {
    try {
      const res = await orgLicense()
      if (orgStore.contextEpoch !== epoch) return
      const data = res?.data
      if (!data || typeof data !== 'object') {
        orgStore.setLicenseError(ORG_ERROR_FALLBACK)
        orgStore.invalidateLicense()
        return
      }
      orgStore.setLicenseCache(data)
    } catch (error) {
      if (orgStore.contextEpoch !== epoch) return
      orgStore.setLicenseError(orgErrorKey(error, orgStore.license))
      orgStore.invalidateLicense()
    } finally {
      if (orgStore.contextEpoch === epoch) orgStore.setLicenseLoading(false)
    }
  })()
  const entry = { store: orgStore, epoch, promise }
  licenseRequest = entry
  return promise.finally(() => {
    if (licenseRequest === entry) licenseRequest = null
  })
}
