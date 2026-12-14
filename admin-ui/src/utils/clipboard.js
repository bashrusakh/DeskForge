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
    return
  } catch (_) {
    // The Clipboard API is unavailable (for example in an insecure context)
    // or the write was denied: fall back to the legacy execCommand path.
  }
  let input
  try {
    input = document.createElement('textarea')
    input.value = value
    input.setAttribute('readonly', 'readonly')
    input.style.position = 'fixed'
    input.style.opacity = '0'
    document.body.appendChild(input)
    input.select()
    document.execCommand('copy')
      ? ElMessage.success(T('CopySuccess'))
      : ElMessage.error(T('CopyFailed'))
  } catch (_) {
    ElMessage.error(T('CopyFailed'))
  } finally {
    try {
      if (input) input.remove()
    } catch (_) {}
  }
}
