import test from 'node:test'
import assert from 'node:assert/strict'
import {
  FOCUSABLE_SELECTOR,
  isFocusable,
  focusElement,
  focusableWithin,
  triggeredWithFocus,
  keepFocusIn,
  restoreFocusWhenLost,
} from '../src/utils/focus.mjs'

const body = { tagName: 'BODY', isConnected: true }
const documentStub = { activeElement: body, body }
globalThis.document = documentStub

function resetDocument(active = body) {
  documentStub.activeElement = active
}

function element({ attributes = {}, ...overrides } = {}) {
  const attrs = new Map(Object.entries(attributes))
  const el = {
    isConnected: true,
    disabled: false,
    type: 'button',
    tabIndex: 0,
    focusCalls: [],
    getClientRects() { return this.rects ?? [{}] },
    getAttribute(name) { return attrs.has(name) ? attrs.get(name) : null },
    hasAttribute(name) { return attrs.has(name) },
    setAttribute(name, value) { attrs.set(name, String(value)); attrs.set('__lastSet', name) },
    focus(options) { this.focusCalls.push(options); documentStub.activeElement = this },
    ...overrides,
  }
  return el
}

function scopeOf(el) {
  return { $el: el }
}

test('isFocusable requires a connected, enabled, visible, non-hidden element with a non-negative tab index', () => {
  resetDocument()
  const base = () => element()
  assert.equal(isFocusable(null), false)
  assert.equal(isFocusable(undefined), false)
  assert.equal(isFocusable(base()), true)
  assert.equal(isFocusable(element({ isConnected: false })), false)
  assert.equal(isFocusable(element({ disabled: true })), false)
  assert.equal(isFocusable(element({ attributes: { 'aria-disabled': 'true' } })), false)
  assert.equal(isFocusable(element({ attributes: { 'aria-disabled': 'false' } })), true)
  assert.equal(isFocusable(element({ type: 'hidden' })), false)
  assert.equal(isFocusable(element({ type: 'text' })), true)
  assert.equal(isFocusable(element({ tabIndex: -1 })), false)
  assert.equal(isFocusable(element({ tabIndex: 0 })), true)
  assert.equal(isFocusable(element({ getClientRects: () => [] })), false)
  assert.equal(isFocusable(element({ getClientRects: () => [{ width: 1 }] })), true)
})

test('focusElement adds a tabindex fallback, prevents scrolling and reports whether focus landed', () => {
  resetDocument()
  assert.equal(focusElement(null), false)
  assert.equal(focusElement({}), false)

  const fallback = element({ tabIndex: -1 })
  const attrs = new Map()
  fallback.setAttribute = (name, value) => attrs.set(name, String(value))
  assert.equal(focusElement(fallback), true)
  assert.equal(attrs.get('tabindex'), '-1')
  assert.deepEqual(fallback.focusCalls, [{ preventScroll: true }])
  assert.equal(documentStub.activeElement, fallback)

  resetDocument()
  const existing = element({ tabIndex: -1, attributes: { tabindex: '0' } })
  let setCalls = 0
  existing.setAttribute = () => { setCalls++ }
  assert.equal(focusElement(existing), true)
  assert.equal(setCalls, 0)
  assert.deepEqual(existing.focusCalls, [{ preventScroll: true }])

  resetDocument()
  const native = {
    tabIndex: -1,
    focusCalls: [],
    focus(options) { this.focusCalls.push(options); documentStub.activeElement = this },
  }
  assert.equal(focusElement(native), true)
  assert.deepEqual(native.focusCalls, [{ preventScroll: true }])

  resetDocument()
  const refused = element({ focus() { this.focusCalls.push('called') } })
  assert.equal(focusElement(refused), false)
  assert.equal(documentStub.activeElement, body)
})

