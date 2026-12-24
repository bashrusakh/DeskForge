import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

// Bun resolves @core through web-client-ui/tsconfig.json, exactly as Vite does.
const { SessionFrameSink } = await import('../src/session/frame-bus.ts')

const frame = (width, height) => ({
  format: { width, height, cropWidth: width, cropHeight: height, cropLeft: 0, cropTop: 0, displayWidth: width, displayHeight: height },
  ...Object.fromEntries(['y','u','v'].map(k => [k, {bytes: new Uint8Array(width * height), stride: width}]))
})

test('WebGL: equal-sized frames from a new generation notify only after draw', () => {
  const previous = globalThis.YUVCanvas
  const order = []
  globalThis.YUVCanvas = {
    WebGLFrameSink: { isAvailable: () => true, contextForCanvas: () => ({isContextLost: () => false, getExtension: () => null}) },
    attach: () => ({ drawFrame: () => order.push('draw') }),
  }
  try {
    const sink = new SessionFrameSink()
    sink.attach({getContext: () => ({})}, {})
    sink.onFormat(format => order.push(format.generation))
    sink.setGeneration(1)
    sink.draw(frame(1920, 1080))
    sink.draw(frame(1920, 1080))
    sink.setGeneration(2)
    sink.draw(frame(1920, 1080))
    assert.deepEqual(order, ['draw', 1, 'draw', 'draw', 2])
    sink.detach()
  } finally {
    if (previous === undefined) delete globalThis.YUVCanvas
    else globalThis.YUVCanvas = previous
  }
})

test('software path: no submission or stale worker reply can report a presented frame', () => {
  const original = Object.fromEntries(['Worker', 'ImageData', 'document', 'window', 'YUVCanvas'].map(k => [k, Object.getOwnPropertyDescriptor(globalThis, k)]))
  const set = (key, value) => Object.defineProperty(globalThis, key, { configurable: true, writable: true, value })
  let worker
  const messages = []
  const draws = []
  const presented = []
  const canvas = {
    width: 0, height: 0,
    getContext: () => ({
      putImageData: image => draws.push([image.width, image.height]),
      drawImage: (image, ...args) => draws.push([image.width, image.height, ...args]),
    }),
  }
  try {
    set('document', { baseURI: 'https://desk.example/webclient/ui/' })
    set('window', { __DESKFORGE_WEB_ROOT__: '/webclient/' })
    set('YUVCanvas', undefined)
    set('Worker', class {
      constructor(url) { worker = this; assert.equal(url.searchParams.get('presentation'), '3') }
      postMessage(message) { messages.push(message) }
      terminate() {}
      reply(generation, width, height, bytes = width * height * 4) {
        this.onmessage({ data: { generation, width, height, pixels: new Uint8Array(bytes) } })
      }
      replyBitmap(generation, bitmap) {
        this.onmessage({ data: { generation, bitmap } })
      }
    })
    set('ImageData', class { constructor(pixels, width, height) { this.width = width; this.height = height } })
    const sink = new SessionFrameSink()
    sink.attach(canvas)
    sink.onFormat(format => presented.push(format))
    sink.setGeneration(1)
    sink.draw(frame(4, 2))
    assert.equal(messages[0].presentationGeneration, 1)
    assert.equal(messages[0].presentationVersion, 3)
    assert.deepEqual(presented, [])
    assert.deepEqual(draws, [])
    const old = worker
    sink.setGeneration(2)
    old.reply(1, 4, 2)
    assert.deepEqual(draws, [])
    sink.draw(frame(4, 2))
    sink.draw(frame(2, 2))
    assert.equal(messages.at(-1).presentationGeneration, 2)
    worker.reply(2, 4, 2, 8)
    assert.deepEqual(presented, [])
    // Coalescing may skip submissions; use the actual returned dimensions.
    worker.reply(2, 2, 2)
    assert.deepEqual(draws, [[2, 2]])
    assert.deepEqual(presented, [{ generation: 2, width: 2, height: 2, surface: '2d' }])
    assert.equal(canvas.width, 2)
    assert.equal(canvas.height, 2)
    sink.setGeneration(3)
    worker.reply(2, 4, 2)
    assert.deepEqual(draws, [[2, 2]])
    sink.draw(frame(4, 2))
    const live = worker
    assert.equal(messages.at(-1).presentationGeneration, 3)
    const bitmap = { width: 4, height: 2, closed: 0, close() { this.closed++ } }
    live.replyBitmap(3, bitmap)
    assert.equal(bitmap.closed, 1)
    assert.deepEqual(draws.at(-1), [4, 2, 0, 0, 4, 2])
    assert.deepEqual(presented.at(-1), { generation: 3, width: 4, height: 2, surface: '2d' })
    assert.equal(canvas.width, 4)
    assert.equal(canvas.height, 2)
    sink.setGeneration(4)
    const staleBitmap = { width: 4, height: 2, closed: 0, close() { this.closed++ } }
    live.replyBitmap(3, staleBitmap)
    assert.equal(staleBitmap.closed, 1)
    sink.detach()
    const detachedBitmap = { width: 4, height: 2, closed: 0, close() { this.closed++ } }
    live.replyBitmap(4, detachedBitmap)
    assert.equal(detachedBitmap.closed, 1)
    assert.deepEqual(presented, [
      { generation: 2, width: 2, height: 2, surface: '2d' },
      { generation: 3, width: 4, height: 2, surface: '2d' },
    ])
    assert.deepEqual(draws, [[2, 2], [4, 2, 0, 0, 4, 2]])
  } finally {
    for (const [key, descriptor] of Object.entries(original)) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor)
      else delete globalThis[key]
    }
  }
})

