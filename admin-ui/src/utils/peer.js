import { ElMessage } from 'element-plus'
import { T } from '@/utils/i18n'
import { normalizeDeviceId, scheduleNativeLaunchHint } from './deviceConnection.mjs'

let cancelLaunchHint = () => {}

export const connectByClient = (id) => {
  const target = normalizeDeviceId(id)
  if (!target) return
  cancelLaunchHint()
  const a = document.createElement('a')
  a.href = `rustdesk://${target}`
  a.target = '_self'
  a.click()

  // Visibility is not proof of installation or a successful connection.
  // Provide only conditional advice, never assert the client is missing.
  cancelLaunchHint = scheduleNativeLaunchHint(document, () => {
    ElMessage.info(T('RustDeskClientLaunchHint'))
  })
}
