import test from 'node:test';
import assert from 'node:assert/strict';
import vm from 'node:vm';

const modUrl = new URL('../api/resources/web/js/src/webcodecs.js', import.meta.url);
const mod = await import(modUrl.href);
const CODECS = Object.fromEntries(Object.entries(mod.CODEC_STRINGS).map(([name, codec]) =>
  [name, { codec, optimizeForLatency: true }]));

// Run the shipped worker source against stub WebCodecs objects.
function loadWorker() {
  const posted = [];
  const chunks = [];
  const instances = [];
  let handler = null;
  class FakeVideoDecoder {
    constructor(callbacks) {
      this.callbacks = callbacks;
      this.config = null;
      this.decodeQueueSize = 0;
      this.state = 'configured';
      instances.push(this);
    }
    configure(cfg) { this.config = cfg; }
    decode(chunk) { chunks.push(chunk); }
    close() { this.state = 'closed'; }
  }
  class FakeChunk {
    constructor(init) { Object.assign(this, init); }
  }
  const sandbox = {
    VideoDecoder: FakeVideoDecoder,
    EncodedVideoChunk: FakeChunk,
    self: {
      addEventListener: (ev, cb) => { handler = cb; },
      postMessage: (m) => posted.push(m),
    },
  };
  vm.runInNewContext(mod.WEBCODEC_WORKER_SOURCE, sandbox);
  assert.equal(typeof handler, 'function');
  const send = (data) => handler({data});
  send({t: 'init', codecs: CODECS});
  const frame = (codec, key, pts) => send({t: 'frame', codec, data: new ArrayBuffer(2), key, pts});
  return {posted, chunks, instances, send, frame};
}

function fakeFrame() {
  return {
    codedWidth: 4, codedHeight: 2, displayWidth: 4, displayHeight: 2,
    visibleRect: {x: 0, y: 0, width: 4, height: 2},
    closed: false,
    allocationSize: () => 12,
    copyTo: async (buf) => {
      new Uint8Array(buf).fill(7);
      return [
        {stride: 4, offset: 0, allocationSize: 8},
        {stride: 2, offset: 8, allocationSize: 2},
        {stride: 2, offset: 10, allocationSize: 2},
      ];
    },
    close() { this.closed = true; },
  };
}

test('codec strings and preference order match the wire ranking', () => {
  assert.deepEqual(mod.CODEC_PREFERENCE, ['av1', 'vp9', 'h264', 'h265', 'vp8']);
  assert.equal(mod.CODEC_STRINGS.vp9, 'vp09.00.10.08');
  assert.equal(mod.CODEC_STRINGS.av1, 'av01.0.08M.08');
  assert.equal(mod.CODEC_STRINGS.h264, 'avc1.640033');
  assert.equal(mod.CODEC_STRINGS.h265, 'hev1.1.6.L93.B0');
  assert.equal(mod.CODEC_STRINGS.vp8, 'vp8');
  assert.equal(mod.MAX_DECODE_QUEUE, 30);
  // The worker's backpressure cap is the same constant, not a copy.
  assert.match(mod.WEBCODEC_WORKER_SOURCE, /var MAX_QUEUE = 30;/);
});

test('worker lazily configures the decoder for a codec on its first frame', () => {
  const w = loadWorker();
  assert.equal(w.instances.length, 0); // init alone creates nothing
  w.frame('vp9', true, 20);
  assert.equal(w.instances.length, 1);
  assert.equal(w.instances[0].config.codec, 'vp09.00.10.08');
  assert.equal(w.instances[0].config.optimizeForLatency, true);
});

test('worker drops deltas before a key frame and when the queue is full', () => {
  const w = loadWorker();
  w.frame('vp9', false, 10);
  assert.equal(w.chunks.length, 0);
  assert.deepEqual(w.posted.map((m) => m.t), ['need-key']);
  assert.equal(w.posted[0].codec, 'vp9');
  w.frame('vp9', true, 20);
  assert.equal(w.chunks.length, 1);
  assert.equal(w.chunks[0].type, 'key');
  assert.equal(w.chunks[0].timestamp, 20000); // pts ms -> microseconds
  w.instances[0].decodeQueueSize = 31;
  w.frame('vp9', false, 30);
  assert.equal(w.chunks.length, 1);
  assert.equal(w.posted.at(-1).t, 'need-key');
  // after a backpressure drop, deltas stay dropped until a key frame
  w.instances[0].decodeQueueSize = 0;
  w.frame('vp9', false, 40);
  assert.equal(w.chunks.length, 1);
  w.frame('vp9', true, 50);
  assert.equal(w.chunks.length, 2);
  assert.equal(w.chunks[1].timestamp, 50000);
});

