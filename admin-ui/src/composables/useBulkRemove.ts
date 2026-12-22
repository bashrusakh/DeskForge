import { ref, type Ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { describeBulkRow, runBulkRemove, type BulkResponse } from './bulkRemoveResults.ts'

export interface BulkRemoveOptions<Row extends Record<string, unknown>> {
  removeApi: (payload: never) => Promise<BulkResponse | null | undefined>
  getList?: () => unknown
  label?: string
  onAfterRemove?: () => void
  selectionRef?: { value: unknown[] }
  getRemovePayload?: (row: Row) => unknown
  warningMessage?: string
}

export interface BulkRemove<Row extends Record<string, unknown>> {
  selectedRows: Ref<Row[]>
  bulkRemove: () => Promise<number>
  removing: Ref<boolean>
}

export function useBulkRemove<Row extends Record<string, unknown> = Record<string, unknown>> ({ removeApi, getList, label, onAfterRemove, selectionRef, getRemovePayload, warningMessage }: BulkRemoveOptions<Row>): BulkRemove<Row> {
  const _selectedRows = ref([]) as Ref<Row[]>
  const selectedRows: Ref<Row[]> = selectionRef ? selectionRef as Ref<Row[]> : _selectedRows
  const payloadFn: (row: Row) => unknown = getRemovePayload || ((r: Row) => ({ id: r.id }))
  const removing = ref(false)

  const confirmAndRemove = async (rows: Row[]): Promise<number> => {
    if (!rows.length || removing.value) return 0
    const snapshot = [...rows]
    removing.value = true
    try {
      const count = snapshot.length
      const names = count <= 5 ? '\n' + snapshot.map(describeBulkRow).join(', ') : ''
      const msg = T('Confirm?', { param: `${T('Delete')} (${count})${label ? ' ' + label : ''}` }) +
        names + (warningMessage ? '\n\n' + warningMessage : '')
      const confirmed = await ElMessageBox.confirm(
        msg,
        { confirmButtonText: T('Confirm'), cancelButtonText: T('Cancel'), type: 'warning' }
      ).catch(() => false)
      if (!confirmed) return 0

      const { succeeded, failed } = await runBulkRemove(snapshot, removeApi as (payload: unknown) => Promise<BulkResponse | null | undefined>, payloadFn)
      selectedRows.value = failed
      if (succeeded.length) {
        if (onAfterRemove) onAfterRemove()
        if (getList) await getList()
      }

      if (!failed.length) {
        ElMessage.success(T('OperationSuccess'))
      } else {
        // Keep a persistent, explicit report even if the table refresh resets selection.
        // An unsuccessful transport is not proof that the server did not delete the row.
        await ElMessageBox.alert(
          T('BulkDeleteResult', { done: succeeded.length, total: count }) + '\n' +
          T('BulkDeleteUnconfirmed', { items: failed.map(describeBulkRow).join(', ') }),
          T('Delete'),
          { confirmButtonText: T('Confirm'), type: succeeded.length ? 'warning' : 'error' }
        ).catch(() => {})
      }
      return succeeded.length
    } finally {
      removing.value = false
    }
  }

  const bulkRemove = () => confirmAndRemove(selectedRows.value)

  return { selectedRows, bulkRemove, removing }
}
