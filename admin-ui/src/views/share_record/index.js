import { reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { shareExpiry } from '@/utils/shareExpiry.mjs'
import { batchDelete as admin_batchDelete, list as admin_list, remove as admin_remove } from '@/api/share_record'
import { batchDelete as my_batchDelete, list as my_list, remove as my_remove } from '@/api/my/share_record'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'

const apis = {
  admin: { batchDelete: admin_batchDelete, list: admin_list, remove: admin_remove },
  my: { batchDelete: my_batchDelete, list: my_list, remove: my_remove },
}

export function useRepositories (api_type = 'my') {
  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
  })

  const getList = createLatestListLoader(listQuery, listRes, apis[api_type].list)
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }
    const res = await apis[api_type].remove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  const multipleSelection = ref([])
  const toBatchDelete = async () => {
    if (multipleSelection.value.length === 0) {
      return
    }

    const ids = multipleSelection.value.map(r => r.id)
    if (!ids.length) {
      ElMessage.warning(T('PleaseSelectData'))
      return false
    }
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('BatchDelete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await apis[api_type].batchDelete({ ids }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      multipleSelection.value = []
      getList()
    }
  }

  const expiryLabel = row => {
    const expiry = shareExpiry(row)
    return expiry.kind === 'forever' ? T('Forever') : expiry.label
  }
  const expiryTagType = row => {
    const { kind } = shareExpiry(row)
    return kind === 'forever' || kind === 'active' ? 'success' : 'info'
  }

  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    multipleSelection,
    toBatchDelete,
    expiryLabel,
    expiryTagType,
  }
}
