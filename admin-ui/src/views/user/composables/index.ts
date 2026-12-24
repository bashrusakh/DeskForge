import { reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { loadDirectoryRows } from '@/utils/directoryRows.ts'
import { userList as list, userRemove as remove, userChangePwd as changePwd, groupList as groups } from '@/api/client'
import { useRouter, type RouteLocationRaw } from 'vue-router'
import { ElMessageBox, ElMessage } from 'element-plus'
import { T } from '@/utils/i18n'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
import { isValidAccountPassword } from './accountActions.ts'
import { readUserListContext, userListRouteQuery } from './accountFormContext.ts'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'

export interface UserRow {
  id?: number
  username?: string
  nickname?: string
  email?: string
  status?: number
  group_id?: number
  is_admin?: boolean
  [key: string]: unknown
}

export interface GroupOption {
  id: number
  name: string
  [key: string]: unknown
}

export interface UserListQueryState {
  page: number
  page_size: number
  username: string
  email: string
  sort_by: string
  sort_order: string
}

export function useRepositories (initialQuery: Record<string, unknown> = {}) {
  const display = useDisplayTime()
  const listRes = reactive({
    list: [] as UserRow[], total: 0, loading: false, error: false,
    groups: [] as GroupOption[], groupsLoading: false, groupsError: false,
  })
  const context = readUserListContext(initialQuery)
  const listQuery = reactive<UserListQueryState>({
    page: context.page,
    page_size: context.page_size,
    username: context.username,
    email: '',
    sort_by: context.sort_by,
    sort_order: context.sort_order,
  })

  const getList = createLatestListLoader(listQuery, listRes, params => list(params as never), rows => rows.map(u => ({
    ...u, status: u.status === ENABLE_STATUS || u.status === DISABLE_STATUS ? u.status : DISABLE_STATUS,
  })))

  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
      //由watch 触发
    }
  }

  const getGroups = async () => {
    if (listRes.groupsLoading) return
    listRes.groupsLoading = true
    listRes.groupsError = false
    try {
      listRes.groups = await loadDirectoryRows(groups)
    } catch {
      listRes.groups = []
      listRes.groupsError = true
    } finally {
      listRes.groupsLoading = false
    }
  }

  const toExport = async () => {
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await list(q as never).catch(() => null)
    const rows = csvResponseRows(res)
    if (rows !== null) {
      const formatted = rows.map(row => ({
        ...row,
        ...('created_at' in row
          ? { created_at: display.formatDateTime(row.created_at, { withTimeZone: true, fallback: '-' }) }
          : {}),
        ...('updated_at' in row
          ? { updated_at: display.formatDateTime(row.updated_at, { withTimeZone: true, fallback: '-' }) }
          : {}),
      }))
      downloadCsvRows(formatted, 'users.csv', res!.data!.total)
    }
  }
  return {
    listRes,
    listQuery,
    handlerQuery,
    getList,
    getGroups,
    toExport,
  }
}

export interface AccountTarget {
  name: string
  params?: Record<string, string | number>
}

export function useToEditOrAdd (listQuery: Record<string, unknown>) {
  const router = useRouter()
  let opening = false
  const openAccountForm = async (target: AccountTarget): Promise<void> => {
    if (opening || router.currentRoute.value.name !== 'UserList') return
    opening = true
    try {
      const query = userListRouteQuery(listQuery)
      const location: RouteLocationRaw = { name: 'UserList', query }
      const expectedPath = router.resolve(location).fullPath
      // Preserve list context for browser Back as well as Save/Cancel.
      await router.replace(location)
      if (router.currentRoute.value.fullPath !== expectedPath) return
      await router.push({ ...target, query })
    } finally {
      opening = false
    }
  }
  const toEdit = (row: { id: number }) => openAccountForm({ name: 'UserEdit', params: { id: row.id } })
  const toAdd = () => openAccountForm({ name: 'UserAdd' })
  const toTag = (row: { id: number }) => {
    router.push('/admin/address-book/tags?user_id=' + row.id)
  }
  const toAddressBook = (row: { id: number }) => {
    router.push('/admin/address-book/books?user_id=' + row.id)
  }
  return {
    toAdd,
    toEdit,
    toTag,
    toAddressBook,
  }
}

export function useDel () {
  const del = async (id: number) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!cf) {
      return false
    }

    const res: unknown = remove({ id }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
    }
    return res
  }
  return {
    del,
  }
}

export function useChangePwd () {
  const changePass = async (admin: { id: number, username?: string }) => {
    const identity = `${admin.username} (#${admin.id})`
    const input = await ElMessageBox.prompt(T('PleaseInputNewPassword') + '\n' + identity, T('ResetPassword'), {
      inputType: 'password',
      inputValidator: value => isValidAccountPassword(value) || T('AccountPasswordLength'),
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
    }).catch(() => null)
    if (!input) {
      return
    }
    const confirm = await ElMessageBox.confirm(T('Confirm?', { param: T('ResetPassword') + ' — ' + identity }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
    }).catch(() => false)
    if (!confirm) {
      return
    }
    const res = await changePwd({ id: admin.id, password: input.value }).catch(() => false)
    if (!res) {
      return
    }
    ElMessage.success(T('OperationSuccess'))
  }

  return { changePass }
}
