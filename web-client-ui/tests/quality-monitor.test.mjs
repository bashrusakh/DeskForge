import test from 'node:test'
import assert from 'node:assert/strict'
import { QualityMonitor } from '../../api/resources/web/js/src/quality-monitor.ts'

test('quality monitor samples actual video bytes and decoded frames using elapsed time', () => {
  const monitor = new QualityMonitor()
  monitor.video('h264', [{ data: new Uint8Array(1000) }])
  monitor.decoded()
  assert.deepEqual(monitor.sample(100, 0, 0, 0), {
    codec: 'h264', decodedFps: null, presentedFps: null, videoKbps: null, delayMs: null, targetKbps: null,
  })
  monitor.video('av1', [{ data: new Uint8Array(100000) }, { data: new Uint8Array(50000) }])
  for (let i = 0; i < 30; i++) monitor.decoded()
  assert.deepEqual(monitor.sample(1600, 35, 1000, 24), {
    codec: 'av1', decodedFps: 20, presentedFps: 16, videoKbps: 800, delayMs: 35, targetKbps: 1000,
  })
  assert.deepEqual(monitor.sample(2600, 40, 1000, 0), {
    codec: 'av1', decodedFps: 0, presentedFps: 0, videoKbps: 0, delayMs: 40, targetKbps: 1000,
  })
})
