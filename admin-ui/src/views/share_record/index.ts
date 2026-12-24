import { reactive, ref, type Ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { shareExpiry } from '@/utils/shareExpiry.ts'
import { useReactiveNow } from '@/composables/useReactiveNow'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import { formatShareDuration, formatShareDurationSeconds } from '@/utils/shareDuration.ts'
import { useAppStore } from '@/store/app'
import { shareRecordBatchDelete as admin_batchDelete, shareRecordList as admin_list, shareRecordRemove as admin_remove } from '@/api/client'
import { myShareRecordBatchDelete as my_batchDelete, myShareRecordList as my_list, myShareRecordRemove as my_remove } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'

export interface ShareRecordRow {
  id?: number
  expire?: number
  expires_at?: number
  [key: string]: unknown
}

const apis = {
  admin: { batchDelete: admin_batchDelete, list: admin_list, remove: admin_remove },
  my: { batchDelete: my_batchDelete, list: my_list, remove: my_remove },
}

export type ShareRecordScope = keyof typeof apis

export type ExpiryTagType = 'success' | 'info'

export function useRepositories (api_type: ShareRecordScope = 'my') {
  const api = apis[api_type]

  const listRes = reactive({
    list: [] as ShareRecordRow[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'created_at', sort_order: 'desc',
  })

  const getList = createLatestListLoader(listQuery, listRes, params => api.list(params as never))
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
    const res = await api.remove({ id: row.id }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  const multipleSelection: Ref<Record<string, unknown>[]> = ref([])
  const toBatchDelete = async () => {
    if (multipleSelection.value.length === 0) {
      return
    }

    const ids = multipleSelection.value.map(r => r.id) as number[]
    if (!ids.length) {
      ElMessage.warning(T('PleaseSelectData'))
      return false
    }
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('BatchDelete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!cf) {
      return false
    }

    const res = await api.batchDelete({ ids }).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      multipleSelection.value = []
      getList()
    }
  }

  const now = useReactiveNow()
  const appStore = useAppStore()
  const display = useDisplayTime()
  const expiry = (row: ShareRecordRow) => shareExpiry(row, now.value, {
    locale: display.locale.value,
    timeZone: display.timeZone.value,
    withTimeZone: true,
  })
  const expiryLabel = (row: ShareRecordRow): string => expiry(row).kind === 'forever' ? '—' : expiry(row).label
  const expiryTagType = (row: ShareRecordRow): ExpiryTagType => {
    const { kind } = expiry(row)
    return kind === 'forever' || kind === 'active' ? 'success' : 'info'
  }
  const expiryStatusKey = (row: ShareRecordRow): string => ({
    forever: 'Forever', active: 'SessionNotExpired',
    expired: 'SessionExpired', unknown: 'SessionExpiryUnknown',
  } as const)[expiry(row).kind]
  const durationLabel = (row: ShareRecordRow): string => row.expire === 0 ? T('Forever') :
    formatShareDuration(row.expire!, appStore.setting.lang) ?? '—'
  const durationDetail = (row: ShareRecordRow): string | undefined => formatShareDurationSeconds(row.expire!, appStore.setting.lang)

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
    expiryStatusKey,
    durationLabel,
    durationDetail,
  }
}
