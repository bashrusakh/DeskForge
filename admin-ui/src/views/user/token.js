import { reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { userTokenBatchDelete as batchRemove, userTokenList as list, userTokenRemove as remove } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRoute } from 'vue-router'
import { T } from '@/utils/i18n'
import { useBatchRemove } from '@/composables/useBatchRemove'

export function useRepositories () {
  const route = useRoute()
  const user_id = route.query?.user_id

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    user_id: user_id ? parseInt(user_id) : null,
  })

  const getList = createLatestListLoader(listQuery, listRes, list)
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: `${T('RevokeSession')} #${row.id} (${T('Owner')}: #${row.user_id})` }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await remove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  const { confirmAndRemove: batchDelete } = useBatchRemove({
    batchApi: batchRemove,
    buildPayload: (ids) => ({ ids }),
    label: (ids) => `${T('RevokeSession')} (${ids.length})`,
    getList,
  })

  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchDelete,
  }
}
