import { reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { list as admin_fetchPeers } from '@/api/peer'
import { list as my_fetchPeers } from '@/api/my/peer'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { batchDelete as admin_batchDelete, list as admin_list, remove as admin_remove } from '@/api/login_log'
import { batchDelete as my_batchDelete, list as my_list, remove as my_remove } from '@/api/my/login_log'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'
import { useUserStore } from '@/store/user'
import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes.mjs'

const apis = {
  admin: { batchDelete: admin_batchDelete, list: admin_list, remove: admin_remove, fetchPeers: admin_fetchPeers },
  my: { batchDelete: my_batchDelete, list: my_list, remove: my_remove, fetchPeers: my_fetchPeers },
}

export function useRepositories (api_type = 'my') {
  const userStore = useUserStore()
  // /peer/list is projected only for roles with the Peer route; the personal
  // /my/peer/list belongs to MyPeer, which every account has.
  const peerRouteName = api_type === 'admin' ? 'Peer' : 'MyPeer'

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    is_my: 0,
    user_id: null,
  })

  const getList = createLatestListLoader(listQuery, listRes, apis[api_type].list, async rows => {
    const uuids = [...new Set(rows.filter(item => item.uuid && item.client === 'client' && !item.device_id).map(item => item.uuid))]
    if (!uuids.length || !canAccessRoute(userStore.route_names, peerRouteName)) return rows
    // Best-effort decoration: a denied optional read must not end the session or toast.
    const peers = await apis[api_type].fetchPeers({ uuids }, { skipAuthRedirect: true, skipErrorMessage: true }).catch(() => false)
    const peerRows = peers?.data?.list
    if (!Array.isArray(peerRows)) return rows
    return rows.map(item => ({ ...item, peer: peerRows.find(peer => peer.uuid === item.uuid) }))
  })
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

  const { confirmAndRemove: batchdel } = useBatchRemove({
    batchApi: (payload) => apis[api_type].batchDelete(payload),
    buildPayload: (rows) => ({ ids: rows.map(r => r.id) }),
    getList,
  })

  // only Admin
  const toExport = async () => {
    if (api_type !== 'admin') {
      return false
    }
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await admin_list(q).catch(_ => false)
    const rows = csvResponseRows(res)
    if (rows !== null) downloadCsvRows(rows, 'loginLog.csv', res.data.total)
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
