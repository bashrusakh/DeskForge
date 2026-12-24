import test from 'node:test'
import assert from 'node:assert/strict'
import { ForwardedKeys, isBrowserReserved, keyDownFlags, keyNameForCode, mapKeyEvent } from '../src/session/keymap.ts'
import { mapKey } from '../../api/resources/web/js/src/common.ts'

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

test('uses the active layout character for printable keys', () => {
  assert.deepEqual(mapKeyEvent({ code: 'KeyQ', key: 'й' }), {
    name: 'й',
    alt: false,
    ctrl: false,
    shift: false,
    command: false,
  })
  assert.deepEqual(mapKeyEvent({ code: 'KeyQ', key: 'Й', shiftKey: true }), {
    name: 'Й',
    alt: false,
    ctrl: false,
    shift: true,
    command: false,
  })
  assert.equal(mapKeyEvent({ code: 'Digit6', key: ':', shiftKey: true }).name, ':')
  assert.equal(mapKeyEvent({ code: 'Slash', key: '.' }).name, '.')
  // US-layout characters are unchanged.
  assert.equal(mapKeyEvent({ code: 'KeyA', key: 'a' }).name, 'a')
  assert.equal(mapKeyEvent({ code: 'KeyA', key: 'A', shiftKey: true }).name, 'A')
  assert.equal(mapKeyEvent({ code: 'Digit6', key: '^', shiftKey: true }).name, '^')
  assert.equal(mapKeyEvent({ code: 'Comma', key: ',' }).name, ',')
  assert.equal(mapKeyEvent({ code: 'Period', key: '.' }).name, '.')
  assert.equal(mapKeyEvent({ code: 'Slash', key: '/' }).name, '/')
  assert.equal(mapKeyEvent({ code: 'Backquote', key: '`' }).name, '`')
})

test('keeps physical mapping for shortcuts and non-character keys', () => {
  assert.deepEqual(mapKeyEvent({ code: 'KeyC', key: 'с', ctrlKey: true }), {
    name: 'VK_C',
    alt: false,
    ctrl: true,
    shift: false,
    command: false,
  })
  assert.equal(mapKeyEvent({ code: 'KeyQ', key: 'й', altKey: true }).name, 'VK_Q')
  assert.equal(mapKeyEvent({ code: 'KeyA', key: 'ф', ctrlKey: true, shiftKey: true }).name, 'VK_A')
  // Meta shortcuts remain browser-reserved; Meta itself keeps its physical name.
  assert.equal(mapKeyEvent({ code: 'KeyA', key: 'ф', metaKey: true }), null)
  assert.equal(mapKeyEvent({ code: 'MetaLeft', key: 'Meta', metaKey: true }).name, 'Meta')
  assert.equal(mapKeyEvent({ code: 'Space', key: ' ' }).name, 'VK_SPACE')
  assert.equal(mapKeyEvent({ code: 'Numpad1', key: '1' }).name, 'VK_NUMPAD1')
  assert.equal(mapKeyEvent({ code: 'NumpadDecimal', key: '.' }).name, 'VK_DECIMAL')
  assert.equal(mapKeyEvent({ code: 'Enter', key: 'Enter' }).name, 'VK_RETURN')
  assert.equal(mapKeyEvent({ code: 'Tab', key: 'Tab' }).name, 'VK_TAB')
  assert.equal(mapKeyEvent({ code: 'Backspace', key: 'Backspace' }).name, 'VK_BACK')
  assert.equal(mapKeyEvent({ code: 'ArrowLeft', key: 'ArrowLeft' }).name, 'VK_LEFT')
  assert.equal(mapKeyEvent({ code: 'Escape', key: 'Escape' }).name, 'VK_ESCAPE')
  assert.equal(mapKeyEvent({ code: 'F6', key: 'F6' }).name, 'VK_F6')
  assert.equal(mapKeyEvent({ code: 'ShiftRight', key: 'Shift', shiftKey: true }).name, 'RShift')
  assert.equal(mapKeyEvent({ code: 'ControlRight', key: 'Control', ctrlKey: true }).name, 'RControl')
})

test('ignores dead, process, unidentified, control and composing key values', () => {
  for (const key of ['Dead', 'Process', 'Unidentified', '\u0000', '\u001b', '\u007f', '\u0085']) {
    assert.equal(mapKeyEvent({ code: 'KeyQ', key }), null, key)
  }
  assert.equal(mapKeyEvent({ code: 'Escape', key: 'Unidentified' }), null)
  assert.equal(mapKeyEvent({ code: 'KeyA', key: 'a', isComposing: true }), null)
})

test('reuses the key-down name across repeat, key-up and release', () => {
  const forwarded = new ForwardedKeys()
  assert.equal(forwarded.press({ code: 'KeyQ', key: 'Й', shiftKey: true, repeat: true }), null)
  assert.equal(forwarded.press({ code: 'KeyQ', key: 'й' }).name, 'й')
  const repeat = forwarded.press({ code: 'KeyQ', key: 'Й', shiftKey: true, repeat: true })
  assert.equal(repeat.name, 'й')
  assert.equal(repeat.shift, true)
  const keyup = forwarded.release({ code: 'KeyQ', key: 'Й', shiftKey: true })
  assert.equal(keyup.name, 'й')
  assert.equal(keyup.shift, true)
  assert.equal(forwarded.release({ code: 'KeyQ', key: 'й' }), null)
  assert.equal(forwarded.press({ code: 'KeyQ', key: 'Й', shiftKey: true, repeat: true }), null)
  assert.equal(forwarded.press({ code: 'KeyQ', key: 'Й', shiftKey: true }).name, 'Й')
  assert.equal(forwarded.release({ code: 'KeyQ', key: 'й' }).name, 'Й')
})

test('releaseAll returns each stored key-down name once and clears state', () => {
  const forwarded = new ForwardedKeys()
  assert.equal(forwarded.press({ code: 'KeyQ', key: 'й' }).name, 'й')
  assert.equal(forwarded.press({ code: 'KeyC', key: 'с', ctrlKey: true }).name, 'VK_C')
  assert.equal(forwarded.press({ code: 'ShiftLeft', key: 'Shift', shiftKey: true }).name, 'VK_SHIFT')
  assert.deepEqual(forwarded.releaseAll(), ['й', 'VK_C', 'VK_SHIFT'])
  assert.deepEqual(forwarded.releaseAll(), [])
  assert.equal(forwarded.release({ code: 'KeyQ', key: 'й' }), null)
  assert.equal(forwarded.press({ code: 'KeyQ', key: 'й', repeat: true }), null)
})

test('core mapKey forwards layout characters as chr', () => {
  assert.equal(mapKey('й', true).chr, 1081)
  assert.equal(mapKey('Й', true).chr, 1049)
  assert.equal(mapKey(':', true).chr, 58)
  assert.equal(mapKey('й', false).unicode, 1081)
})
