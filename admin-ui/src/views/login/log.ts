import { reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { peerList as admin_fetchPeers, myPeerList as my_fetchPeers } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { loginLogBatchDelete as admin_batchDelete, loginLogList as admin_list, loginLogRemove as admin_remove } from '@/api/client'
import { myLoginLogBatchDelete as my_batchDelete, myLoginLogList as my_list, myLoginLogRemove as my_remove } from '@/api/client'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'
import { useUserStore } from '@/store/user'
import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes.ts'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'

export interface LoginLogRow {
  id?: number
  user_id?: number
  uuid?: string
  client?: string
  device_id?: string
  peer?: { id?: string }
  [key: string]: unknown
}

const apis = {
  admin: { batchDelete: admin_batchDelete, list: admin_list, remove: admin_remove, fetchPeers: admin_fetchPeers },
  my: { batchDelete: my_batchDelete, list: my_list, remove: my_remove, fetchPeers: my_fetchPeers },
}

export type LoginLogScope = keyof typeof apis

export function useRepositories (api_type: LoginLogScope = 'my') {
  const userStore = useUserStore()
  const display = useDisplayTime()
  // /peer/list is projected only for roles with the Peer route; the personal
  // /my/peer/list belongs to MyPeer, which every account has.
  const peerRouteName = api_type === 'admin' ? 'Peer' : 'MyPeer'
  const api = apis[api_type]

  const listRes = reactive({
    list: [] as LoginLogRow[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    user_id: null as number | null,
  })

  const getList = createLatestListLoader(listQuery, listRes, params => api.list(params as never), async rows => {
    const uuids = [...new Set(rows.filter(item => item.uuid && item.client === 'client' && !item.device_id).map(item => item.uuid))]
    if (!uuids.length || !canAccessRoute(userStore.route_names, peerRouteName)) return rows
    // Best-effort decoration: a denied optional read must not end the session or toast.
    // The peer list binds uuids as one exact device UUID, so query each UUID.
    const peers = await Promise.all(uuids.map(uuid => api.fetchPeers({ uuids: uuid }, { skipAuthRedirect: true, skipErrorMessage: true }).catch(() => null)))
    const peerRows = peers.flatMap(res => Array.isArray(res?.data?.list) ? res.data.list : [])
    if (!peerRows.length) return rows
    return rows.map(item => ({ ...item, peer: peerRows.find(peer => peer.uuid === item.uuid) }))
  })
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row: { id?: number }) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!cf) {
      return false
    }

    const res = await api.remove({ id: row.id! }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  const { confirmAndRemove: batchdel } = useBatchRemove({
    batchApi: (payload: { ids: number[] }) => api.batchDelete(payload),
    buildPayload: (rows: Record<string, unknown>[]) => ({ ids: rows.map(r => r.id) as number[] }),
    getList,
  })

  // only Admin
  const toExport = async () => {
    if (api_type !== 'admin') {
      return false
    }
    const q = {
      ...listQuery,
      page_size: 1000000,
      page: 1,
      // The list serializer drops null filters, which the generated query
      // type omits.
      user_id: listQuery.user_id ?? undefined,
    }
    const res = await admin_list(q).catch(() => null)
    const rows = csvResponseRows(res)
    if (rows !== null && res) {
      const formatted = rows.map(row => ({
        ...row,
        created_at: display.formatDateTime(row.created_at, { withTimeZone: true, fallback: '-' }),
      }))
      downloadCsvRows(formatted, 'loginLog.csv', res.data!.total)
    }
  }

  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchdel,
    toExport,
  }
}
