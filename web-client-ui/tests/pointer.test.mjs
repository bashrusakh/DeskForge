import test from 'node:test'
import assert from 'node:assert/strict'
import {
  actualDisplaySize,
  ForwardedPointer,
  displayRect,
  buttonToButtons,
  fitDisplayRect,
  mapPointer,
  modifiersFrom,
  pointerMask,
  wheelDelta,
} from '../src/session/pointer.ts'

test('replicates legacy mouse masks', () => {
  assert.equal(buttonToButtons(0), 1)
  assert.equal(buttonToButtons(1), 4)
  assert.equal(buttonToButtons(2), 2)
  assert.equal(pointerMask('down', 1), 9)
  assert.equal(pointerMask('down', 2), 17)
  assert.equal(pointerMask('down', 4), 33)
  assert.equal(pointerMask('up', 1), 10)
  assert.equal(pointerMask('move', 5), 40)
  assert.equal(pointerMask('move', 0), 0)
  assert.equal(pointerMask('wheel', 0), 35)
})

test('maps coordinates through the letterboxed display rect', () => {
  const remote = { width: 100, height: 50 }
  const display = fitDisplayRect({ left: 0, top: 0, width: 200, height: 200 }, remote)
  assert.deepEqual(display, { left: 0, top: 50, width: 200, height: 100 })
  assert.deepEqual(mapPointer(50, 75, display, remote), { x: 25, y: 13 })
  assert.deepEqual(
    mapPointer(150, 120, { left: 100, top: 100, width: 200, height: 100 }, {
      width: 1000,
      height: 500,
    }),
    { x: 250, y: 100 }
  )
  assert.deepEqual(mapPointer(-50, -50, display, remote), { x: 0, y: 0 })
  assert.deepEqual(mapPointer(200, 150, display, remote), { x: 99, y: 49 })
})

test('passes modifiers and wheel signs', () => {
  assert.deepEqual(modifiersFrom({ altKey: true, metaKey: true }), {
    alt: true,
    ctrl: false,
    shift: false,
    command: true,
  })
  assert.deepEqual(wheelDelta(0, 120), { x: 0, y: -1 })
  assert.deepEqual(wheelDelta(-10, 0), { x: 1, y: 0 })
  assert.deepEqual(wheelDelta(0, 0), { x: 0, y: 0 })
})

test('actual size maps remote pixels to physical viewer pixels', () => {
  const remote = { width: 1920, height: 1080 }
  assert.deepEqual(actualDisplaySize(remote, 2), { width: 960, height: 540 })
  assert.deepEqual(actualDisplaySize(remote, 0), remote)
  const rect = displayRect({ left: -200, top: 10, width: 960, height: 800 }, remote, 'actual', 2)
  assert.deepEqual(rect, { left: -200, top: 140, width: 960, height: 540 })
  assert.deepEqual(mapPointer(280, 410, rect, remote, { x: -1920, y: 0 }), { x: -960, y: 540 })
  assert.deepEqual(mapPointer(760, 680, rect, remote), { x: 1919, y: 1079 })
})

test('held pointer is released at its last forwarded position without current geometry', () => {
  const calls = []
  const input = new ForwardedPointer((mask, x, y) => calls.push([mask, x, y]))
  const mods = modifiersFrom({})
  input.down(1, 0, { x: 20, y: 30 }, mods)
  input.move(1, 1, { x: 100, y: 200 }, mods)
  input.cancel()
  input.cancel(1)
  input.up(1, 0, 0, mods)
  assert.equal(input.move(1, 1, { x: 1000, y: 2000 }, mods), false)
  assert.deepEqual(calls, [
    [pointerMask('move', 1), 20, 30],
    [pointerMask('down', 1), 20, 30],
    [pointerMask('move', 1), 100, 200],
    [pointerMask('up', 1), 100, 200],
  ])
  // A deliberate new press still works after invalidation.
  input.down(1, 2, { x: -30, y: 10 }, mods)
  input.up(1, 2, 0, mods)
  assert.deepEqual(calls.slice(-2), [
    [pointerMask('down', 2), -30, 10],
    [pointerMask('up', 2), -30, 10],
  ])
})

test('normal release, pointer cancellation and lost capture cannot double-release', () => {
  const calls = []
  const input = new ForwardedPointer((mask) => calls.push(mask))
  const mods = modifiersFrom({})
  input.up(5, 0, 0, mods)
  input.down(5, 0, { x: 0, y: 0 }, mods)
  input.up(5, 0, 0, mods)
  input.cancel(5)
  input.down(6, 1, { x: 0, y: 0 }, mods)
  input.cancel(6)
  input.up(6, 1, 0, mods)
  assert.deepEqual(calls, [
    pointerMask('move', 1), pointerMask('down', 1), pointerMask('up', 1),
    pointerMask('move', 4), pointerMask('down', 4), pointerMask('up', 4),
  ])
})

test('failed release does not retain local held state', () => {
  const calls = []
  const input = new ForwardedPointer((mask) => {
    calls.push(mask)
    if (mask === pointerMask('up', 1)) throw new Error('closed transport')
  })
  const mods = modifiersFrom({})
  input.down(7, 0, { x: 0, y: 0 }, mods)
  input.cancel()
  input.cancel()
  assert.deepEqual(calls, [pointerMask('move', 1), pointerMask('down', 1), pointerMask('up', 1)])
})
