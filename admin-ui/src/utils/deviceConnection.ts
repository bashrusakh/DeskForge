// RustDesk displays numeric IDs with grouping spaces. Do not remove internal
// whitespace or punctuation from arbitrary custom IDs, host or URI options.
export function normalizeDeviceId (value: unknown): string {
  if (typeof value !== 'string') return ''
  const trimmed = value.trim()
  return /^\d+(?:[ \t\r\n\u00a0\u202f]+\d+)*$/.test(trimmed)
    ? trimmed.replace(/[ \t\r\n\u00a0\u202f]/g, '')
    : trimmed
}

export interface LaunchHintTimers {
  schedule: (fn: () => void, delay: number) => ReturnType<typeof setTimeout>
  cancel: (id: ReturnType<typeof setTimeout> | undefined) => void
}

// Only offer a hint while the page has stayed visible. Never infer whether
// the OS opened a native application. Clean up after expiry or cancellation.
export function scheduleNativeLaunchHint (
  doc: Document,
  notify: () => void,
  timers: LaunchHintTimers = {
    schedule: (fn, delay) => setTimeout(fn, delay),
    cancel: id => clearTimeout(id),
  },
): () => void {
  if (doc.hidden) return () => {}
  let active = true
  let timer: ReturnType<typeof setTimeout> | undefined
  const stop = () => {
    if (!active) return
    active = false
    timers.cancel(timer)
    doc.removeEventListener('visibilitychange', visibility)
  }
  const visibility = () => {
    if (doc.hidden) stop()
  }
  doc.addEventListener('visibilitychange', visibility)
  timer = timers.schedule(() => {
    if (!active) return
    const visible = !doc.hidden
    stop()
    if (visible) notify()
  }, 3000)
  return stop
}
