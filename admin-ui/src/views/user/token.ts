import { reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { userTokenBatchDelete as batchRemove, userTokenList as list, userTokenRemove as remove } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRoute } from 'vue-router'
import { T } from '@/utils/i18n'
import { useBatchRemove } from '@/composables/useBatchRemove'

type TokenListQuery = Parameters<typeof list>[0]

export interface TokenRow {
  id: number
  user_id?: number
  expired_at: number
  token?: string
  [key: string]: unknown
}

export function useRepositories () {
  const route = useRoute()
  const user_id = route.query?.user_id

  const listRes = reactive({
    list: [] as TokenRow[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    user_id: user_id ? parseInt(String(user_id)) : null,
  })

  const getList = createLatestListLoader(listQuery, listRes, params => list(params as TokenListQuery))
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row: { id: number, user_id?: number }) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: `${T('RevokeSession')} #${row.id} (${T('Owner')}: #${row.user_id})` }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!cf) {
      return false
    }

    const res = await remove({ id: row.id }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  const { confirmAndRemove: batchDelete } = useBatchRemove({
    batchApi: batchRemove,
    buildPayload: (ids: unknown[]) => ({ ids: ids as number[] }),
    label: (ids: unknown[]) => `${T('RevokeSession')} (${ids.length})`,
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
