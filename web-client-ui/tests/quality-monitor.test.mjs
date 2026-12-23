import test from 'node:test'
import assert from 'node:assert/strict'
import { QualityMonitor } from '../../api/resources/web/js/src/quality-monitor.ts'

const emptyAttribution = {
  workerCoalescedFrames: null, mainCoalescedFrames: null,
  drawAvgMs: null, drawMaxMs: null, rafWaitAvgMs: null, rafWaitMaxMs: null,
  presentationPath: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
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
