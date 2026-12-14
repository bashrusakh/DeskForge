import { reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { list, remove, changePwd } from '@/api/user'
import { list as groups } from '@/api/group'
import { useRouter } from 'vue-router'
import { ElMessageBox, ElMessage } from 'element-plus'
import { T } from '@/utils/i18n'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
import { isValidAccountPassword } from './accountActions.mjs'
import { readUserListContext, userListRouteQuery } from './accountFormContext.mjs'

export function useRepositories (initialQuery = {}) {

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
    groups: [],
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    username: '',
    sort_by: 'username', sort_order: 'asc',
    ...readUserListContext(initialQuery),
  })

  const getList = createLatestListLoader(listQuery, listRes, list, rows => rows.map(u => ({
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
    const res = await groups({ page_size: 9999 }).catch(_ => false)
    if (res) {
      listRes.groups = res.data.list
    }
  }

  const toExport = async () => {
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await list(q).catch(_ => false)
    const rows = csvResponseRows(res)
    if (rows !== null) downloadCsvRows(rows, 'users.csv', res.data.total)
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

export function useToEditOrAdd (listQuery) {
  const router = useRouter()
  let opening = false
  const openAccountForm = async (target) => {
    if (opening || router.currentRoute.value.name !== 'UserList') return
    opening = true
    try {
      const query = userListRouteQuery(listQuery)
      const location = { name: 'UserList', query }
      const expectedPath = router.resolve(location).fullPath
      // Preserve list context for browser Back as well as Save/Cancel.
      await router.replace(location)
      if (router.currentRoute.value.fullPath !== expectedPath) return
      await router.push({ ...target, query })
    } finally {
      opening = false
    }
  }
  const toEdit = row => openAccountForm({ name: 'UserEdit', params: { id: row.id } })
  const toAdd = () => openAccountForm({ name: 'UserAdd' })
  const toTag = (row) => {
    router.push('/admin/address-book/tags?user_id=' + row.id)
  }
  const toAddressBook = (row) => {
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
  const del = async (id) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = remove({ id }).catch(_ => false)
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
  const changePass = async (admin) => {
    const identity = `${admin.username} (#${admin.id})`
    const input = await ElMessageBox.prompt(T('PleaseInputNewPassword') + '\n' + identity, T('ResetPassword'), {
      inputType: 'password',
      inputValidator: value => isValidAccountPassword(value) || T('AccountPasswordLength'),
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
    }).catch(_ => false)
    if (!input) {
      return
    }
    const confirm = await ElMessageBox.confirm(T('Confirm?', { param: T('ResetPassword') + ' — ' + identity }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
    }).catch(_ => false)
    if (!confirm) {
      return
    }
    const res = await changePwd({ id: admin.id, password: input.value }).catch(_ => false)
    if (!res) {
      return
    }
    ElMessage.success(T('OperationSuccess'))
  }

  return { changePass }
}
