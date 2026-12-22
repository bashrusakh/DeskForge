import test from 'node:test'
import assert from 'node:assert/strict'
import { watchColorScheme } from '../src/theme.ts'

test('dark theme applies initially and follows live color-scheme changes', () => {
  let dark = null
  const root = { classList: { toggle(name, force) { assert.equal(name, 'dark'); dark = force; return force } } }
  let listener, type
  const query = { matches: true, addEventListener(t, fn) { type = t; listener = fn } }
  watchColorScheme(root, query)
  assert.equal(type, 'change')
  assert.equal(dark, true)
  listener({ matches: false })
  assert.equal(dark, false)
  listener({ matches: true })
  assert.equal(dark, true)

  watchColorScheme(root, { matches: false, addEventListener(_, fn) { listener = fn } })
  assert.equal(dark, false)
  listener({ matches: true })
  assert.equal(dark, true)
})