test('SessionFrameSink exposes latest presentation metrics and resets them with take/reset', () => {
  const canvas = {
    width: 0, height: 0,
    getContext: () => ({ drawImage() {} }),
  }
  const sink = new SessionFrameSink()
  sink.attach(canvas)
  sink.setGeneration(1)
  assert.deepEqual(sink.takePresentationMetrics(), {
    drawAvgMs: null, drawMaxMs: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
  })
  assert.equal(sink.drawNativeFrame({ displayWidth: 1280, displayHeight: 720 }), true)
  assert.equal(sink.takePresentedFrames(), 1)
  const metrics = sink.takePresentationMetrics()
  assert.equal(metrics.presentationSurface, '2d')
  assert.equal(metrics.canvasWidth, 1280)
  assert.equal(metrics.canvasHeight, 720)
  assert.equal(typeof metrics.drawAvgMs, 'number')
  assert.equal(typeof metrics.drawMaxMs, 'number')
  assert.ok(metrics.drawAvgMs >= 0 && metrics.drawMaxMs >= metrics.drawAvgMs)
  assert.deepEqual(sink.takePresentationMetrics(), {
    drawAvgMs: null, drawMaxMs: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
  })
  assert.equal(sink.drawNativeFrame({ displayWidth: 640, displayHeight: 360 }), true)
  sink.reset()
  assert.deepEqual(sink.takePresentationMetrics(), {
    drawAvgMs: null, drawMaxMs: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
  })
  sink.detach()
})

test('YUV worker echoes the actual coalesced generation and preserves legacy reply', () => {
  const code = readFileSync(new URL('../../api/resources/web/yuv.js', import.meta.url), 'utf8')
  let receive
  const outputs = []
  const timers = []
  const context = {
    self: { addEventListener: (_, fn) => { receive = fn }, postMessage: value => outputs.push(value) },
    fetch: () => new Promise(() => {}),
    setTimeout: fn => timers.push(fn),
    console: { log() {}, warn() {} },
    // Mock only WASM conversion, preserving the actual worker's coalescing
    // and message-handling code.
    __stub: input => new Uint8Array(input.format.displayWidth * input.format.displayHeight * 4),
  }
  runInNewContext(code + '\nI420ToARGB = __stub;', context)
  receive({ data: { ...frame(4, 2), presentationGeneration: 1 } })
  receive({ data: { ...frame(2, 2), presentationGeneration: 2 } })
  timers.shift()()
  assert.equal(outputs.length, 1)
  assert.equal(outputs[0].generation, 2)
  assert.equal(outputs[0].width, 2)
  assert.equal(outputs[0].height, 2)
  assert.equal(outputs[0].pixels.length, 16)
  receive({ data: frame(4, 2) })
  timers.shift()()
  assert.equal(outputs[1].length, 32)
  assert.equal(outputs[1].generation, undefined)
})
