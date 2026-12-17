import test from 'node:test'
import assert from 'node:assert/strict'
import { localCursor, remoteCursorRect } from '../src/session/cursor-presentation.ts'
import { fitDisplayRect, mapPointer } from '../src/session/pointer.ts'

const shape = { url: 'data:image/png;base64,AA==', width: 20, height: 20, hotx: 2, hoty: 4 }
const remote = { width: 1920, height: 1080 }
const origin = { x: -1920, y: 100 }
const display = fitDisplayRect({ left: 0, top: 0, width: 960, height: 800 }, remote)

test('native pointer follows local input and has a visible fallback', () => {
  assert.equal(localCursor(undefined), 'default')
  assert.equal(localCursor(shape), 'url("data:image/png;base64,AA==") 2 4, default')
})

test('global input and remote cursor use the same display origin and scale', () => {
  const point = mapPointer(100, 230, display, remote, origin)
  assert.deepEqual(point, { x: -1720, y: 300 })
  assert.deepEqual(remoteCursorRect(display, remote, origin, point, shape),
    { left: 99, top: 228, width: 10, height: 10 })
  assert.equal(remoteCursorRect(display, remote, origin, { x: 0, y: 300 }, shape), undefined)
})

test('cursor hotspot and pointer agree when decoded frame and peer aspect ratios differ', () => {
  const rect = fitDisplayRect({ left: 0, top: 0, width: 800, height: 800 }, { width: 800, height: 600 })
  const pos = mapPointer(400, 400, rect, remote, origin)
  const cursor = remoteCursorRect(rect, remote, origin, pos, shape)
  assert.ok(Math.abs(cursor.left + shape.hotx * rect.width / remote.width - 400) < 0.001)
  assert.ok(Math.abs(cursor.top + shape.hoty * rect.height / remote.height - 400) < 0.001)
})
