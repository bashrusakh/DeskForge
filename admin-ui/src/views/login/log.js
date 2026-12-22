import { reactive, ref, watch } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { isHistoryRangeError, validateHistoryRange } from '@/utils/historyRange.mjs'
import { list as admin_fetchPeers } from '@/api/peer'
import { list as my_fetchPeers } from '@/api/my/peer'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { batchDelete as admin_batchDelete, list as admin_list, remove as admin_remove } from '@/api/login_log'
import { batchDelete as my_batchDelete, list as my_list, remove as my_remove } from '@/api/my/login_log'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'
import { useServerTime } from '@/composables/useServerTime'
import { formatServerCsvRows, serverTimeStateKey } from '@/utils/serverTime.mjs'

export const LOGIN_LOG_CSV_DATE_FIELDS = Object.freeze(['created_at', 'updated_at'])

export function formatLoginLogCsvRows(rows, options = {}) {
  return formatServerCsvRows(rows, LOGIN_LOG_CSV_DATE_FIELDS, options)
}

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
    is_my: 0,
    user_id: null,
  })
  const serverTime = useServerTime()
  const rangeError = ref('')
  watch(() => listQuery.createdRange, () => { rangeError.value = '' }, { deep: true })
  const checkRange = () => {
    const result = validateHistoryRange(listQuery, serverTime.zone.value)
    rangeError.value = result.ok ? '' : result.key
    return result
  }

  const loadList = createLatestListLoader(listQuery, listRes, apis[api_type].list, async rows => {
    const uuids = [...new Set(rows.filter(item => item.uuid && item.client === 'client' && !item.device_id).map(item => item.uuid))]
    if (!uuids.length) return rows
    const peers = await apis[api_type].fetchPeers({ uuids }).catch(() => false)
    const peerRows = peers?.data?.list
    if (!Array.isArray(peerRows)) return rows
    return rows.map(item => ({ ...item, peer: peerRows.find(peer => peer.uuid === item.uuid) }))
  })
  const getList = () => {
    const result = checkRange()
    if (!result.ok) return Promise.resolve()
    return loadList()
  }
  const handlerQuery = () => {
    const result = checkRange()
    if (!result.ok) return false
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
    return true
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
    const result = checkRange()
    if (!result.ok) {
      ElMessage.error(T(result.key))
      return false
    }
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await admin_list(q).catch(error => {
      if (isHistoryRangeError(error)) {
        rangeError.value = error.key
        ElMessage.error(T(error.key))
      }
      return false
    })
    const rows = csvResponseRows(res)
    if (rows !== null) {
      const data = formatLoginLogCsvRows(rows, {
        zone: serverTime.zone.value,
        ready: serverTime.ready.value,
        unavailableLabel: T(serverTimeStateKey(serverTime.state.value)),
        unknownLabel: T('AuditUnknownTimezone'),
      })
      downloadCsvRows(data, 'loginLog.csv', res.data.total)
    }
    return true
  }

  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchdel,
    toExport,
    rangeError,
  }
}
