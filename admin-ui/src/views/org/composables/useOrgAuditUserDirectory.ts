import { reactive, ref } from 'vue'
import { orgUsers as fetchOrgUsers } from '@/api/client'
import { loadOrgUserDirectoryRows } from '@/utils/orgDirectory.ts'
import { useOrgStore } from '@/store/org'
import { ORG_ERROR_FALLBACK, orgErrorKey } from '../orgErrors'
import type { OrgAuditDirectoryUser } from '../orgAudit'

type OrgAuditDirectoryRow = OrgAuditDirectoryUser & { id: number }

// The login-history user filter is decorative to the list: a failed directory
// load warns and keeps the list usable with an explicit #id fallback.
export function useOrgAuditUserDirectory () {
  const orgStore = useOrgStore()
  const users = ref<OrgAuditDirectoryUser[]>([])
  const directory = reactive({ loading: false, error: false })
  const errorKey = ref('')

  const loadUsers = async (): Promise<void> => {
    if (directory.loading) return
    directory.loading = true
    try {
      const rows = await loadOrgUserDirectoryRows<OrgAuditDirectoryRow>(
        params => fetchOrgUsers(params, {
          skipErrorMessage: true,
          skipAuthRedirect: true,
        }),
      )
      users.value = rows.map(row => ({ id: row.id, username: row.username }))
      directory.error = false
      errorKey.value = ''
    } catch (error) {
      users.value = []
      directory.error = true
      const key = orgErrorKey(error, orgStore.license)
      errorKey.value = key === ORG_ERROR_FALLBACK ? 'OrgAuditUserDirectoryUnavailable' : key
    } finally {
      directory.loading = false
    }
  }

  return { users, directory, errorKey, loadUsers }
}
