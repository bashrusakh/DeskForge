import { reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { peerList as admin_fetchPeers, myPeerList as my_fetchPeers } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { loginLogBatchDelete as admin_batchDelete, loginLogList as admin_list, loginLogRemove as admin_remove } from '@/api/client'
import { myLoginLogBatchDelete as my_batchDelete, myLoginLogList as my_list, myLoginLogRemove as my_remove } from '@/api/client'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'

const apis = {
  admin: { batchDelete: admin_batchDelete, list: admin_list, remove: admin_remove, fetchPeers: admin_fetchPeers },
  my: { batchDelete: my_batchDelete, list: my_list, remove: my_remove, fetchPeers: my_fetchPeers },
}

export function useRepositories (api_type = 'my') {

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    user_id: null,
  })

  const getList = createLatestListLoader(listQuery, listRes, apis[api_type].list, async rows => {
    const uuids = [...new Set(rows.filter(item => item.uuid && item.client === 'client' && !item.device_id).map(item => item.uuid))]
    if (!uuids.length) return rows
    // The peer list binds uuids as one exact device UUID, so query each UUID.
    const peers = await Promise.all(uuids.map(uuid => apis[api_type].fetchPeers({ uuids: uuid }).catch(() => false)))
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