test('worker extracts I420 planes in decode order and closes the frame', async () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  const frame = fakeFrame();
  w.instances[0].callbacks.output(frame);
  await new Promise((r) => setTimeout(r, 10));
  const yuv = w.posted.find((m) => m.t === 'yuv');
  assert.ok(yuv, 'yuv message posted');
  assert.equal(yuv.y.byteLength, 8);
  assert.equal(yuv.u.byteLength, 2);
  assert.equal(yuv.v.byteLength, 2);
  assert.equal(yuv.yStride, 4);
  assert.equal(yuv.uStride, 2);
  assert.equal(yuv.width, 4);
  assert.equal(yuv.displayWidth, 4);
  assert.equal(frame.closed, true);
  const shaped = mod.yuvFrameFromPlanes(yuv);
  assert.ok(shaped.y.bytes instanceof Uint8Array);
  assert.equal(shaped.format.chromaWidth, 2);
  assert.equal(shaped.format.displayHeight, 2);
});

test('worker sizes visible planes from visibleRect, not coded dimensions', async () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  // 4x2 visible region inside an 8x6 coded frame (alignment padding):
  // copyTo() only copies the visible rectangle.
  const frame = {
    codedWidth: 8, codedHeight: 6, displayWidth: 4, displayHeight: 2,
    visibleRect: {x: 2, y: 2, width: 4, height: 2},
    closed: false,
    allocationSize: () => 16 + 4 + 4,
    copyTo: async (buf) => {
      new Uint8Array(buf).fill(9);
      return [
        {stride: 8, offset: 0, allocationSize: 16},
        {stride: 4, offset: 16, allocationSize: 4},
        {stride: 4, offset: 20, allocationSize: 4},
      ];
    },
    close() { this.closed = true; },
  };
  w.instances[0].callbacks.output(frame);
  await new Promise((r) => setTimeout(r, 10));
  const yuv = w.posted.find((m) => m.t === 'yuv');
  assert.ok(yuv, 'yuv message posted');
  // Plane lengths are stride * visible rows: 8*2, 4*1, 4*1.
  assert.equal(yuv.y.byteLength, 16);
  assert.equal(yuv.u.byteLength, 4);
  assert.equal(yuv.v.byteLength, 4);
  assert.equal(yuv.yStride, 8);
  assert.equal(yuv.uStride, 4);
  assert.equal(yuv.width, 4);
  assert.equal(yuv.height, 2);
  assert.equal(yuv.chromaWidth, 2);
  assert.equal(yuv.chromaHeight, 1);
  assert.equal(yuv.cropLeft, 0);
  assert.equal(yuv.cropWidth, 4);
  assert.equal(yuv.displayWidth, 4);
  assert.equal(frame.closed, true);
});

test('worker clamps plane slices to the copyTo allocation size', async () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  const frame = {
    codedWidth: 4, codedHeight: 2, displayWidth: 4, displayHeight: 2,
    visibleRect: {x: 0, y: 0, width: 4, height: 2},
    closed: false,
    allocationSize: () => 10,
    copyTo: async (buf) => {
      new Uint8Array(buf).fill(5);
      // Y stride*rows would be 8*2=16 but the decoder reports only 10 bytes.
      return [
        {stride: 8, offset: 0, allocationSize: 10},
        {stride: 2, offset: 10, allocationSize: 2},
        {stride: 2, offset: 12, allocationSize: 2},
      ];
    },
    close() {},
  };
  w.instances[0].callbacks.output(frame);
  await new Promise((r) => setTimeout(r, 10));
  const yuv = w.posted.find((m) => m.t === 'yuv');
  assert.ok(yuv);
  assert.equal(yuv.y.byteLength, 10); // clamped, never reads past the plane
});

