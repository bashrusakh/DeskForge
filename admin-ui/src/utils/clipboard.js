import { ElMessage } from 'element-plus'
import { T } from '@/utils/i18n'

// `event` is retained for signature compatibility with existing call sites;
// the native Clipboard API copies the configured text directly and does not
// need the clicked element that the `clipboard` package delegated through.
export async function handleClipboard (text, event) {
  const value = String(text ?? '')
  try {
    await navigator.clipboard.writeText(value)
    ElMessage.success(T('CopySuccess'))
  } catch (_) {
    const input = document.createElement('textarea')
    input.value = value
    input.setAttribute('readonly', 'readonly')
    input.style.position = 'fixed'
    input.style.opacity = '0'
    document.body.appendChild(input)
    input.select()
    let copied = false
    try {
      copied = document.execCommand('copy')
    } catch (__) {
      copied = false
    } finally {
      document.body.removeChild(input)
    }
    copied ? ElMessage.success(T('CopySuccess')) : ElMessage.error(T('CopyFailed'))
  }
}