test('focusableWithin filters focusable descendants while preserving document order', () => {
  resetDocument()
  assert.deepEqual(focusableWithin(null), [])
  assert.deepEqual(focusableWithin(undefined), [])
  assert.deepEqual(focusableWithin({}), [])

  const first = element()
  const hidden = element({ getClientRects: () => [] })
  const disabled = element({ disabled: true })
  const second = element({ tabIndex: 1 })
  let receivedSelector = null
  const root = {
    querySelectorAll(selector) {
      receivedSelector = selector
      return [hidden, first, disabled, second]
    },
  }
  assert.deepEqual(focusableWithin(root), [first, second])
  assert.equal(receivedSelector, FOCUSABLE_SELECTOR)
})

test('triggeredWithFocus recognizes the trigger itself or one of its descendants as the active element', () => {
  resetDocument()
  assert.equal(triggeredWithFocus(undefined), false)
  assert.equal(triggeredWithFocus({}), false)

  const target = element()
  const child = element()
  target.contains = node => node === child
  resetDocument(null)
  assert.equal(triggeredWithFocus({ currentTarget: target }), false)
  resetDocument(body)
  assert.equal(triggeredWithFocus({ currentTarget: target }), false)
  resetDocument(target)
  assert.equal(triggeredWithFocus({ currentTarget: target }), true)
  resetDocument(child)
  assert.equal(triggeredWithFocus({ currentTarget: target }), true)
  resetDocument(element())
  assert.equal(triggeredWithFocus({ currentTarget: target }), false)

  const plain = { currentTarget: element() }
  resetDocument(element())
  assert.equal(triggeredWithFocus(plain), false)
})

test('keepFocusIn moves focus to the scope only when focus was lost', () => {
  resetDocument()
  assert.equal(keepFocusIn(null), false)
  assert.equal(keepFocusIn({}), false)

  const scope = element()
  resetDocument(scope)
  assert.equal(keepFocusIn(scope), false, 'active element equal to scope is already contained')
  resetDocument(element())
  assert.equal(keepFocusIn(scope), false)

  for (const active of [
    null,
    body,
    element({ disabled: true }),
    element({ attributes: { 'aria-disabled': 'true' } }),
    element({ isConnected: false }),
  ]) {
    resetDocument(active)
    const wrapper = element()
    assert.equal(keepFocusIn(scopeOf(wrapper)), true)
    assert.equal(documentStub.activeElement, wrapper)
    assert.deepEqual(wrapper.focusCalls, [{ preventScroll: true }])
  }

  resetDocument(body)
  const valid = element()
  const result = keepFocusIn(valid)
  assert.equal(result, true)
  assert.equal(documentStub.activeElement, valid)
  resetDocument(valid)
  assert.equal(keepFocusIn(valid), false)
  assert.equal(valid.focusCalls.length, 1)
})

test('restoreFocusWhenLost leaves valid focus alone and restores the first focusable candidate or the scope', () => {
  resetDocument()
  const scope = element()
  const candidate = element()

  resetDocument(element())
  assert.equal(restoreFocusWhenLost(scope, [candidate]), false)
  assert.equal(candidate.focusCalls.length, 0)

  for (const active of [
    null,
    body,
    scope,
    element({ disabled: true }),
    element({ attributes: { 'aria-disabled': 'true' } }),
    element({ isConnected: false }),
  ]) {
    resetDocument(active)
    const disconnected = element({ isConnected: false })
    const wrapped = element()
    const next = element()
    assert.equal(restoreFocusWhenLost(scope, [disconnected, scopeOf(wrapped), next]), true)
    assert.equal(documentStub.activeElement, wrapped)
    assert.equal(wrapped.focusCalls.length, 1)
    assert.equal(next.focusCalls.length, 0)
  }

  resetDocument(body)
  const wrappedScope = element()
  const skipped = element({ disabled: true })
  assert.equal(restoreFocusWhenLost(scopeOf(wrappedScope), [skipped]), true)
  assert.equal(documentStub.activeElement, wrappedScope)
  assert.deepEqual(wrappedScope.focusCalls, [{ preventScroll: true }])

  resetDocument(body)
  assert.equal(restoreFocusWhenLost(null, [element({ isConnected: false })]), false)
})
