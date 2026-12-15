// Clipboard failure notices are rate-limited: a remote-initiated copy over
// plain HTTP can fail on every paste, and one toast per failure would spam the
// session. The store still records every failure; only the warning is
// throttled. A reset counter (new connect) re-arms the notice.

export const CLIPBOARD_FAILURE_NOTICE_MS = 10_000

export function shouldNotifyClipboardFailure(
  count: number,
  previous: number,
  now: number,
  lastNotifiedAt: number,
  intervalMs = CLIPBOARD_FAILURE_NOTICE_MS
): boolean {
  if (!count || count === previous) return false
  // 0 means "never notified" (also the re-arm value after a new connect).
  if (!lastNotifiedAt) return true
  return now - lastNotifiedAt >= intervalMs
}
