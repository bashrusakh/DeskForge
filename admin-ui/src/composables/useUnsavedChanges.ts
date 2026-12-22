import { onMounted, onBeforeUnmount, onActivated, onDeactivated, type Ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { getToken } from '@/utils/auth'
import { createDiscardGate, type DiscardTarget } from './discardGate.ts'

export interface UnsavedChanges {
  allowLeave: (target?: DiscardTarget | null) => Promise<boolean>
}

export function useUnsavedChanges (dirty: Ref<boolean>, busy: Ref<boolean>): UnsavedChanges {
  const authenticated = () => !!getToken()
  const allowLeave = createDiscardGate({
    dirty: () => dirty.value,
    busy: () => busy.value,
    authenticated,
    notifyBusy: () => ElMessage.warning(T('SaveInProgress')),
    confirm: () => ElMessageBox.confirm(T('UnsavedChanges'), {
      confirmButtonText: T('DiscardChanges'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
      distinguishCancelAndClose: true,
    }).then(() => true, () => false),
  })
  const beforeUnload = (event: BeforeUnloadEvent) => {
    if (!authenticated() || (!dirty.value && !busy.value)) return
    event.preventDefault()
    event.returnValue = ''
  }
  const start = () => window.addEventListener('beforeunload', beforeUnload)
  const stop = () => window.removeEventListener('beforeunload', beforeUnload)
  onMounted(start)
  onActivated(start)
  onDeactivated(stop)
  onBeforeUnmount(stop)
  return { allowLeave }
}
