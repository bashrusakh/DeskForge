import test from 'node:test'
import assert from 'node:assert/strict'
import { QualityMonitor } from '../../api/resources/web/js/src/quality-monitor.ts'

test('quality monitor samples actual video bytes and decoded frames using elapsed time', () => {
  const monitor = new QualityMonitor()
  monitor.video('h264', [{ data: new Uint8Array(1000) }])
  monitor.decoded()
  assert.deepEqual(monitor.sample(100, 0, 0, 0), {
    codec: 'h264', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: null, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null,
  })
  monitor.video('av1', [{ data: new Uint8Array(100000) }, { data: new Uint8Array(50000) }])
  for (let i = 0; i < 30; i++) monitor.decoded()
  assert.deepEqual(monitor.sample(1600, 35, 1000, 24), {
    codec: 'av1', decodedFps: 20, presentedFps: 16, videoKbps: 800, delayMs: 35, targetKbps: 1000,
    maxDecodeQueueSize: null, droppedFrames: null,
  })
  assert.deepEqual(monitor.sample(2600, 40, 1000, 0), {
    codec: 'av1', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 40, targetKbps: 1000,
    maxDecodeQueueSize: null, droppedFrames: null,
  })
})

test('quality monitor reports decode queue peak and dropped frames separately per sample', () => {
  const monitor = new QualityMonitor()
  assert.deepEqual(monitor.sample(100, 20, 0, 0), {
    codec: '', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null,
  })
  monitor.video('h264', [{ data: new Uint8Array(500) }])
  monitor.decodeQueueSize(12)
  monitor.decodeQueueSize(31)
  monitor.dropped()
  monitor.dropped(2)
  for (let i = 0; i < 10; i++) monitor.decoded()
  assert.deepEqual(monitor.sample(1100, 20, 0, 5), {
    codec: 'h264', decodedFps: 10, presentedFps: 5, videoKbps: 4, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: 31, droppedFrames: 3,
  })
  monitor.decodeQueueSize(0)
  assert.deepEqual(monitor.sample(2100, 20, 0, 0), {
    codec: 'h264', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: 0, droppedFrames: 0,
  })
  assert.deepEqual(monitor.sample(3100, 20, 0, 0), {
    codec: 'h264', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 20, targetKbps: null,
    maxDecodeQueueSize: null, droppedFrames: null,
  })
})