test('worker posts a per-codec fatal error when decode throws', () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  w.instances[0].decode = () => { throw new Error('boom'); };
  w.frame('vp9', true, 10);
  const err = w.posted.find((m) => m.t === 'error');
  assert.ok(err);
  assert.equal(err.codec, 'vp9');
  assert.match(err.message, /boom/);
  // dead codec stays dead in the worker; other codecs unaffected
  w.frame('vp9', true, 20);
  assert.equal(w.posted.filter((m) => m.t === 'error').length, 1);
  w.frame('av1', true, 30);
  assert.equal(w.instances.length, 2);
  assert.equal(w.instances[1].config.codec, 'av01.0.08M.08');
});

test('probe is secure-context gated and does not cache across displays or sessions', async () => {
  const seen = [];
  globalThis.isSecureContext = true;
  globalThis.VideoDecoder = {
    isConfigSupported: async (cfg) => {
      seen.push(cfg);
      assert.equal(cfg.optimizeForLatency, true);
      return { supported: true };
    },
  };
  try {
    const first = await mod.probeDecoding();
    assert.deepEqual(Object.keys(first.configs), mod.CODEC_PREFERENCE);
    assert.deepEqual(first.preference, mod.CODEC_PREFERENCE);
    assert.equal(first.configs.h264.hardwareAcceleration, 'prefer-hardware');
    assert.equal(seen.length, 10);
    await mod.probeDecoding({ width: 1920, height: 1080 });
    assert.equal(seen.length, 20);
    assert.ok(seen.slice(10).every(c => c.codedWidth === 1920 && c.codedHeight === 1080));
    globalThis.isSecureContext = false;
    assert.deepEqual((await mod.probeDecoding()).configs, {});
    assert.equal(seen.length, 20);
  } finally {
    delete globalThis.isSecureContext;
    delete globalThis.VideoDecoder;
  }
});

test('Auto ranks smooth, efficient codecs, but only advertises supported WebCodecs profiles', async () => {
  const originalNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  const mediaQueries = [];
  globalThis.isSecureContext = true;
  globalThis.VideoDecoder = {
    isConfigSupported: async cfg => {
      if (cfg.codec === mod.CODEC_STRINGS.av1) return { supported: false };
      if (cfg.codec === mod.CODEC_STRINGS.h264 && cfg.hardwareAcceleration) throw Error('hint rejected');
      if (cfg.codec === mod.CODEC_STRINGS.h265 && cfg.codedWidth > 1920) return { supported: false };
      return { supported: true };
    },
  };
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: {
    mediaCapabilities: { decodingInfo: async ({ type, video }) => {
      assert.equal(type, 'file');
      mediaQueries.push(video);
      if (video.contentType.includes(mod.CODEC_STRINGS.h264)) return { supported: true, smooth: true, powerEfficient: true };
      if (video.contentType.includes(mod.CODEC_STRINGS.vp9)) return { supported: true, smooth: false, powerEfficient: false };
      if (video.contentType.includes(mod.CODEC_STRINGS.h265)) return { supported: false };
      throw Error('media query rejected');
    } },
  } });
  try {
    const result = await mod.probeDecoding({ width: 1920, height: 1080 }, { framerate: 60, bitrate: 4000000 });
    assert.equal(result.configs.h264.hardwareAcceleration, undefined);
    assert.equal(result.configs.av1, undefined);
    assert.deepEqual(result.preference, ['h264', 'h265', 'vp8', 'vp9']);
    assert.ok(mediaQueries.every(v => v.width === 1920 && v.height === 1080 && v.framerate === 60 && v.bitrate === 4000000));
    const build = (dead, explicit) => mod.buildSupportedDecoding(result.configs, dead, explicit, result.preference);
    assert.equal(build([], 'auto').prefer, 2);
    assert.equal(build([], 'vp9').prefer, 1);
    assert.equal(build([], 'h265').prefer, 3);
    assert.equal(build([], 'av1').ability_av1, 0);
    assert.equal(build([], 'av1').prefer, 2);
    assert.equal(build(['h264'], 'auto').prefer, 3);
    assert.equal(build(['h264'], 'h264').prefer, 3);
    const larger = await mod.probeDecoding({ width: 3840, height: 2160 });
    assert.equal(larger.configs.h265, undefined);
    assert.equal(mod.buildSupportedDecoding(larger.configs, [], 'h265', larger.preference).ability_h265, 0);
  } finally {
    delete globalThis.isSecureContext;
    delete globalThis.VideoDecoder;
    if (originalNavigator) Object.defineProperty(globalThis, 'navigator', originalNavigator);
    else delete globalThis.navigator;
  }
});

