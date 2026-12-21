export const FOCUSABLE_SELECTOR = 'a[href], button, input, select, textarea, [tabindex]'

/** The element-like surface these helpers use; real DOM elements satisfy it. */
export interface FocusElement {
  $el?: FocusElement
  isConnected?: boolean
  disabled?: boolean
  type?: string
  tabIndex?: number
  getAttribute? (name: string): string | null
  hasAttribute? (name: string): boolean
  setAttribute? (name: string, value: string): void
  getClientRects? (): ArrayLike<unknown>
  focus? (options?: { preventScroll?: boolean }): void
  contains? (node: unknown): boolean
  querySelectorAll? (selector: string): ArrayLike<FocusElement>
}

export type FocusableElement = FocusElement & {
  focus: (options?: { preventScroll?: boolean }) => void
}

export function isFocusable (el: FocusElement | null | undefined): el is FocusableElement {
  return !!(el && el.isConnected && !el.disabled &&
    el.getAttribute?.('aria-disabled') !== 'true' &&
    el.type !== 'hidden' && (el.tabIndex ?? -1) >= 0 &&
    (el.getClientRects?.().length ?? 0) > 0)
}

export function focusElement (el: FocusElement | null | undefined): boolean {
  if (!el || typeof el.focus !== 'function') return false
  if (typeof el.hasAttribute === 'function' && !el.hasAttribute('tabindex') && (el.tabIndex ?? 0) < 0) {
    el.setAttribute?.('tabindex', '-1')
  }
  el.focus({ preventScroll: true })
  return document.activeElement === el
}

export function focusableWithin (root: FocusElement | null | undefined): FocusableElement[] {
  if (!root?.querySelectorAll) return []
  return Array.from(root.querySelectorAll(FOCUSABLE_SELECTOR)).filter(isFocusable)
}

export function triggeredWithFocus (event?: { currentTarget?: unknown } | null): boolean {
  // Callers pass DOM events or Vue component event objects; currentTarget is
  // an element-like object whenever focus restoration applies.
  const target = event?.currentTarget as FocusElement | null | undefined
  const active: FocusElement | null = document.activeElement
  if (!target || !active || active === document.body) return false
  return target === active || (typeof target.contains === 'function' && target.contains(active))
}

// Keep keyboard context in scope when a user-initiated control disables itself.
export function keepFocusIn (scope: FocusElement | null | undefined): boolean {
  const el = scope?.$el ?? scope
  if (!el) return false
  const active: FocusElement | null = document.activeElement
  if (active === el) return false
  const lost = !active || active === document.body || active.disabled ||
    active.getAttribute?.('aria-disabled') === 'true' || !active.isConnected
  if (!lost) return false
  return focusElement(el)
}

// Restore focus only when it was lost (body, disabled/removed control, or scope).
export function restoreFocusWhenLost (scope: FocusElement | null | undefined, candidates: (FocusElement | null | undefined)[] = []): boolean {
  const el = scope?.$el ?? scope
  const active: FocusElement | null = document.activeElement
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
