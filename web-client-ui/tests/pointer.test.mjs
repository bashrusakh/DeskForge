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

function hoverPointer() {
  let next = 1
  const callbacks = new Map()
  const calls = []
  const scheduler = {
    request(callback) {
      const handle = next++
      callbacks.set(handle, callback)
      return handle
    },
    cancel(handle) { callbacks.delete(handle) },
    pending() { return callbacks.size },
    flush() {
      const batch = [...callbacks.values()]
      callbacks.clear()
      for (const callback of batch) callback()
    },
  }
  const input = new ForwardedPointer((mask, x, y, mods) => calls.push([mask, x, y, mods]), scheduler)
  return { input, scheduler, calls }
}

const coords = (calls) => calls.map(([mask, x, y]) => [mask, x, y])

test('hover moves coalesce latest position and modifiers per animation frame', () => {
  const { input, scheduler, calls } = hoverPointer()
  const none = modifiersFrom({})
  const latest = modifiersFrom({ altKey: true, metaKey: true })
  assert.equal(input.move(1, 0, { x: 10, y: 20 }, none), true)
  assert.equal(input.move(1, 0, { x: 30, y: 40 }, modifiersFrom({ ctrlKey: true })), true)
  assert.equal(input.move(1, 0, { x: 50, y: 60 }, latest), true)
  assert.deepEqual(calls, [])
  assert.equal(scheduler.pending(), 1)
  scheduler.flush()
  assert.equal(scheduler.pending(), 0)
  assert.deepEqual(coords(calls), [[0, 50, 60]])
  assert.deepEqual(calls[0][3], latest)
})

test('button down supersedes pending hover and preserves exact click coordinates', () => {
  const { input, scheduler, calls } = hoverPointer()
  const mods = modifiersFrom({})
  input.move(1, 0, { x: 1, y: 2 }, mods)
  input.move(1, 0, { x: 3, y: 4 }, mods)
  input.down(1, 0, { x: 100, y: 200 }, mods)
  assert.deepEqual(coords(calls), [[8, 100, 200], [9, 100, 200]])
  assert.equal(scheduler.pending(), 0)
  scheduler.flush()
  assert.equal(calls.length, 2)
  input.up(1, 0, 0, mods)
  assert.deepEqual(coords(calls), [[8, 100, 200], [9, 100, 200], [10, 100, 200]])
})

test('drag moves and button transitions stay immediate and ordered', () => {
  const { input, scheduler, calls } = hoverPointer()
  const mods = modifiersFrom({})
  input.move(1, 0, { x: 1, y: 1 }, mods)
  input.down(2, 0, { x: 10, y: 10 }, mods)
  assert.equal(scheduler.pending(), 0)
  input.move(2, 1, { x: 11, y: 12 }, mods)
  input.move(2, 1, { x: 13, y: 14 }, mods)
  input.move(2, 0, { x: 15, y: 16 }, mods)
  scheduler.flush()
  input.up(2, 0, 0, mods)
  assert.deepEqual(coords(calls), [
    [8, 10, 10], [9, 10, 10],
    [8, 11, 12], [8, 13, 14],
    [0, 15, 16], [10, 15, 16],
  ])
  const count = calls.length
  input.move(1, 0, { x: 1, y: 1 }, mods)
  assert.equal(input.move(1, 1, { x: 2, y: 2 }, mods), false)
  assert.equal(scheduler.pending(), 0)
  scheduler.flush()
  assert.equal(calls.length, count)
})

test('wheel supersedes pending hover with exact position before the wheel delta', () => {
  const { input, scheduler, calls } = hoverPointer()
  const mods = modifiersFrom({})
  input.move(1, 0, { x: 1, y: 2 }, mods)
  input.wheel({ x: 300, y: 400 }, wheelDelta(0, 120), mods)
  assert.equal(scheduler.pending(), 0)
  scheduler.flush()
  assert.deepEqual(coords(calls), [[0, 300, 400], [35, 0, -1]])
})

test('flushHover and pointer-up release deliver pending hover before later input', () => {
  const { input, scheduler, calls } = hoverPointer()
  const mods = modifiersFrom({})
  input.move(1, 0, { x: 7, y: 8 }, mods)
  input.up(1, 0, 0, mods)
  assert.deepEqual(coords(calls), [[0, 7, 8]])
  assert.equal(scheduler.pending(), 0)
  input.move(1, 0, { x: 9, y: 10 }, mods)
  input.flushHover()
  assert.deepEqual(coords(calls), [[0, 7, 8], [0, 9, 10]])
  scheduler.flush()
  assert.equal(calls.length, 2)
})

test('cancel paths drop pending hover without delayed sends', () => {
  const { input, scheduler, calls } = hoverPointer()
  const mods = modifiersFrom({})
  input.move(1, 0, { x: 1, y: 1 }, mods)
  input.cancelHover()
  assert.equal(scheduler.pending(), 0)
  input.move(1, 0, { x: 2, y: 2 }, mods)
  input.cancel(1)
  assert.equal(scheduler.pending(), 0)
  input.move(1, 0, { x: 3, y: 3 }, mods)
  input.cancel()
  assert.equal(scheduler.pending(), 0)
  scheduler.flush()
  assert.deepEqual(calls, [])
})