test('worker uses accepted configuration updates only for future lazy decoders', () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  const existing = w.instances[0].config;
  const h264 = { ...CODECS.h264, codedWidth: 1920, codedHeight: 1080, hardwareAcceleration: 'prefer-hardware' };
  w.send({ t: 'init', codecs: { ...CODECS, h264 } });
  w.frame('h264', true, 0);
  assert.equal(w.instances[1].config, h264);
  assert.equal(w.instances[0].config, existing);
  assert.equal(w.instances.length, 2);
});

test('advertisement builder encodes ranking, dead codecs and the OGV VP9 baseline', () => {
  const all = {av1: true, vp9: true, h264: true, h265: true, vp8: true};
  let sd = mod.buildSupportedDecoding(all, []);
  assert.deepEqual(
    {vp9: sd.ability_vp9, av1: sd.ability_av1, h264: sd.ability_h264, h265: sd.ability_h265, vp8: sd.ability_vp8},
    {vp9: 1, av1: 1, h264: 1, h265: 1, vp8: 1},
  );
  assert.equal(sd.prefer, 5); // AV1 first
  assert.equal(sd.prefer_chroma, 0); // I420 only

  sd = mod.buildSupportedDecoding({av1: false, vp9: true, h264: true, h265: false, vp8: true}, []);
  assert.equal(sd.ability_av1, 0); // never advertise an unprobed codec
  assert.equal(sd.prefer, 1); // VP9 next

  sd = mod.buildSupportedDecoding(all, ['av1', 'vp9']);
  assert.equal(sd.ability_av1, 0); // dead this session
  assert.equal(sd.ability_vp9, 1); // OGV still guarantees VP9
  assert.equal(sd.prefer, 2); // H264 next alive

  sd = mod.buildSupportedDecoding(null, []);
  assert.deepEqual(
    {vp9: sd.ability_vp9, av1: sd.ability_av1, h264: sd.ability_h264, h265: sd.ability_h265, vp8: sd.ability_vp8, prefer: sd.prefer},
    {vp9: 1, av1: 0, h264: 0, h265: 0, vp8: 0, prefer: 1},
  );
});

test('per-codec key gating is independent (av1 delta dropped while vp9 decodes)', () => {
  const w = loadWorker();
  w.frame('av1', false, 10); // av1 awaiting key: dropped
  assert.equal(w.chunks.length, 0);
  w.frame('vp9', true, 10); // vp9 has its own decoder + gate
  assert.equal(w.chunks.length, 1);
  const vp9dec = w.instances.find((d) => d.config.codec === 'vp09.00.10.08');
  const av1dec = w.instances.find((d) => d.config.codec === 'av01.0.08M.08');
  assert.ok(vp9dec && av1dec && vp9dec !== av1dec);
  w.frame('av1', false, 20); // still awaiting av1 key
  assert.equal(w.chunks.length, 1);
  w.frame('av1', true, 30);
  assert.equal(w.chunks.length, 2);
  assert.equal(w.chunks[1].timestamp, 30000);
  // queue pressure on av1 does not gate vp9
  av1dec.decodeQueueSize = 99;
  w.frame('av1', false, 40);
  w.frame('vp9', false, 40);
  assert.equal(w.chunks.length, 3);
});


test('manual codec preference never advertises an unsupported or dead codec', () => {
  const all = {av1: true, vp9: true, h264: true, h265: true, vp8: true};
  assert.equal(mod.buildSupportedDecoding(all, [], 'h264').prefer, 2);
  assert.equal(mod.buildSupportedDecoding(all, [], 'h265').prefer, 3);
  assert.equal(mod.buildSupportedDecoding(all, ['h264'], 'h264').prefer, 5);
  assert.equal(mod.buildSupportedDecoding({av1: true}, [], 'vp9').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(null, [], 'av1').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(all, [], 'unknown').prefer, 5);
});
