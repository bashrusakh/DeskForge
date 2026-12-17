export const FOCUSABLE_SELECTOR = 'a[href], button, input, select, textarea, [tabindex]'

export function isFocusable (el) {
  return !!(el && el.isConnected && !el.disabled &&
    el.getAttribute('aria-disabled') !== 'true' &&
    el.type !== 'hidden' && el.tabIndex >= 0 &&
    el.getClientRects().length > 0)
}

export function focusElement (el) {
  if (!el || typeof el.focus !== 'function') return false
  if (typeof el.hasAttribute === 'function' && !el.hasAttribute('tabindex') && el.tabIndex < 0) {
    el.setAttribute('tabindex', '-1')
  }
  el.focus({ preventScroll: true })
  return document.activeElement === el
}

export function focusableWithin (root) {
  if (!root?.querySelectorAll) return []
  return Array.from(root.querySelectorAll(FOCUSABLE_SELECTOR)).filter(isFocusable)
}

export function triggeredWithFocus (event) {
  const target = event?.currentTarget
  const active = document.activeElement
  if (!target || !active || active === document.body) return false
  return target === active || (typeof target.contains === 'function' && target.contains(active))
}

// Keep keyboard context in scope when a user-initiated control disables itself.
export function keepFocusIn (scope) {
  const el = scope?.$el ?? scope
  if (!el) return false
  const active = document.activeElement
  if (active === el) return false
  const lost = !active || active === document.body || active.disabled ||
    active.getAttribute?.('aria-disabled') === 'true' || !active.isConnected
  if (!lost) return false
  return focusElement(el)
}

// Restore focus only when it was lost (body, disabled/removed control, or scope).
export function restoreFocusWhenLost (scope, candidates = []) {
  const el = scope?.$el ?? scope
  const active = document.activeElement
  const lost = !active || active === document.body || active === el || active.disabled ||
    active.getAttribute?.('aria-disabled') === 'true' || !active.isConnected
  if (!lost) return false
  for (const candidate of candidates) {
    const target = candidate?.$el ?? candidate
    if (isFocusable(target)) {
      target.focus({ preventScroll: true })
      return true
    }
  }
  return el ? focusElement(el) : false
}
