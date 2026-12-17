import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

// api/resources/web/yuv.js is a classic worker script, not a module. Run it in
// a vm sandbox with a stubbed worker surface so the message loop can be driven
// synchronously: setTimeout only queues the next run() tick.
function loadYuv(overrides = {}) {
  const posted = [];
  const warnings = [];
  const listeners = {};
  const timers = [];
  const context = {
    fetch: () => new Promise(() => {}),
    console: { log() {}, warn: (...args) => warnings.push(args.join(' ')) },
    self: {
      addEventListener: (type, fn) => {
        listeners[type] = fn;
      },
      postMessage: (message) => posted.push(message),
    },
    setTimeout: (fn) => {
      timers.push(fn);
    },
    ...overrides,
  };
  vm.runInNewContext(
    readFileSync(new URL('../api/resources/web/yuv.js', import.meta.url), 'utf8'),
    context
  );
  const tick = () => timers.shift()?.();
  return { posted, warnings, listeners, tick };
}

test('the yuv worker drops frames instead of posting undefined before wasm init', () => {
  const { posted, warnings, listeners, tick } = loadYuv();
  const frame = { y: {}, u: {}, v: {}, format: {} };

  listeners.message({ data: frame });
  tick();
  assert.deepEqual(posted, [null]);
  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /dropped frame before wasm init/);

  // A second early frame is dropped without repeating the notice.
  listeners.message({ data: frame });
  tick();
  assert.deepEqual(posted, [null, null]);
  assert.equal(warnings.length, 1);
});

test('the yuv worker still posts converted frames once wasm is ready', async () => {
  const exports = {
    memory: { buffer: new ArrayBuffer(64) },
    malloc: () => 0,
    free: () => {},
    yuv420_rgb24_std: () => 0,
  };
  const { posted, listeners, tick } = loadYuv({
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
  tick();
  assert.equal(posted.length, 1);
  // Cross-realm Uint8Array: check the shape, not instanceof.
  assert.equal(posted[0].byteLength, 2 * 2 * 4);
});
