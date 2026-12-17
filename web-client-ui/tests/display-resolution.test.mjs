import test from 'node:test'
import assert from 'node:assert/strict'
import { advertisedResolutions, matchViewerResolution, reportedResolution, supportsDisplayResolution } from '../src/session/display-resolution.ts'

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

test('logical macOS mode uses reported scale and does not guess it', () => {
  assert.deepEqual(reportedResolution({ width: 3840, height: 2160 }, 'Mac OS', 2), { width: 1920, height: 1080 })
  assert.equal(reportedResolution({ width: 3840, height: 2160 }, 'Mac OS', 0), undefined)
  assert.deepEqual(reportedResolution({ width: 1920, height: 1080 }, 'Windows', 1), { width: 1920, height: 1080 })
})

test('match viewer compares physical viewport with macOS logical modes using the current scale', () => {
  const full = { width: 1920, height: 1080 }
  const half = { width: 960, height: 540 }
  assert.deepEqual(matchViewerResolution([full, half], full, 'Mac OS', 2), half)
  assert.deepEqual(matchViewerResolution([full, half], full, 'Windows', 1), full)
  assert.equal(matchViewerResolution([full, half], full, 'Mac OS', 0), undefined)
})
