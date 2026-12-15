import test from 'node:test'
import assert from 'node:assert/strict'
import { canCaptureKey, compositionInput, releasesCapture } from '../src/session/capture.ts'

const base = {
  phase: 'session',
  focused: true,
  released: false,
  composing: false,
  hasMsgbox: false,
  inOverlay: false,
  editable: false,
}

test('keys are captured only while the session owns focus', () => {
  assert.equal(canCaptureKey(base), true)
  for (const patch of [
    { phase: 'connecting' },
    { focused: false },
    { released: true },
    { composing: true },
    { hasMsgbox: true },
    { inOverlay: true },
    { editable: true },
  ]) {
    assert.equal(canCaptureKey({ ...base, ...patch }), false, JSON.stringify(patch))
  }
})

test('Escape releases capture except in fullscreen', () => {
  assert.equal(releasesCapture('Escape', false), true)
  assert.equal(releasesCapture('Escape', true), false)
  assert.equal(releasesCapture('KeyA', false), false)
})

test('IME composition text is forwarded only when capture is active', () => {
  assert.equal(compositionInput('漢字', true), '漢字')
  assert.equal(compositionInput('', true), null)
  assert.equal(compositionInput(null, true), null)
  assert.equal(compositionInput('text', false), null)
})
