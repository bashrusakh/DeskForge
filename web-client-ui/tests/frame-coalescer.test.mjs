import test from 'node:test'
import assert from 'node:assert/strict'
import { FrameCoalescer } from '../../api/resources/web/js/src/frame-coalescer.ts'

function fakeScheduler() {
  let next = 1
  const callbacks = new Map()
  return {
    request(callback) { const handle = next++; callbacks.set(handle, callback); return handle },
    cancel(handle) { callbacks.delete(handle) },
    pending() { return callbacks.size },
    flush() {
      const batch = [...callbacks.values()]
      callbacks.clear()
      for (const callback of batch) callback()
    },
  }
}

function coalescer() {
  const scheduler = fakeScheduler()
  const events = []
  const frame = new FrameCoalescer(scheduler,
    item => events.push(['deliver', item]),
    item => events.push(['discard', item]))
  return { scheduler, events, frame }
}

test('several pushes within one frame deliver only the newest', () => {
  const { scheduler, events, frame } = coalescer()
  frame.push(1)
  frame.push(2)
  frame.push(3)
  assert.deepEqual(events, [['discard', 1], ['discard', 2]])
  assert.equal(scheduler.pending(), 1)
  scheduler.flush()
  assert.deepEqual(events, [['discard', 1], ['discard', 2], ['deliver', 3]])
  assert.equal(scheduler.pending(), 0)
})

test('a push after delivery schedules the next frame', () => {
  const { scheduler, events, frame } = coalescer()
  frame.push(1)
  scheduler.flush()
  frame.push(2)
  assert.equal(scheduler.pending(), 1)
  scheduler.flush()
  assert.deepEqual(events, [['deliver', 1], ['deliver', 2]])
})

test('cancel discards the retained item and drops the scheduled frame', () => {
  const { scheduler, events, frame } = coalescer()
  frame.push(1)
  frame.cancel()
  assert.deepEqual(events, [['discard', 1]])
  assert.equal(scheduler.pending(), 0)
  scheduler.flush()
  assert.deepEqual(events, [['discard', 1]])
})

test('cancel without a retained item is a no-op', () => {
  const { scheduler, events, frame } = coalescer()
  frame.cancel()
  assert.deepEqual(events, [])
  assert.equal(scheduler.pending(), 0)
})

test('every pushed item ends in exactly one delivery or discard', () => {
  const { scheduler, events, frame } = coalescer()
  frame.push('a')
  scheduler.flush()
  frame.push('b')
  frame.push('c')
  scheduler.flush()
  frame.push('d')
  frame.cancel()
  assert.deepEqual(events, [
    ['deliver', 'a'], ['discard', 'b'], ['deliver', 'c'], ['discard', 'd'],
  ])
})

test('a synchronous scheduler still delivers a later push', () => {
  const events = []
  let requests = 0
  const frame = new FrameCoalescer(
    { request(callback) { requests += 1; callback(); return requests }, cancel() {} },
    item => events.push(['deliver', item]),
    item => events.push(['discard', item]))
  frame.push(1)
  frame.push(2)
  assert.equal(requests, 2)
  assert.deepEqual(events, [['deliver', 1], ['deliver', 2]])
})

test('flush delivers the retained item immediately and cancels its frame', () => {
  const { scheduler, events, frame } = coalescer()
  frame.flush()
  assert.deepEqual(events, [])
  frame.push(1)
  frame.push(2)
  frame.flush()
  assert.deepEqual(events, [['discard', 1], ['deliver', 2]])
  assert.equal(scheduler.pending(), 0)
  scheduler.flush()
  assert.deepEqual(events, [['discard', 1], ['deliver', 2]])
})

test('discard reports superseded and cancelled reasons distinctly', () => {
  const scheduler = fakeScheduler()
  const events = []
  const frame = new FrameCoalescer(
    scheduler,
    item => events.push(['deliver', item]),
    (item, reason) => events.push(['discard', item, reason]))
  frame.push('a')
  frame.push('b')
  frame.cancel()
  frame.push('c')
  scheduler.flush()
  assert.deepEqual(events, [
    ['discard', 'a', 'superseded'],
    ['discard', 'b', 'cancelled'],
    ['deliver', 'c'],
  ])
})
