import { reactive, ref, watch } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { isHistoryRangeError, validateHistoryRange } from '@/utils/historyRange.mjs'
import { list, remove, fileList, fileRemove, batchDelete, fileBatchDelete } from '@/api/audit'
import { ElMessage, ElMessageBox } from 'element-plus'
import {
  formatAuditConnCsvRows,
  formatAuditConnRow,
  formatAuditFileCsvRows,
} from './auditTime.mjs'
import { T } from '@/utils/i18n'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'
import { useServerTime } from '@/composables/useServerTime'
import { serverTimeStateKey } from '@/utils/serverTime.mjs'
import { normalizeFileAuditRow } from './fileAuditInfo.mjs'

function serverTimeCsvOptions(serverTime) {
  return {
    zone: serverTime.zone.value,
    ready: serverTime.ready.value,
    unavailableLabel: T(serverTimeStateKey(serverTime.state.value)),
    unknownLabel: T('AuditUnknownTimezone'),
  }
}

export function useRepositories () {
  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    peer_id: null,
    from_peer: null,
  })

  const serverTime = useServerTime()
  const rangeError = ref('')
  watch(() => listQuery.createdRange, () => { rangeError.value = '' }, { deep: true })
  const checkRange = () => {
    const result = validateHistoryRange(listQuery, serverTime.zone.value)
    rangeError.value = result.ok ? '' : result.key
    return result
  }
  const loadList = createLatestListLoader(listQuery, listRes, list, rows => rows.map(formatAuditConnRow))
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

    const res = await remove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }
  const { confirmAndRemove: batchdel } = useBatchRemove({
    batchApi: batchDelete,
    buildPayload: (rows) => ({ ids: rows.map(r => r.id) }),
    getList,
  })

  const toExport = async () => {
    const result = checkRange()
    if (!result.ok) {
      ElMessage.error(T(result.key))
      return false
    }
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await list(q).catch(error => {
      if (isHistoryRangeError(error)) {
        rangeError.value = error.key
        ElMessage.error(T(error.key))
      }
      return false
    })
    const rows = csvResponseRows(res)
    if (rows !== null) {
      const data = formatAuditConnCsvRows(rows, serverTimeCsvOptions(serverTime))
      downloadCsvRows(data, 'connectLog.csv', res.data.total)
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

export function useFileRepositories () {
  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
    peer_id: null,
    from_peer: null,
  })

  const serverTime = useServerTime()
  const rangeError = ref('')
  watch(() => listQuery.createdRange, () => { rangeError.value = '' }, { deep: true })
  const checkRange = () => {
    const result = validateHistoryRange(listQuery, serverTime.zone.value)
    rangeError.value = result.ok ? '' : result.key
    return result
  }
  const loadList = createLatestListLoader(listQuery, listRes, fileList, rows => rows.map(normalizeFileAuditRow))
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

    const res = await fileRemove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }
  const { confirmAndRemove: batchdel } = useBatchRemove({
    batchApi: fileBatchDelete,
    buildPayload: (rows) => ({ ids: rows.map(r => r.id) }),
    getList,
  })

  const toExport = async () => {
    const result = checkRange()
    if (!result.ok) {
      ElMessage.error(T(result.key))
      return false
    }
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await fileList(q).catch(error => {
      if (isHistoryRangeError(error)) {
        rangeError.value = error.key
        ElMessage.error(T(error.key))
      }
      return false
    })
    const rows = csvResponseRows(res)
    if (rows !== null) {
      const data = formatAuditFileCsvRows(rows, serverTimeCsvOptions(serverTime))
      downloadCsvRows(data, 'fileTransformLog.csv', res.data.total)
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
