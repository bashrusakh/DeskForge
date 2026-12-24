import { computed, reactive } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { auditConnList as list, auditConnRemove as remove, auditFileList as fileList, auditFileRemove as fileRemove, auditConnBatchDelete as batchDelete, auditFileBatchDelete as fileBatchDelete } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { formatAuditConnRow } from './auditTime.ts'
import { T } from '@/utils/i18n'
import { csvResponseRows, downloadCsvRows } from '@/utils/exportCsv'
import { useBatchRemove } from '@/composables/useBatchRemove'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { normalizeFileAuditRow, type FileAuditInfo } from './fileAuditInfo.ts'

interface AuditQuery {
  page: number
  page_size: number
  sort_by: string
  sort_order: string
  peer_id: string | null
  from_peer: string | null
}

type FileRow = Record<string, unknown> & { fileInfo: FileAuditInfo }

const createQuery = (): AuditQuery => ({
  page: 1,
  page_size: 10,
  sort_by: 'created_at', sort_order: 'desc',
  peer_id: null,
  from_peer: null,
})

export function useRepositories () {
  const display = useDisplayTime()
  const listRes = reactive({
    list: [] as Record<string, unknown>[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive<AuditQuery>(createQuery())

  const displayRow = (row: Record<string, unknown>) => formatAuditConnRow(row, T('AuditUnknownTimezone'), {
    locale: display.locale.value,
    timeZone: display.timeZone.value,
  })
  const getList = createLatestListLoader(listQuery, listRes, params => list(params as never), rows => rows)
  const displayList = computed(() => listRes.list.map(displayRow))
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

    const res = await remove({ id: row.id }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }
  const { confirmAndRemove: batchdel } = useBatchRemove({
    batchApi: batchDelete,
    buildPayload: (rows: Record<string, unknown>[]) => ({ ids: rows.map(r => r.id) as number[] }),
    getList,
  })

  const toExport = async () => {
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await list(q as never).catch(() => null)
    const rows = csvResponseRows(res)
    if (rows !== null) {
      downloadCsvRows(rows.map(displayRow), 'connectLog.csv', res!.data!.total)
    }
  }
  return {
    listRes,
    displayList,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchdel,
    toExport,
  }
}

export function useFileRepositories () {
  const display = useDisplayTime()
  const listRes = reactive({
    list: [] as FileRow[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive<AuditQuery>(createQuery())

  const displayFileRow = <T extends Record<string, unknown>>(row: T): T & { created_at: string } => ({
    ...row,
    created_at: display.formatDateTime(row.created_at, { withTimeZone: true, fallback: '-' }),
  })
  const getList = createLatestListLoader(listQuery, listRes, params => fileList(params as never), rows => rows.map(row => normalizeFileAuditRow(row)))
  const displayList = computed(() => listRes.list.map(displayFileRow))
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

    const res = await fileRemove({ id: row.id }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }
  const { confirmAndRemove: batchdel } = useBatchRemove({
    batchApi: fileBatchDelete,
    buildPayload: (rows: Record<string, unknown>[]) => ({ ids: rows.map(r => r.id) as number[] }),
    getList,
  })

  const toExport = async () => {
    const q = { ...listQuery }
    q.page_size = 1000000
    q.page = 1
    const res = await fileList(q as never).catch(() => null)
    const rows = csvResponseRows(res)
    if (rows !== null) downloadCsvRows(rows.map(displayFileRow), 'fileTransformLog.csv', res!.data!.total)
  }

  return {
    listRes,
    displayList,
    listQuery,
    getList,
    handlerQuery,
    del,
    batchdel,
    toExport,
  }
}
