import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

// api/resources/web/yuv.js is a classic worker script, not a module. Run it in
// a vm sandbox with a stubbed worker surface so the message loop can be driven
// synchronously.
function loadYuv(overrides = {}, suffix = '', rejectBitmapTransfer = false) {
  const posted = [];
  const transfers = [];
  const warnings = [];
  const listeners = {};
  const context = {
    fetch: () => new Promise(() => {}),
    console: { log() {}, warn: (...args) => warnings.push(args.join(' ')) },
    self: {
      addEventListener: (type, fn) => {
        listeners[type] = fn;
      },
      postMessage: (message, transfer) => {
        if (rejectBitmapTransfer && message.bitmap) throw new Error('bitmap transfer unsupported');
        posted.push(message);
        transfers.push(transfer || []);
      },
    },
    ...overrides,
  };
  vm.runInNewContext(
    readFileSync(new URL('../api/resources/web/yuv.js', import.meta.url), 'utf8') + suffix,
    context
  );
  const receive = listeners.message;
  listeners.message = ({data}) => receive({data: {presentationGeneration: 1, presentationVersion: 2, ...data}});
  return { posted, transfers, warnings, listeners };
}

test('the yuv worker drops frames instead of posting undefined before wasm init', () => {
  const { posted, warnings, listeners } = loadYuv();
  const frame = { y: {}, u: {}, v: {}, format: {} };

  listeners.message({ data: frame });
  assert.deepEqual(posted.map(x => x.pixels), [null]);
  assert.equal(posted[0].generation, 1);
  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /dropped frame before wasm init/);

  // A second early frame is dropped without repeating the notice.
  listeners.message({ data: frame });
  assert.deepEqual(posted.map(x => x.pixels), [null, null]);
  assert.equal(warnings.length, 1);
});

test('the yuv worker still posts converted frames once wasm is ready', async () => {
  const exports = {
    memory: { buffer: new ArrayBuffer(64) },
    malloc: () => 0,
    free: () => {},
    yuv420_rgb24_std: () => 0,
  };
  const { posted, listeners } = loadYuv({
    fetch: () => Promise.resolve({ arrayBuffer: () => Promise.resolve(new ArrayBuffer(8)) }),
    WebAssembly: { instantiate: () => Promise.resolve({ instance: { exports } }) },
  });
  // Let the fetch/instantiate promise chain install wasmExports.
  await new Promise((resolve) => setImmediate(resolve));

  listeners.message({
    data: {
      y: { bytes: new Uint8Array(4), stride: 2 },
      u: { bytes: new Uint8Array(1), stride: 1 },
      v: { bytes: new Uint8Array(1), stride: 1 },
      format: { width: 2, height: 2, displayWidth: 2, displayHeight: 2 },
    },
  });
  assert.equal(posted.length, 1);
  // Cross-realm Uint8Array: check the shape, not instanceof.
  assert.equal(posted[0].pixels.byteLength, 2 * 2 * 4);
});

const v3PixelsStub = '\nI420ToARGB = function () {' +
  ' var out = new Uint8Array(32); out[0] = 9; out[31] = 255; return out; };\n';
const v3Frame = { y: {}, u: {}, v: {}, format: { width: 4, height: 2 }, presentationGeneration: 7, presentationVersion: 3 };

test('the yuv worker v3 transfers an ImageBitmap built from converted pixels', async () => {
  let imageData;
  const bitmap = { width: 4, height: 2, closed: 0, close() { this.closed++; } };
  const { posted, transfers, listeners } = loadYuv({
    ImageData: class { constructor(pixels, width, height) { this.pixels = pixels; this.width = width; this.height = height; } },
    createImageBitmap: async data => {
      imageData = data;
      return bitmap;
    },
  }, v3PixelsStub);
  listeners.message({ data: v3Frame });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(posted.length, 1);
  assert.equal(posted[0].generation, 7);
  assert.equal(posted[0].bitmap, bitmap);
  assert.equal(posted[0].pixels, undefined);
  assert.equal(transfers[0].length, 1);
  assert.equal(transfers[0][0], bitmap);
  assert.equal(imageData.width, 4);
  assert.equal(imageData.height, 2);
  assert.equal(imageData.pixels[0], 9);
  assert.equal(imageData.pixels[31], 255);
  assert.equal(bitmap.closed, 0);
});

