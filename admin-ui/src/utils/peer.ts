import { ElMessage } from 'element-plus'
import { T } from '@/utils/i18n'
import { normalizeDeviceId, scheduleNativeLaunchHint } from './deviceConnection.ts'

let cancelLaunchHint: () => void = () => {}

export const connectByClient = (id: unknown): void => {
  const target = normalizeDeviceId(id)
  if (!target) return
  cancelLaunchHint()
  const a = document.createElement('a')
  a.href = `rustdesk://${target}`
  a.target = '_self'

  // Register before dispatch so a visibility change during protocol launch
  // is observed. Visibility is not proof of installation or connection.
  cancelLaunchHint = scheduleNativeLaunchHint(document, () => {
    ElMessage.info(T('RustDeskClientLaunchHint'))
  })
  try {
    a.click()
  } catch {
    cancelLaunchHint()
    ElMessage.info(T('RustDeskClientLaunchHint'))
  }
}
