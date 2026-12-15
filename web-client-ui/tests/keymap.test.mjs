import test from 'node:test'
import assert from 'node:assert/strict'
import { isBrowserReserved, keyDownFlags, keyNameForCode, mapKeyEvent } from '../src/session/keymap.ts'

test('maps KeyboardEvent.code to core KEY_MAP names', () => {
  assert.deepEqual(mapKeyEvent({ code: 'KeyA' }), {
    name: 'VK_A',
    alt: false,
    ctrl: false,
    shift: false,
    command: false,
  })
  assert.equal(mapKeyEvent({ code: 'ShiftRight', shiftKey: true }).name, 'RShift')
  assert.equal(mapKeyEvent({ code: 'ControlRight', ctrlKey: true }).name, 'RControl')
  assert.equal(mapKeyEvent({ code: 'AltLeft', altKey: true }).name, 'VK_MENU')
  assert.equal(mapKeyEvent({ code: 'MetaLeft', metaKey: true }).name, 'Meta')
  assert.equal(mapKeyEvent({ code: 'ArrowLeft' }).name, 'VK_LEFT')
  assert.equal(mapKeyEvent({ code: 'NumpadEnter' }).name, 'VK_RETURN')
  assert.equal(mapKeyEvent({ code: 'Period' }).name, '.')
  assert.equal(mapKeyEvent({ code: 'IntlBackslash' }), null)
})

test('passes modifiers through', () => {
  assert.deepEqual(mapKeyEvent({ code: 'KeyX', ctrlKey: true, shiftKey: true, altKey: true }), {
    name: 'VK_X',
    alt: true,
    ctrl: true,
    shift: true,
    command: false,
  })
})

test('key-down is a state change; auto-repeat is a click', () => {
  assert.deepEqual(keyDownFlags({}), { down: true, press: false })
  assert.deepEqual(keyDownFlags({ repeat: false }), { down: true, press: false })
  assert.deepEqual(keyDownFlags({ repeat: true }), { down: false, press: true })
})

test('leaves browser-reserved chords to the browser', () => {
  assert.equal(isBrowserReserved({ code: 'KeyW', ctrlKey: true }), true)
  assert.equal(isBrowserReserved({ code: 'KeyT', metaKey: true }), true)
  assert.equal(isBrowserReserved({ code: 'F5' }), true)
  assert.equal(isBrowserReserved({ code: 'F12' }), true)
  assert.equal(isBrowserReserved({ code: 'KeyI', ctrlKey: true, shiftKey: true }), true)
  assert.equal(isBrowserReserved({ code: 'ArrowLeft', altKey: true }), true)
  assert.equal(isBrowserReserved({ code: 'KeyC', ctrlKey: true }), false)
  assert.equal(isBrowserReserved({ code: 'MetaLeft', metaKey: true }), false)
  assert.equal(mapKeyEvent({ code: 'KeyW', ctrlKey: true }), null)
  assert.equal(keyNameForCode('KeyZ'), 'VK_Z')
})
