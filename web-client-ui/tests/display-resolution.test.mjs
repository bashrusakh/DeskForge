import test from 'node:test'
import assert from 'node:assert/strict'
import { advertisedResolutions, matchViewerResolution, supportsDisplayResolution } from '../src/session/display-resolution.ts'

test('only display-scoped peers and valid advertised modes are eligible', () => {
  assert.equal(supportsDisplayResolution('1.2.3'), false)
  assert.equal(supportsDisplayResolution('1.2.4'), true)
  assert.equal(supportsDisplayResolution('1.5.5'), true)
  assert.equal(supportsDisplayResolution('unknown'), false)
  const full = { width: 1920, height: 1080 }
  const small = { width: 1280, height: 720 }
  const modes = advertisedResolutions([small, full, full, { width: 0, height: 1 }])
  assert.deepEqual(modes, [full, small])
  assert.deepEqual(matchViewerResolution(modes, { width: 1300, height: 750 }), small)
  assert.equal(matchViewerResolution(modes, { width: 0, height: 750 }), undefined)
})
