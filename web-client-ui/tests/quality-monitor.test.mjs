import test from 'node:test'
import assert from 'node:assert/strict'
import { QualityMonitor } from '../../api/resources/web/js/src/quality-monitor.ts'

const emptyAttribution = {
  workerCoalescedFrames: null, mainCoalescedFrames: null,
  drawAvgMs: null, drawMaxMs: null, rafWaitAvgMs: null, rafWaitMaxMs: null,
  presentationPath: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
  inputToPresentAvgMs: null, inputToPresentMaxMs: null, inputToPresentSamples: 0,
  frameGapAvgMs: null, frameGapMaxMs: null, inputMessagesSent: null, sendBufferedMaxBytes: null,
}

test('quality monitor samples actual video bytes and decoded frames using elapsed time', () => {
  const monitor = new QualityMonitor()
  monitor.video('h264', [{ data: new Uint8Array(1000) }])
  monitor.decoded()
  assert.deepEqual(monitor.sample(100, 0, 0, 0), {
    codec: 'h264', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: null, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
  monitor.video('av1', [{ data: new Uint8Array(100000) }, { data: new Uint8Array(50000) }])
  for (let i = 0; i < 30; i++) monitor.decoded()
  assert.deepEqual(monitor.sample(1600, 35, 1000, 24), {
    codec: 'av1', decodedFps: 20, presentedFps: 16, videoKbps: 800, delayMs: 35, targetKbps: 1000,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
  assert.deepEqual(monitor.sample(2600, 40, 1000, 0), {
    codec: 'av1', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 40, targetKbps: 1000,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
})

test('quality monitor reports decode queue peak and dropped frames separately per sample', () => {
  const monitor = new QualityMonitor()
  assert.deepEqual(monitor.sample(100, 20, 0, 0), {
    codec: '', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
  monitor.video('h264', [{ data: new Uint8Array(500) }])
  monitor.decodeQueueSize(12)
  monitor.decodeQueueSize(31)
  monitor.dropped()
  monitor.dropped(2)
  for (let i = 0; i < 10; i++) monitor.decoded()
  assert.deepEqual(monitor.sample(1100, 20, 0, 5), {
    codec: 'h264', decodedFps: 10, presentedFps: 5, videoKbps: 4, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: 31, droppedFrames: 3, ...emptyAttribution,
  })
  monitor.decodeQueueSize(0)
  assert.deepEqual(monitor.sample(2100, 20, 0, 0), {
    codec: 'h264', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: 0, droppedFrames: 0, ...emptyAttribution,
  })
  assert.deepEqual(monitor.sample(3100, 20, 0, 0), {
    codec: 'h264', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
})

test('quality monitor reports presentation attribution per interval and resets it with the sample', () => {
  const monitor = new QualityMonitor()
  monitor.workerCoalesced(2)
  monitor.mainCoalesced(1)
  monitor.rafWait(4)
  monitor.rafWait(9)
  monitor.presentationPath('webcodecs:raster')
  monitor.presentationPath('not-a-path')
  assert.deepEqual(monitor.sample(100, 20, 0, 1, {
    drawAvgMs: 1.5, drawMaxMs: 3, presentationSurface: '2d', canvasWidth: 1920, canvasHeight: 1080,
  }), {
    codec: '', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null,
    workerCoalescedFrames: 2, mainCoalescedFrames: 1,
    drawAvgMs: 1.5, drawMaxMs: 3, rafWaitAvgMs: 6.5, rafWaitMaxMs: 9,
    presentationPath: 'webcodecs:raster', presentationSurface: '2d', canvasWidth: 1920, canvasHeight: 1080,
    inputToPresentAvgMs: null, inputToPresentMaxMs: null, inputToPresentSamples: 0,
    frameGapAvgMs: null, frameGapMaxMs: null, inputMessagesSent: null, sendBufferedMaxBytes: null,
  })
  assert.deepEqual(monitor.sample(1100, 20, 0, 0), {
    codec: '', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
})

test('quality monitor reports zero coalescing when observed, rejects invalid values, and resets presentation state', () => {
  const monitor = new QualityMonitor()
  monitor.workerCoalesced(0)
  monitor.presentationPath('webcodecs:bitmap')
  monitor.rafWait(5)
  monitor.workerCoalesced(-1)
  monitor.mainCoalesced(-2)
  monitor.rafWait(-3)
  monitor.rafWait(Number.NaN)
  monitor.presentationPath('peer-controlled')
  assert.deepEqual(monitor.sample(100, 20, 0, 0, {
    drawAvgMs: -1, drawMaxMs: Number.NaN, presentationSurface: 'offscreen', canvasWidth: 1.5, canvasHeight: -2,
  }), {
    codec: '', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null,
    workerCoalescedFrames: 0, mainCoalescedFrames: 0,
    drawAvgMs: null, drawMaxMs: null, rafWaitAvgMs: 5, rafWaitMaxMs: 5,
    presentationPath: 'webcodecs:bitmap', presentationSurface: null, canvasWidth: null, canvasHeight: null,
    inputToPresentAvgMs: null, inputToPresentMaxMs: null, inputToPresentSamples: 0,
    frameGapAvgMs: null, frameGapMaxMs: null, inputMessagesSent: null, sendBufferedMaxBytes: null,
  })
  monitor.workerCoalesced(3)
  monitor.mainCoalesced(2)
  monitor.presentationPath('webcodecs:yuv')
  monitor.resetPresentation()
  assert.deepEqual(monitor.sample(1100, 20, 0, 0), {
    codec: '', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null, ...emptyAttribution,
  })
})

test('quality monitor aggregates input-to-present latency and consumes pending input once', () => {
  const monitor = new QualityMonitor()
  monitor.input(100, true)
  monitor.input(120, true) // the oldest unserved input is the one measured
  monitor.framePresented(150) // 50 ms, measured once
  monitor.framePresented(170) // nothing pending
  monitor.input(180, true)
  monitor.framePresented(210) // 30 ms
  const status = monitor.sample(1000, 20, 0, 0)
  assert.equal(status.inputToPresentSamples, 2)
  assert.equal(status.inputToPresentAvgMs, 40)
  assert.equal(status.inputToPresentMaxMs, 50)
  const next = monitor.sample(2000, 20, 0, 0)
  assert.equal(next.inputToPresentSamples, 0)
  assert.equal(next.inputToPresentAvgMs, null)
  assert.equal(next.inputToPresentMaxMs, null)
})

test('quality monitor discards input-to-present deltas over 1000 ms but clears the pending input', () => {
  const monitor = new QualityMonitor()
  monitor.input(100, true)
  monitor.framePresented(1200) // 1100 ms: stale, discarded
  monitor.framePresented(1300)
  const stale = monitor.sample(2000, 20, 0, 0)
  assert.equal(stale.inputToPresentSamples, 0)
  assert.equal(stale.inputToPresentAvgMs, null)
  assert.equal(stale.inputToPresentMaxMs, null)
  monitor.input(2100, true)
  monitor.framePresented(3100) // exactly 1000 ms is still measured
  const edge = monitor.sample(4000, 20, 0, 0)
  assert.equal(edge.inputToPresentSamples, 1)
  assert.equal(edge.inputToPresentMaxMs, 1000)
})

test('quality monitor measures frame gaps between successful presentations across sample boundaries', () => {
  const monitor = new QualityMonitor()
  monitor.framePresented(100)
  const first = monitor.sample(200, 20, 0, 0)
  assert.equal(first.frameGapAvgMs, null) // no previous presentation
  assert.equal(first.frameGapMaxMs, null)
  monitor.framePresented(180)
  monitor.framePresented(240)
  const second = monitor.sample(300, 20, 0, 0)
  assert.equal(second.frameGapAvgMs, 70) // (80 + 60) / 2
  assert.equal(second.frameGapMaxMs, 80)
})

test('quality monitor resetPresentation clears pending input and the frame-gap baseline', () => {
  const monitor = new QualityMonitor()
  monitor.framePresented(100)
  monitor.input(110, true)
  monitor.resetPresentation()
  monitor.framePresented(200)
  const status = monitor.sample(300, 20, 0, 0)
  assert.equal(status.frameGapAvgMs, null)
  assert.equal(status.frameGapMaxMs, null)
  assert.equal(status.inputToPresentSamples, 0)
  assert.equal(status.inputToPresentAvgMs, null)
})

test('quality monitor ignores non-discrete input and invalid timestamps', () => {
  const monitor = new QualityMonitor()
  monitor.input(100, false)
  monitor.input(Number.NaN, true)
  monitor.input(-5, true)
  monitor.framePresented(Number.POSITIVE_INFINITY)
  monitor.framePresented(150)
  const status = monitor.sample(200, 20, 0, 0)
  assert.equal(status.inputToPresentSamples, 0)
  assert.equal(status.inputToPresentAvgMs, null)
  assert.equal(status.frameGapAvgMs, null)
})

test('quality monitor counts sent input messages and tracks the outbound buffered maximum', () => {
  const monitor = new QualityMonitor()
  monitor.sendBuffered(undefined)
  monitor.sendBuffered(-1)
  monitor.sendBuffered(Number.NaN)
  let status = monitor.sample(100, 20, 0, 0)
  assert.equal(status.inputMessagesSent, null)
  assert.equal(status.sendBufferedMaxBytes, null)
  monitor.input(200, true) // key
  monitor.sendBuffered(120)
  monitor.input(210, false) // a plain pointer move is still a sent message
  monitor.sendBuffered(64)
  monitor.input(220, true)
  monitor.sendBuffered(300)
  monitor.sendBuffered(200)
  status = monitor.sample(1000, 20, 0, 0)
  assert.equal(status.inputMessagesSent, 3)
  assert.equal(status.sendBufferedMaxBytes, 300)
  status = monitor.sample(2000, 20, 0, 0)
  // Input observation stays sticky across samples; the queue read does not.
  assert.equal(status.inputMessagesSent, 0)
  assert.equal(status.sendBufferedMaxBytes, null)
  monitor.resetPresentation()
  status = monitor.sample(3000, 20, 0, 0)
  assert.equal(status.inputMessagesSent, null)
})
