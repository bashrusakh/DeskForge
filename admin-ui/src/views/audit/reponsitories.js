import { reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { auditConnList as list, auditConnRemove as remove, auditFileList as fileList, auditFileRemove as fileRemove, auditConnBatchDelete as batchDelete, auditFileBatchDelete as fileBatchDelete } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { formatAuditConnRow } from './auditTime.mjs'
import { T } from '@/utils/i18n'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'
import { normalizeFileAuditRow } from './fileAuditInfo.mjs'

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

  const displayRow = row => formatAuditConnRow(row, T('AuditUnknownTimezone'))
  const getList = createLatestListLoader(listQuery, listRes, list, rows => rows.map(displayRow))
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
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await list(q).catch(_ => false)
    const rows = csvResponseRows(res)
    if (rows !== null) {
      downloadCsvRows(rows.map(displayRow), 'connectLog.csv', res.data.total)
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

  const getList = createLatestListLoader(listQuery, listRes, fileList, rows => rows.map(normalizeFileAuditRow))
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
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await fileList(q).catch(_ => false)
    const rows = csvResponseRows(res)
    if (rows !== null) downloadCsvRows(rows, 'fileTransformLog.csv', res.data.total)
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