test('the yuv worker v3 falls back to transferred pixels when bitmap creation is unavailable or fails', async () => {
  const unavailable = loadYuv({}, v3PixelsStub);
  unavailable.listeners.message({ data: v3Frame });
  assert.equal(unavailable.posted.length, 1);
  assert.equal(unavailable.posted[0].generation, 7);
  assert.equal(unavailable.posted[0].pixels.byteLength, 32);
  assert.equal(unavailable.posted[0].pixels[0], 9);
  assert.equal(unavailable.transfers[0][0], unavailable.posted[0].pixels.buffer);

  const rejecting = loadYuv({
    ImageData: class { constructor(pixels, width, height) { Object.assign(this, { pixels, width, height }); } },
    createImageBitmap: () => Promise.reject(new Error('bitmap failed')),
  }, v3PixelsStub);
  rejecting.listeners.message({ data: v3Frame });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(rejecting.posted.length, 1);
  assert.equal(rejecting.posted[0].pixels.byteLength, 32);
  assert.equal(rejecting.posted[0].bitmap, undefined);
  assert.equal(rejecting.transfers[0][0], rejecting.posted[0].pixels.buffer);
});

test('the yuv worker v3 closes a bitmap on transfer failure and completes early drops with null', async () => {
  const bitmap = { width: 4, height: 2, closed: 0, close() { this.closed++; } };
  const { posted, transfers, listeners } = loadYuv({
    ImageData: class { constructor(pixels, width, height) { Object.assign(this, { pixels, width, height }); } },
    createImageBitmap: async () => bitmap,
  }, v3PixelsStub, true);
  listeners.message({ data: v3Frame });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(bitmap.closed, 1);
  assert.equal(posted.length, 1);
  assert.equal(posted[0].pixels.byteLength, 32);
  assert.equal(posted[0].bitmap, undefined);
  assert.equal(transfers[0][0], posted[0].pixels.buffer);

  const early = loadYuv();
  early.listeners.message({ data: v3Frame });
  assert.equal(early.posted.length, 1);
  assert.equal(early.posted[0].generation, 7);
  assert.equal(early.posted[0].pixels, null);
  assert.equal(early.warnings.length, 1);
});

test('the yuv worker recreates its heap view after malloc grows memory', async () => {
  const memory = new WebAssembly.Memory({ initial: 1 });
  let offset = 0;
  const exports = {
    memory,
    malloc(size) {
      memory.grow(1);
      const pointer = offset;
      offset += size;
      return pointer;
    },
    free() {},
    yuv420_rgb24_std(w, h, y, u, v, ys, vs, out) {
      const heap = new Uint8Array(memory.buffer);
      assert.deepEqual([...heap.slice(y, y + 4)], [10, 11, 12, 13]);
      assert.equal(heap[u], 20);
      assert.equal(heap[v], 30);
      heap[out] = 123;
    },
  };
  const { posted, listeners } = loadYuv({
    fetch: () => Promise.resolve({ arrayBuffer: () => Promise.resolve(new ArrayBuffer(8)) }),
    WebAssembly: { instantiate: () => Promise.resolve({ instance: { exports } }) },
  });
  await new Promise(resolve => setImmediate(resolve));
  listeners.message({ data: {
    y: { bytes: new Uint8Array([10, 11, 12, 13]), stride: 2 },
    u: { bytes: new Uint8Array([20]), stride: 1 },
    v: { bytes: new Uint8Array([30]), stride: 1 },
    format: { width: 2, height: 2 },
  } });
  assert.equal(posted[0].pixels[0], 123);
  assert.equal(posted[0].pixels[3], 255);
  const pages = memory.buffer.byteLength;
  listeners.message({ data: {
    y: { bytes: new Uint8Array([10, 11, 12, 13]), stride: 2 },
    u: { bytes: new Uint8Array([20]), stride: 1 },
    v: { bytes: new Uint8Array([30]), stride: 1 },
    format: { width: 2, height: 2 },
  } });
  assert.equal(memory.buffer.byteLength, pages); // same-size frames reuse buffers
  assert.equal(posted[1].pixels[0], 123);
  assert.equal(posted[1].pixels[3], 255);
});
