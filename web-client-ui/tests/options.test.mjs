import test from 'node:test'
import assert from 'node:assert/strict'
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from '../src/session/options.ts'

test('an unset peer option uses the shared default, not the switch-off value', () => {
  assert.equal(SHOW_REMOTE_CURSOR_DEFAULT, true)
  assert.equal(peerOptionFlag({}, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT), true)
  assert.equal(peerOptionFlag(undefined, 'show-remote-cursor', SHOW_REMOTE_CURSOR_DEFAULT), true)
  assert.equal(peerOptionFlag({ 'show-remote-cursor': null }, 'show-remote-cursor', true), true)
})

test('an explicit stored value wins over the default', () => {
  assert.equal(peerOptionFlag({ 'show-remote-cursor': false }, 'show-remote-cursor', true), false)
  assert.equal(peerOptionFlag({ 'show-remote-cursor': true }, 'show-remote-cursor', false), true)
  assert.equal(peerOptionFlag({ 'privacy-mode': 1 }, 'privacy-mode'), true)
  assert.equal(peerOptionFlag({}, 'privacy-mode'), false)
})
