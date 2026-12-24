import test from 'node:test';
import { acceptsDisplayFrame } from '../api/resources/web/js/src/display-protocol.ts';
import * as message from '../api/resources/web/js/src/message.ts';
import assert from 'node:assert/strict';
import vm from 'node:vm';
import { readFileSync } from 'node:fs';

// Bun executes TypeScript directly; the vm worker source still needs plain JS.
const stripTypeScriptTypes = source => new Bun.Transpiler({ loader: 'ts' }).transformSync(source);

const modUrl = new URL('../api/resources/web/js/src/webcodecs.js', import.meta.url);
const mod = await import(modUrl.href);
const CODECS = Object.fromEntries(Object.entries(mod.CODEC_STRINGS).map(([name, codec]) =>
  [name, { codec, optimizeForLatency: true }]));

// Run the shipped worker source against stub WebCodecs objects.
function loadWorker(native = false, rejectTransfer = false, createBitmap, options = {}) {
  const posted = [];
  const transfers = [];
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
    createImageBitmap: createBitmap,
    OffscreenCanvas: options.OffscreenCanvas,
    self: {
      addEventListener: (ev, cb) => { handler = cb; },
      postMessage: (m, transfer) => {
        if (rejectTransfer && m.t === 'native') throw new Error('transfer unsupported');
        if (options.rejectRasterTransfer && m.t === 'raster') throw new Error('raster transfer unsupported');
        posted.push(m);
        transfers.push(transfer || []);
      },
    },
  };
  vm.runInNewContext(mod.WEBCODEC_WORKER_SOURCE, sandbox);
  assert.equal(typeof handler, 'function');
  const send = (data) => handler({data});
  send({t: 'init', codecs: CODECS, native});
  let active = null, generation = 0;
  const select = codec => {
    if (codec === active) return;
    active = codec;
    send({t: 'select', codec, generation: ++generation});
  };
  const frame = (codec, key, pts) => {
    select(codec);
    send({t: 'frame', codec, data: new ArrayBuffer(2), key, pts});
  };
  return {posted, transfers, chunks, instances, send, frame, select};
}

function fakeFrame() {
  return {
    format: 'I420',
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
    close() { this.closed = true; this.closeCount = (this.closeCount || 0) + 1; },
  };
}

function fakeOffscreenCanvas({ context = true, draw = true, transfer = true, noTransfer = false } = {}) {
  const canvases = [], bitmaps = [];
  class OffscreenCanvas {
    constructor(width, height) {
      this.width = width; this.height = height;
      this.draws = [];
      canvases.push(this);
    }
    getContext(kind, options) {
      if (!context || kind !== '2d') return null;
      this.options = options;
      return { drawImage: (...args) => {
        if (!draw) throw new Error('draw failed');
        this.draws.push(args);
      } };
    }
    transferToImageBitmap() {
      if (!transfer) throw new Error('transfer failed');
      const bitmap = { width: this.width, height: this.height, closed: 0, close() { this.closed++; } };
      bitmaps.push(bitmap);
      return bitmap;
    }
  }
  if (noTransfer) OffscreenCanvas.prototype.transferToImageBitmap = undefined;
  return { OffscreenCanvas, canvases, bitmaps };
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
  assert.equal(yuv.y.buffer, yuv.u.buffer);
  assert.equal(yuv.y.buffer, yuv.v.buffer);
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
    format: 'I420',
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

test('worker rejects a truncated I420 layout and releases the frame', async () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  const frame = {
    format: 'I420',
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
    close() { this.closed = true; },
  };
  w.instances[0].callbacks.output(frame);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(w.posted.some(m => m.t === 'yuv'), false);
  assert.match(w.posted.find(m => m.t === 'error').message, /Invalid I420 plane layout/);
  assert.equal(frame.closed, true);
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

test('Auto advertises supported profiles with Auto prefer; probe ranking guides explicit fallback', async () => {
  const originalNavigator = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  const mediaQueries = [];
  globalThis.isSecureContext = true;
  globalThis.VideoDecoder = {
    isConfigSupported: async cfg => {
      if (cfg.codec.startsWith('av01.')) return { supported: false };
      if (cfg.codec.startsWith('avc1.') && cfg.hardwareAcceleration) throw Error('hint rejected');
      if (cfg.codec.startsWith('hev1.') && cfg.codedWidth > 1920) return { supported: false };
      return { supported: true };
    },
  };
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: {
    mediaCapabilities: { decodingInfo: async ({ type, video }) => {
      assert.equal(type, 'file');
      mediaQueries.push(video);
      if (video.contentType.includes('avc1.')) return { supported: true, smooth: true, powerEfficient: true };
      if (video.contentType.includes('vp09.')) return { supported: true, smooth: false, powerEfficient: false };
      if (video.contentType.includes('hev1.')) return { supported: false };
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
    assert.equal(build([], 'auto').prefer, 0);
    assert.equal(build([], 'vp9').prefer, 1);
    assert.equal(build([], 'h265').prefer, 3);
    assert.equal(build([], 'av1').ability_av1, 0);
    assert.equal(build([], 'av1').prefer, 2);
    assert.equal(build(['h264'], 'auto').prefer, 0);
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

test('worker retains unchanged decoders and applies updated configurations at a key frame', () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  const existing = w.instances[0].config;
  const h264 = { ...CODECS.h264, codedWidth: 1920, codedHeight: 1080, hardwareAcceleration: 'prefer-hardware' };
  w.send({ t: 'init', codecs: { ...CODECS, h264 } });
  w.frame('h264', true, 0);
  assert.equal(w.instances[1].config, h264);
  assert.equal(w.instances[0].config, existing);
  assert.equal(w.instances.length, 2);
  const updated = { ...CODECS.vp9, codedWidth: 3840, codedHeight: 2160 };
  w.send({ t: 'init', codecs: { ...CODECS, h264, vp9: updated } });
  assert.equal(w.instances[0].state, 'closed');
  assert.equal(w.instances[1].state, 'configured');
  w.frame('vp9', false, 1);
  assert.equal(w.chunks.length, 2);
  w.frame('vp9', true, 2);
  assert.equal(w.instances[2].config, updated);
  assert.equal(w.chunks.length, 3);
});

test('advertisement builder sends Auto preference with abilities, dead codecs and the OGV VP9 baseline', () => {
  const all = {av1: true, vp9: true, h264: true, h265: true, vp8: true};
  let sd = mod.buildSupportedDecoding(all, []);
  assert.deepEqual(
    {vp9: sd.ability_vp9, av1: sd.ability_av1, h264: sd.ability_h264, h265: sd.ability_h265, vp8: sd.ability_vp8},
    {vp9: 1, av1: 1, h264: 1, h265: 1, vp8: 1},
  );
  assert.equal(sd.prefer, 0); // Auto lets the host choose
  assert.equal(sd.prefer_chroma, 0); // I420 only

  sd = mod.buildSupportedDecoding({av1: false, vp9: true, h264: true, h265: false, vp8: true}, []);
  assert.equal(sd.ability_av1, 0); // never advertise an unprobed codec
  assert.equal(sd.ability_h264, 1);
  assert.equal(sd.prefer, 0);

  sd = mod.buildSupportedDecoding(all, ['av1', 'vp9']);
  assert.equal(sd.ability_av1, 0); // dead this session
  assert.equal(sd.ability_vp9, 1); // OGV still guarantees VP9
  assert.equal(sd.prefer, 0);

  sd = mod.buildSupportedDecoding(null, []);
  assert.deepEqual(
    {vp9: sd.ability_vp9, av1: sd.ability_av1, h264: sd.ability_h264, h265: sd.ability_h265, vp8: sd.ability_vp8, prefer: sd.prefer},
    {vp9: 1, av1: 0, h264: 0, h265: 0, vp8: 0, prefer: 0},
  );
});

test('codec switches preserve independent key recovery and reject deltas on return', () => {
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
  // Queue pressure on AV1 cannot let an old VP9 reference frame cross
  // a stream boundary. VP9 can resume at its next key frame.
  w.instances.at(-1).decodeQueueSize = 99;
  w.frame('av1', false, 40);
  w.frame('vp9', false, 40);
  assert.equal(w.chunks.length, 2);
  assert.equal(vp9dec.state, 'closed');
  w.frame('vp9', true, 50);
  assert.equal(w.chunks.length, 3);
});


test('manual codec preference sends its enum and never advertises an unsupported or dead codec', () => {
  const all = {av1: true, vp9: true, h264: true, h265: true, vp8: true};
  assert.equal(mod.buildSupportedDecoding(all, [], 'auto').prefer, 0);
  assert.equal(mod.buildSupportedDecoding(all, [], 'vp9').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(all, [], 'h264').prefer, 2);
  assert.equal(mod.buildSupportedDecoding(all, [], 'h265').prefer, 3);
  assert.equal(mod.buildSupportedDecoding(all, [], 'vp8').prefer, 4);
  assert.equal(mod.buildSupportedDecoding(all, [], 'av1').prefer, 5);
  for (const [codec, value] of [['h264', 2], ['h265', 3], ['vp8', 4], ['av1', 5]]) {
    for (const [probed, dead] of [[{...all, [codec]: false}, []], [all, [codec]]]) {
      const built = mod.buildSupportedDecoding(probed, dead, codec);
      assert.equal(built['ability_' + codec], 0);
      assert.notEqual(built.prefer, value);
    }
  }
  assert.equal(mod.buildSupportedDecoding(all, ['h264'], 'h264').prefer, 5); // live fallback
  assert.equal(mod.buildSupportedDecoding(all, ['av1'], 'auto').prefer, 0);
  assert.equal(mod.buildSupportedDecoding(all, ['av1'], 'auto').ability_av1, 0);
  assert.equal(mod.buildSupportedDecoding({av1: true}, [], 'vp9').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(null, [], 'vp9').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(null, [], 'av1').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(all, [], 'unknown').prefer, 5);
});

test('peer codec support helper treats missing encoding as unrestricted and VP9 as implicit', () => {
  for (const codec of ['vp8', 'av1', 'h264', 'h265', 'vp9']) {
    assert.equal(mod.peerSupportsCodec(undefined, codec), true, codec);
    assert.equal(mod.peerSupportsCodec(null, codec), true, codec);
  }
  assert.equal(mod.peerSupportsCodec({ h264: false, h265: false, vp8: false, av1: false }, 'vp9'), true);
  for (const codec of ['vp8', 'av1', 'h264', 'h265']) {
    assert.equal(mod.peerSupportsCodec({ [codec]: true }, codec), true, codec);
    assert.equal(mod.peerSupportsCodec({ [codec]: false }, codec), false, codec);
  }
  assert.equal(mod.peerSupportsCodec({ av1: true }, 'h264'), false);
  assert.equal(mod.peerSupportsCodec({ h264: true }, 'unknown'), false);
  assert.equal(mod.peerSupportsCodec(undefined, 'unknown'), false);
});

test('explicit codec preference falls back to Auto when the peer cannot encode it', () => {
  const all = {av1: true, vp9: true, h264: true, h265: true, vp8: true};
  const host = { h264: false, h265: true, vp8: true, av1: false };
  const build = (preferred, probed = all, dead = [], encoding = host) =>
    mod.buildSupportedDecoding(probed, dead, preferred, mod.CODEC_PREFERENCE, encoding);
  assert.equal(build('h264').prefer, 0);
  assert.equal(build('h264').ability_h264, 1);
  assert.equal(build('av1').prefer, 0);
  assert.equal(build('h265').prefer, 3);
  assert.equal(build('vp8').prefer, 4);
  assert.equal(build('vp9', all, [], { h264: false, vp9: false }).prefer, 1);
  assert.equal(build('auto').prefer, 0);
  // Absent or partial encoding payloads preserve unrestricted behavior.
  assert.equal(mod.buildSupportedDecoding(all, [], 'h264').prefer, 2);
  assert.equal(build('h264', all, [], { vp8: true }).prefer, 0);
  // Client-unsupported, dead and unknown preferences keep their ranking fallback.
  assert.equal(build('h264', { av1: true }).prefer, 5);
  assert.equal(build('h264', all, ['h264']).prefer, 5);
  assert.equal(build('unknown').prefer, 5);
});


// Exercise the real Connection class with just its browser/transport
// boundaries stubbed, as with the shipped worker above. No socket or
// actual video hardware is required for these lifecycle regressions.
function loadConnection() {
  const source = readFileSync(new URL('../api/resources/web/js/src/connection.ts', import.meta.url), 'utf8');
  const start = source.indexOf('export default class Connection');
  const end = source.indexOf('// Server config is loaded', start);
  assert.ok(start >= 0 && end > start);
  const body = source.slice(start, end).replace('export default class Connection', 'class Connection');
  const pending = [];
  const advertisements = [];
  const pipelines = [];
  const inputs = [];
  const presentedAt = [];
  const buffered = [];
  let now = 1000;
  class FakePipeline {
    constructor(callbacks) { this.callbacks = callbacks; pipelines.push(this); }
    start(configs) { this.configs = configs; }
    setConfigs(configs) { this.configs = configs; }
    selectCodec(codec) { this.selected = codec; }
    close() { this.closed = true; }
  }
  class FakeQualityMonitor {
    resetPresentation() {}
    input(at, discrete) { inputs.push([at, discrete]); }
    framePresented(at) { presentedAt.push(at); }
    sendBuffered(bytes) { buffered.push(bytes); }
  }
  const formatTransportRoute = route => {
    if (route.transport === 'direct') return `direct (local ${route.local}, remote ${route.remote})`;
    if (route.local === undefined && route.remote === undefined) return 'relay';
    return `relay (local ${route.local ?? 'unknown'}, remote ${route.remote ?? 'unknown'})`;
  };
  const Connection = vm.runInNewContext(stripTypeScriptTypes(body) + '\nConnection;', {
    CODEC_PREFERENCE: mod.CODEC_PREFERENCE, CODEC_STRINGS: mod.CODEC_STRINGS,
    acceptsDisplayFrame,
    buildSupportedDecoding: mod.buildSupportedDecoding,
    peerSupportsCodec: mod.peerSupportsCodec,
    probeDecoding: display => new Promise(resolve => pending.push({ display, resolve })),
    WebCodecsPipeline: FakePipeline,
    QualityMonitor: FakeQualityMonitor,
    loadVp9: callback => callback({ close() {} }),
    toDecodePath: path => path,
    setPeer() {},
    failureText: error => String(error?.message || error),
    console: { info() {}, log() {}, warn() {} },
    performance: { now: () => now },
    message,
    mapKey: name => ({ key: name }),
    isDesktop: () => true,
    // The Connection class body reads these route helpers when a transport is
    // selected. This harness never drives a real transport, but keep the same
    // shape it would see.
    formatTransportRoute,
  });
  let resets = 0;
  const context = {
    id: 'peer', options: {}, secure: false, established: false,
    sink: { emit() {}, resetFrames() { resets++; } },
  };
  const conn = new Connection(context);
  conn._loginSent = true;
  conn._sendSupportedDecodingUpdate = () => advertisements.push(conn._supportedDecoding);
  conn._requestRefresh = () => {};
  const resolve = async (index, preference) => {
    const configs = Object.fromEntries(preference.map(c => [c, CODECS[c]]));
    pending[index].resolve({ configs, preference });
    await Promise.resolve();
  };
  return { conn, pending, advertisements, pipelines, resolve, resets: () => resets,
    inputs, presentedAt, buffered, setNow: value => { now = value; } };
}

test('connection rejects stale probes, retains fatal failures across displays and avoids redundant negotiation', async () => {
  const { conn, pending, advertisements, pipelines, resolve, resets } = loadConnection();
  conn.loadVideoDecoder(); // unsized probe still pending
  conn._setDecoderDisplay(0, 1920, 1080);
  conn._refreshDecodingCapabilities();
  await resolve(1, ['h264', 'vp9']);
  assert.equal(conn._supportedDecoding.prefer, 0); // Auto
  assert.equal(advertisements.length, 1);
  await resolve(0, ['av1', 'vp9']); // stale login-time probe
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(conn._supportedDecoding.ability_av1, 0);
  assert.equal(advertisements.length, 1);

  conn._usedCodecs.add('h264');
  conn._onCodecDead('h264', new Error('decoder failed'));
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(conn._supportedDecoding.ability_h264, 0);
  assert.equal(advertisements.length, 2);

  conn.handleMisc({ switch_display: { display: 1, width: 3840, height: 2160 } });
  assert.equal(pipelines[0].closed, true);
  assert.ok(resets() >= 2);
  assert.equal(pending.length, 3);
  assert.equal(conn._webcodecs, undefined); // never start with the old display's config
  assert.equal(conn._supportedDecoding.ability_h264, 0);
  await resolve(2, ['h264', 'vp9']);
  assert.ok(conn._webcodecs);
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(conn._supportedDecoding.ability_h264, 0);
  assert.equal(conn._supportedDecoding.ability_vp9, 1);
  assert.equal(advertisements.length, 2);

  conn.handleMisc({ switch_display: { display: 1, width: 3840, height: 2160 } });
  assert.equal(pending.length, 3); // same confirmed display, no capability churn
  assert.equal(advertisements.length, 2);

  conn.handleMisc({ switch_display: { display: 0, width: 1920, height: 1080 } });
  assert.equal(pending.length, 4);
  conn.close();
  await resolve(3, ['av1', 'vp9']);
  assert.equal(advertisements.length, 2); // closed generation cannot publish
});

test('connection sends Auto prefer and explicit codec changes with change detection', async () => {
  const { conn, advertisements, resolve } = loadConnection();
  conn.loadVideoDecoder();
  await resolve(0, mod.CODEC_PREFERENCE);
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 1);
  conn.setCodecPreference('h264');
  assert.equal(conn._supportedDecoding.prefer, 2);
  assert.equal(advertisements.length, 2);
  conn.setCodecPreference('h264'); // unchanged preference is not resent
  assert.equal(advertisements.length, 2);
  conn.setCodecPreference('auto');
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 3);
  conn.setCodecPreference('auto');
  assert.equal(advertisements.length, 3);
  // A dead codec still changes abilities while prefer remains Auto (0).
  conn._onCodecDead('h264', new Error('decoder failed'));
  assert.equal(conn._supportedDecoding.ability_h264, 0);
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 4);
  conn.setCodecPreference('h264'); // unavailable explicit codec is rejected
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 4);
});

test('connection wire-updates a host-supported codec preference and rejects peer-unsupported choices', async () => {
  const { conn, resolve } = loadConnection();
  delete conn._sendSupportedDecodingUpdate;
  const sent = [];
  conn._ws = {
    next: async () => { throw new Error('done'); },
    sendMessage: msg => sent.push(msg),
    close() {},
  };
  conn._peerInfo = { encoding: { h264: false, h265: false, vp8: true, av1: true } };
  conn.loadVideoDecoder();
  await resolve(0, mod.CODEC_PREFERENCE);
  sent.length = 0; // initial probe advertisement
  conn.setCodecPreference('h264'); // browser can decode; host cannot encode
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(conn.getOption('codec-preference'), undefined);
  assert.deepEqual(sent, []);
  conn.setCodecPreference('vp8');
  assert.equal(conn._supportedDecoding.prefer, 4);
  assert.equal(sent.length, 1);
  const decoded = message.Message.decode(message.Message.encode(sent[0]).finish());
  const wire = decoded.misc.option.supported_decoding;
  assert.equal(wire.prefer, 4);
  assert.deepEqual({
    vp9: wire.ability_vp9, av1: wire.ability_av1, h264: wire.ability_h264,
    h265: wire.ability_h265, vp8: wire.ability_vp8,
  }, { vp9: 1, av1: 1, h264: 1, h265: 1, vp8: 1 });
  conn.setCodecPreference('h265'); // unsupported by the host is ignored
  assert.equal(conn._supportedDecoding.prefer, 4);
  assert.equal(conn.getOption('codec-preference'), 'vp8');
  assert.equal(sent.length, 1);
  conn.setCodecPreference('auto');
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(sent.length, 2);
});

test('connection applies mid-session supported_encoding updates and re-advertises changed preferences', async () => {
  const { conn, advertisements, resolve } = loadConnection();
  const events = [];
  conn.context.sink.emit = event => events.push(event);
  conn._peerInfo = { encoding: { h264: true, h265: false, vp8: true, av1: true } };
  conn.loadVideoDecoder();
  await resolve(0, mod.CODEC_PREFERENCE);
  conn.setCodecPreference('h264');
  assert.equal(conn._supportedDecoding.prefer, 2);
  events.length = 0;
  advertisements.length = 0;
  const receive = encoding => {
    const wire = message.Message.decode(message.Message.encode(message.Message.fromPartial({
      misc: { supported_encoding: encoding },
    })).finish());
    conn.handleMisc(wire.misc);
    return wire.misc.supported_encoding;
  };

  const updated = receive({ h264: false, h265: false, vp8: true, av1: true });
  assert.equal(conn._peerInfo.encoding, updated);
  const supported = events.find(event => event.name === 'supported_encoding');
  assert.equal(supported?.payload, updated);
  assert.ok(events.some(event => event.name === 'available_codecs' && event.payload.includes('h264')));
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 1);
  assert.equal(advertisements[0].prefer, 0);

  receive({ h264: false, h265: false, vp8: true, av1: true }); // unchanged
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 1);

  receive({ h264: true, h265: false, vp8: true, av1: true }); // host support returns
  assert.equal(conn._supportedDecoding.prefer, 2);
  assert.equal(conn.getOption('codec-preference'), 'h264');
  assert.equal(advertisements.length, 2);
  assert.equal(advertisements[1].prefer, 2);

  conn._loginSent = false;
  receive({ h264: false, h265: false, vp8: true, av1: true });
  assert.equal(conn._supportedDecoding.prefer, 0);
  assert.equal(advertisements.length, 2);
});

test('worker withdrawal recreates a decoder at the next key frame', () => {
  const w = loadWorker();
  w.frame('h264', true, 0);
  const old = w.instances[0];
  w.send({ t: 'init', codecs: { vp9: CODECS.vp9 } });
  assert.equal(old.state, 'closed');
  w.send({ t: 'init', codecs: CODECS });
  w.frame('h264', false, 1);
  assert.equal(w.instances.length, 2);
  assert.equal(w.chunks.length, 1);
  w.frame('h264', true, 2);
  assert.equal(w.chunks.length, 2);
});


test('codec level follows the display size and workload rate, retaining the existing profiles', () => {
  const size = (codedWidth, codedHeight) => ({ codedWidth, codedHeight });
  const str = (codec, width, height, fps) => mod.codecStringForWorkload(codec, size(width, height), fps);
  assert.equal(str('vp9', 1920, 1080, 30), 'vp09.00.40.08');
  assert.equal(str('vp9', 3840, 2160, 60), 'vp09.00.51.08');
  assert.equal(str('av1', 3840, 2160, 60), 'av01.0.13M.08');
  assert.equal(str('h264', 1920, 1080, 30), 'avc1.640028');
  assert.equal(str('h264', 3840, 2160, 60), 'avc1.640034');
  assert.equal(str('h265', 1920, 1080, 30), 'hev1.1.6.L120.B0');
  assert.equal(str('h265', 3840, 2160, 60), 'hev1.1.6.L153.B0');
  assert.equal(str('vp9', 20000, 20000, 60), null);
  assert.equal(str('vp8', 1920, 1080, 30), 'vp8');
});

test('hardware-preferred decoder retries default once, then reports fatal failure', () => {
  const w = loadWorker();
  const config = { ...CODECS.h264, hardwareAcceleration: 'prefer-hardware' };
  w.send({ t: 'init', codecs: { h264: config } });
  w.frame('h264', true, 0);
  const first = w.instances[0];
  first.callbacks.error(Error('hardware failed'));
  assert.equal(first.state, 'closed');
  assert.equal(w.posted.at(-1).t, 'need-key');
  assert.equal(w.posted.filter(m => m.t === 'error').length, 0);
  w.frame('h264', false, 1);
  assert.equal(w.chunks.length, 1);
  w.frame('h264', true, 2);
  assert.equal(w.instances[1].config.hardwareAcceleration, undefined);
  w.instances[1].callbacks.error(Error('default failed'));
  assert.equal(w.posted.at(-1).t, 'error');
  w.frame('h264', true, 3);
  assert.equal(w.instances.length, 2);
});

test('withdrawn decoder cannot publish an in-flight frame or invalidate its replacement', async () => {
  const w = loadWorker();
  w.frame('vp9', true, 0);
  const old = w.instances[0];
  const frame = fakeFrame();
  let complete;
  frame.copyTo = () => new Promise(resolve => { complete = resolve; });
  old.callbacks.output(frame);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(typeof complete, 'function');
  w.send({ t: 'init', codecs: { vp9: { ...CODECS.vp9, codedWidth: 1920, codedHeight: 1080 } } });
  w.frame('vp9', true, 1);
  complete([{ stride: 4, offset: 0 }, { stride: 2, offset: 8 }, { stride: 2, offset: 10 }]);
  await new Promise(resolve => setImmediate(resolve));
  old.callbacks.error(Error('late error'));
  assert.equal(frame.closed, true);
  assert.equal(w.posted.some(m => m.t === 'yuv' || m.t === 'error'), false);
  assert.equal(w.instances[1].state, 'configured');
});

test('native transfer keeps only the latest pending decoded frame until consumed', () => {
  const w = loadWorker(true);
  w.frame('vp9', true, 0);
  const a = fakeFrame(), b = fakeFrame(), c = fakeFrame();
  a.copyTo = () => { throw new Error('unexpected extraction'); };
  for (const f of [a, b, c]) w.instances[0].callbacks.output(f);
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].frame, a);
  assert.equal(w.posted[0].coalesced, 0);
  assert.equal(b.closed, true);
  assert.equal(c.closed, false);
  w.send({t: 'consumed'});
  assert.equal(w.posted.length, 2);
  assert.equal(w.posted[1].frame, c);
  assert.equal(w.posted[1].decoded, 2);
  assert.equal(w.posted[1].coalesced, 1);
});

test('worker counts only pending-result replacements as coalescing, not select or teardown drops', () => {
  const w = loadWorker(true);
  w.frame('vp9', true, 0);
  const a = fakeFrame(), b = fakeFrame(), c = fakeFrame();
  for (const f of [a, b, c]) w.instances[0].callbacks.output(f);
  assert.equal(w.posted[0].coalesced, 0);
  assert.equal(b.closed, true);
  w.send({t: 'consumed'});
  assert.equal(w.posted[1].frame, c);
  assert.equal(w.posted[1].coalesced, 1);

  const selectedDrop = fakeFrame();
  w.instances[0].callbacks.output(selectedDrop); // awaiting consumed -> pending
  assert.equal(selectedDrop.closed, false);
  w.select(null);
  assert.equal(selectedDrop.closed, true);
  w.send({t: 'consumed'});
  w.frame('vp9', true, 1);
  const afterSelect = fakeFrame();
  w.instances.at(-1).callbacks.output(afterSelect);
  assert.equal(w.posted.at(-1).frame, afterSelect);
  assert.equal(w.posted.at(-1).coalesced, 1);

  const teardownDrop = fakeFrame();
  w.instances.at(-1).callbacks.output(teardownDrop); // awaiting consumed -> pending
  w.send({t: 'init', codecs: {...CODECS, vp9: {...CODECS.vp9, codedWidth: 3840}}});
  assert.equal(teardownDrop.closed, true);
  w.send({t: 'consumed'});
  w.frame('vp9', true, 2);
  const afterTeardown = fakeFrame();
  w.instances.at(-1).callbacks.output(afterTeardown);
  assert.equal(w.posted.at(-1).frame, afterTeardown);
  assert.equal(w.posted.at(-1).coalesced, 1);
});

test('unsupported native transfer falls back to bounded I420 extraction', async () => {
  const w = loadWorker(true, true);
  w.frame('vp9', true, 0);
  const frames = Array.from({length: 10}, fakeFrame);
  for (const f of frames) w.instances[0].callbacks.output(f);
  await new Promise(r => setTimeout(r, 10));
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].t, 'yuv');
  assert.equal(w.posted[0].decoded, 10);
  assert.ok(frames.slice(0, -1).every(f => f.closed));
  assert.equal(frames.at(-1).closed, false);
  w.send({t: 'consumed'});
  await new Promise(r => setTimeout(r, 10));
  assert.equal(w.posted.length, 2);
  assert.equal(frames.at(-1).closed, true);
});

test('display path failure switches subsequent output to I420', async () => {
  const w = loadWorker(true);
  w.frame('vp9', true, 0);
  const a = fakeFrame(), b = fakeFrame();
  w.instances[0].callbacks.output(a);
  w.instances[0].callbacks.output(b);
  w.send({t: 'consumed', fallback: true});
  await new Promise(r => setTimeout(r, 10));
  assert.equal(w.posted[1].t, 'yuv');
  assert.equal(b.closed, true);
});

test('obsolete codec output and pending frames are closed on a codec switch', () => {
  const w = loadWorker(true);
  w.frame('vp9', true, 0);
  const a = fakeFrame(), b = fakeFrame(), late = fakeFrame();
  w.instances[0].callbacks.output(a);
  w.instances[0].callbacks.output(b);
  w.frame('av1', true, 1);
  assert.equal(b.closed, true);
  w.instances[0].callbacks.output(late);
  assert.equal(late.closed, true);
  w.send({t: 'consumed'});
  assert.equal(w.posted.length, 1);
});

test('worker rasterizes native VideoFrames to ImageBitmaps and keeps one outstanding result', () => {
  const { OffscreenCanvas, canvases, bitmaps } = fakeOffscreenCanvas();
  const w = loadWorker(true, false, undefined, { OffscreenCanvas });
  w.frame('vp9', true, 0);
  const a = fakeFrame();
  w.instances[0].decodeQueueSize = 3;
  w.instances[0].callbacks.output(a);
  assert.equal(w.posted.length, 1);
  const first = w.posted[0];
  assert.equal(first.t, 'raster');
  assert.equal(first.codec, 'vp9');
  assert.equal(first.generation, 1);
  assert.equal(first.decoded, 1);
  assert.equal(first.queueSize, 3);
  assert.equal(first.frame, bitmaps[0]);
  assert.equal(w.transfers[0][0], first.frame);
  assert.equal(a.closed, true);
  assert.equal(a.closeCount, 1);
  assert.equal(canvases.length, 1);
  assert.equal(canvases[0].options.alpha, false);
  assert.deepEqual(canvases[0].draws, [[a, 0, 0, 4, 2]]);
  const b = fakeFrame(), c = fakeFrame();
  c.displayWidth = 8;
  c.displayHeight = 6;
  w.instances[0].callbacks.output(b);
  w.instances[0].callbacks.output(c);
  assert.equal(w.posted.length, 1);
  assert.equal(b.closed, true);
  assert.equal(b.closeCount, 1);
  assert.equal(c.closed, false);
  w.send({ t: 'consumed' });
  assert.equal(w.posted.length, 2);
  const second = w.posted[1];
  assert.equal(second.t, 'raster');
  assert.equal(second.decoded, 2);
  assert.equal(second.frame, bitmaps[1]);
  assert.equal(c.closed, true);
  assert.equal(c.closeCount, 1);
  assert.equal(canvases.length, 1);
  assert.equal(canvases[0].width, 8);
  assert.equal(canvases[0].height, 6);
  assert.deepEqual(canvases[0].draws[1], [c, 0, 0, 8, 6]);
  assert.equal(second.frame.width, 8);
  assert.equal(second.frame.height, 6);
});

test('worker falls back to native VideoFrame transfer when OffscreenCanvas rasterization is unavailable or fails', () => {
  const cases = [
    ['OffscreenCanvas missing', undefined],
    ['2D context missing', fakeOffscreenCanvas({ context: false })],
    ['transferToImageBitmap missing', fakeOffscreenCanvas({ noTransfer: true })],
    ['drawImage throws', fakeOffscreenCanvas({ draw: false })],
    ['transferToImageBitmap throws', fakeOffscreenCanvas({ transfer: false })],
  ];
  for (const [name, canvas] of cases) {
    const w = loadWorker(true, false, undefined, { OffscreenCanvas: canvas?.OffscreenCanvas });
    w.frame('vp9', true, 0);
    const first = fakeFrame();
    w.instances[0].callbacks.output(first);
    assert.equal(w.posted.length, 1, name);
    assert.equal(w.posted[0].t, 'native', name);
    assert.equal(w.posted[0].frame, first, name);
    assert.equal(first.closed, false, name);
    assert.equal(w.transfers[0][0], first, name);
    w.send({ t: 'consumed' });
    const second = fakeFrame();
    const canvasesBefore = canvas?.canvases.length || 0;
    w.instances[0].callbacks.output(second);
    assert.equal(w.posted[1].t, 'native', name);
    assert.equal(w.posted[1].frame, second, name);
    assert.equal(canvas?.canvases.length || 0, canvasesBefore, name);
  }
});

test('worker closes the rasterized bitmap and falls back when its transfer fails', () => {
  const { OffscreenCanvas, canvases, bitmaps } = fakeOffscreenCanvas();
  const w = loadWorker(true, false, undefined, { OffscreenCanvas, rejectRasterTransfer: true });
  w.frame('vp9', true, 0);
  const frame = fakeFrame();
  w.instances[0].callbacks.output(frame);
  assert.equal(bitmaps.length, 1);
  assert.equal(bitmaps[0].closed, 1);
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].t, 'native');
  assert.equal(w.posted[0].frame, frame);
  assert.equal(frame.closed, false);
  w.send({ t: 'consumed' });
  const next = fakeFrame();
  w.instances[0].callbacks.output(next);
  assert.equal(w.posted[1].t, 'native');
  assert.equal(canvases.length, 1);
});

test('raster presentation fallback keeps native, ImageBitmap and I420 paths in order', async () => {
  const { OffscreenCanvas, canvases } = fakeOffscreenCanvas();
  const image = { width: 4, height: 2, closed: 0, close() { this.closed++; } };
  const w = loadWorker(true, false, async (source, options) => {
    assert.equal(options.resizeWidth, 4);
    assert.equal(options.resizeHeight, 2);
    return image;
  }, { OffscreenCanvas });
  w.frame('vp9', true, 0);
  const a = fakeFrame();
  w.instances[0].callbacks.output(a);
  assert.equal(w.posted[0].t, 'raster');
  assert.equal(a.closed, true);
  w.send({ t: 'consumed', fallback: 'raster' });
  const b = fakeFrame();
  w.instances[0].callbacks.output(b);
  assert.equal(w.posted[1].t, 'native');
  assert.equal(w.posted[1].frame, b);
  assert.equal(b.closed, false);
  assert.equal(canvases.length, 1);
  w.send({ t: 'consumed', fallback: 'native' });
  const c = fakeFrame();
  w.instances[0].callbacks.output(c);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(w.posted[2].t, 'bitmap');
  assert.equal(w.posted[2].frame, image);
  assert.equal(w.posted[2].decoded, 1);
  assert.equal(c.closed, true);
  assert.equal(c.closeCount, 1);
  assert.equal(image.closed, 0);
  w.send({ t: 'consumed', fallback: 'bitmap' });
  const d = fakeFrame();
  w.instances[0].callbacks.output(d);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(w.posted[3].t, 'yuv');
  assert.equal(d.closed, true);
  assert.equal(d.closeCount, 1);
  assert.equal(canvases.length, 1);
});

test('worker leaves rasterization off when the main thread has no native presenter', async () => {
  const { OffscreenCanvas, canvases } = fakeOffscreenCanvas();
  const w = loadWorker(false, false, undefined, { OffscreenCanvas });
  w.frame('vp9', true, 0);
  const frame = fakeFrame();
  w.instances[0].callbacks.output(frame);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(w.posted[0].t, 'yuv');
  assert.equal(canvases.length, 0);
  assert.equal(frame.closed, true);
});

// Deterministic animation-frame queue for the deferred presentation path.
function fakeAnimationFrames() {
  let next = 1;
  const callbacks = new Map();
  const prior = {
    request: globalThis.requestAnimationFrame,
    cancel: globalThis.cancelAnimationFrame,
  };
  globalThis.requestAnimationFrame = (callback) => {
    const handle = next++;
    callbacks.set(handle, callback);
    return handle;
  };
  globalThis.cancelAnimationFrame = (handle) => { callbacks.delete(handle); };
  return {
    pending: () => callbacks.size,
    flush() {
      const batch = [...callbacks.values()];
      callbacks.clear();
      for (const callback of batch) callback();
    },
    restore() {
      if (prior.request === undefined) delete globalThis.requestAnimationFrame;
      else globalThis.requestAnimationFrame = prior.request;
      if (prior.cancel === undefined) delete globalThis.cancelAnimationFrame;
      else globalThis.cancelAnimationFrame = prior.cancel;
    },
  };
}

function fakePipelineWorker(onPost) {
  const priorWorker = globalThis.Worker;
  let worker;
  class FakeWorker {
    constructor() {
      worker = this;
      this.sent = [];
      this.transfers = [];
    }
    postMessage(message, transfer = []) {
      this.sent.push(message);
      this.transfers.push(transfer);
      onPost?.(message, transfer);
    }
    terminate() { this.terminated = true; }
  }
  globalThis.Worker = FakeWorker;
  return {
    worker: () => worker,
    restore() {
      if (priorWorker === undefined) delete globalThis.Worker;
      else globalThis.Worker = priorWorker;
    },
  };
}

function trackSlices(data, onSlice) {
  const slice = data.slice.bind(data);
  data.slice = (...args) => { onSlice(); return slice(...args); };
  return data;
}

test('results present at most once per animation frame and every result is answered', () => {
  const priorWorker = globalThis.Worker;
  let worker;
  class FakeWorker {
    constructor() { worker = this; this.sent = []; }
    postMessage(m) { this.sent.push(m); }
    terminate() { this.terminated = true; }
  }
  globalThis.Worker = FakeWorker;
  const raf = fakeAnimationFrames();
  try {
    const presented = [], converted = [], keys = [];
    let presentedCallbacks = 0;
    let drawFails = false;
    const pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: frame => { presented.push(frame); return !drawFails; },
      onYuvFrame: frame => converted.push(frame),
      onDecoded: () => {},
      onNeedKey: () => keys.push(1),
      onFramePresented: () => { presentedCallbacks++; },
      onError: () => assert.fail('unexpected error'),
    });
    const consumed = () => worker.sent.filter(m => m.t === 'consumed');
    const result = (type, extra = {}) => worker.onmessage({
      data: { t: type, codec: 'vp9', revision: 1, generation: 1, decoded: 1, ...extra },
    });
    pipeline.start(CODECS);
    pipeline.pushFrames('vp9', [{ data: new Uint8Array(2), key: true }]);
    const a = fakeFrame();
    result('native', { frame: a });
    // Held until the animation frame instead of drawing on message receipt.
    assert.equal(a.closed, false);
    assert.equal(consumed().length, 0);
    raf.flush();
    assert.equal(a.closed, true);
    assert.deepEqual(presented, [a]);
    assert.equal(consumed().length, 1);
    assert.equal(consumed()[0].fallback, false);

    // Two results within one refresh: only the newest is drawn, and both
    // are answered exactly once.
    const b = fakeFrame(), c = fakeFrame();
    result('native', { frame: b });
    result('native', { frame: c });
    assert.equal(b.closed, true);
    assert.equal(consumed().length, 2);
    raf.flush();
    assert.deepEqual(presented, [a, c]);
    assert.equal(c.closed, true);
    assert.equal(consumed().length, 3);

    // I420 results use the same presentation slot.
    result('yuv', {
      y: new Uint8Array(8), u: new Uint8Array(2), v: new Uint8Array(2),
      yStride: 4, uStride: 2, vStride: 2, width: 4, height: 2,
      chromaWidth: 2, chromaHeight: 1, displayWidth: 4, displayHeight: 2,
    });
    assert.equal(consumed().length, 3);
    raf.flush();
    assert.equal(converted.length, 1);
    assert.equal(converted[0].format.displayWidth, 4);
    assert.equal(consumed().length, 4);

    pipeline.setConfigs({ ...CODECS, vp9: { ...CODECS.vp9, codedWidth: 3840 } });
    const outdated = fakeFrame();
    result('native', { frame: outdated });
    assert.equal(outdated.closed, true);
    assert.equal(consumed().length, 5);
    assert.deepEqual(presented, [a, c]);
    pipeline.pushFrames('av1', [{ data: new Uint8Array(2), key: true }]);
    const old = fakeFrame();
    result('native', { frame: old });
    assert.equal(old.closed, true);
    pipeline.selectCodec(null); // OGV or unsupported stream
    pipeline.pushFrames('vp9', [{ data: new Uint8Array(2), key: true }]);
    const priorActivation = fakeFrame();
    result('native', { revision: 2, generation: 1, frame: priorActivation });
    assert.equal(priorActivation.closed, true);
    const current = fakeFrame();
    result('native', { revision: 2, generation: 4, frame: current });
    assert.equal(current.closed, false);
    drawFails = true;
    raf.flush();
    assert.equal(current.closed, true);
    assert.deepEqual(presented, [a, c, current]);
    // A failed draw keeps the existing fallback meaning.
    assert.equal(consumed().at(-1).fallback, 'native');
    assert.equal(keys.length, 1);

    // A generation change cancels the retained frame without drawing it.
    const cancelled = fakeFrame();
    result('native', { revision: 2, generation: 4, frame: cancelled });
    assert.equal(raf.pending(), 1);
    pipeline.selectCodec(null);
    assert.equal(cancelled.closed, true);
    assert.equal(consumed().length, 9);
    raf.flush();
    assert.deepEqual(presented, [a, c, current]);

    // Closing terminates the worker and releases a retained frame without
    // answering it.
    pipeline.selectCodec('vp9');
    const detached = fakeFrame();
    result('native', { revision: 2, generation: 6, frame: detached });
    pipeline.close();
    assert.equal(detached.closed, true);
    assert.equal(worker.terminated, true);
    assert.equal(consumed().length, 9);
    raf.flush();
    const late = fakeFrame();
    worker.onmessage({ data: { t: 'native', codec: 'av1', revision: 1, generation: 2, decoded: 1, frame: late } });
    assert.equal(late.closed, true);
    // Only the three results actually handed to the sink reported a presentation.
    assert.equal(presentedCallbacks, 3);
  } finally {
    if (priorWorker === undefined) delete globalThis.Worker;
    else globalThis.Worker = priorWorker;
    raf.restore();
  }
});

test('pipeline presents worker-rasterized bitmaps and settles each result once', () => {
  const priorWorker = globalThis.Worker;
  let worker;
  class FakeWorker {
    constructor() { worker = this; this.sent = []; }
    postMessage(m) { this.sent.push(m); }
    terminate() { this.terminated = true; }
  }
  globalThis.Worker = FakeWorker;
  const raf = fakeAnimationFrames();
  try {
    const presented = [], keys = [];
    let drawFails = false;
    const pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: frame => { presented.push(frame); return !drawFails; },
      onYuvFrame: () => assert.fail('unexpected yuv'),
      onDecoded: () => {},
      onNeedKey: () => keys.push(1),
      onError: () => assert.fail('unexpected error'),
    });
    pipeline.start(CODECS);
    pipeline.pushFrames('vp9', [{ data: new Uint8Array(2), key: true }]);
    const consumed = () => worker.sent.filter(m => m.t === 'consumed');
    const result = (type, extra = {}) => worker.onmessage({
      data: { t: type, codec: 'vp9', revision: 1, generation: 1, decoded: 1, ...extra },
    });
    const first = workerBitmap(4, 2);
    result('raster', { frame: first });
    assert.equal(first.closed, 0);
    assert.equal(consumed().length, 0);
    raf.flush();
    assert.deepEqual(presented, [first]);
    assert.equal(first.closed, 1);
    assert.deepEqual(consumed(), [{ t: 'consumed', fallback: false }]);
    const old = workerBitmap(4, 2), newest = workerBitmap(4, 2);
    result('raster', { frame: old });
    result('raster', { frame: newest });
    assert.equal(old.closed, 1);
    assert.equal(newest.closed, 0);
    assert.equal(consumed().length, 2);
    drawFails = true;
    raf.flush();
    assert.deepEqual(presented, [first, newest]);
    assert.equal(newest.closed, 1);
    assert.deepEqual(consumed()[2], { t: 'consumed', fallback: 'raster' });
    assert.equal(keys.length, 1);
    drawFails = false;
    const stale = workerBitmap(4, 2);
    result('raster', { frame: stale, generation: 99 });
    assert.equal(stale.closed, 1);
    assert.deepEqual(consumed()[3], { t: 'consumed', fallback: false });
    assert.deepEqual(presented, [first, newest]);
    const cancelled = workerBitmap(4, 2);
    result('raster', { frame: cancelled });
    pipeline.selectCodec(null);
    assert.equal(cancelled.closed, 1);
    assert.deepEqual(consumed()[4], { t: 'consumed', fallback: false });
    pipeline.close();
    const late = workerBitmap(4, 2);
    worker.onmessage({ data: { t: 'raster', codec: 'av1', revision: 1, generation: 2, decoded: 1, frame: late } });
    assert.equal(late.closed, 1);
    assert.equal(worker.terminated, true);
    assert.equal(consumed().length, 5);
    raf.flush();
    assert.deepEqual(presented, [first, newest]);
  } finally {
    if (priorWorker === undefined) delete globalThis.Worker;
    else globalThis.Worker = priorWorker;
    raf.restore();
  }
});

test('pipeline reports worker coalescing, animation-frame wait, path and main-thread coalescing', () => {
  const priorWorker = globalThis.Worker;
  let worker;
  class FakeWorker {
    constructor() { worker = this; this.sent = []; }
    postMessage(m) { this.sent.push(m); }
    terminate() { this.terminated = true; }
  }
  globalThis.Worker = FakeWorker;
  const raf = fakeAnimationFrames();
  try {
    let now = 100;
    const telemetry = [], waits = [], paths = [], coalesced = [], presented = [], presentedAt = [];
    const frame = tag => ({ tag, closed: false, close() { this.closed = true; } });
    const pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: value => { presented.push(value); return true; },
      onYuvFrame: value => { presented.push(value); },
      onDecoded: () => {},
      onNeedKey: () => {},
      onError: () => assert.fail('unexpected error'),
      onDecodeTelemetry: (queueSize, dropped, workerCoalesced) =>
        telemetry.push([queueSize, dropped, workerCoalesced]),
      onMainCoalesced: count => coalesced.push(count),
      onPresentationWait: ms => waits.push(ms),
      onPresentationPath: path => paths.push(path),
      onFramePresented: at => presentedAt.push(at),
      now: () => now,
    });
    pipeline.start(CODECS);
    pipeline.pushFrames('vp9', [{ data: new Uint8Array(2), key: true }]);
    const send = (type, extra = {}) => worker.onmessage({ data: {
      t: type, codec: 'vp9', revision: 1, generation: 1, decoded: 1, queueSize: 2, ...extra,
    } });

    const first = frame('first');
    now = 100;
    send('native', { frame: first, coalesced: 2 });
    assert.deepEqual(telemetry, [[2, undefined, 2]]);
    assert.equal(first.closed, false);
    now = 116;
    raf.flush();
    assert.deepEqual(presented.map(item => item.tag), ['first']);
    assert.deepEqual(waits, [16]);
    assert.deepEqual(paths, ['webcodecs:native']);
    assert.equal(first.closed, true);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 1);

    const old = frame('old'), newest = frame('newest');
    now = 200;
    send('raster', { frame: old, coalesced: 5 });
    now = 205;
    send('bitmap', { frame: newest, coalesced: 5 });
    assert.equal(old.closed, true);
    assert.deepEqual(coalesced, [1]);
    assert.deepEqual(telemetry.slice(0, 3), [[2, undefined, 2], [2, undefined, 3], [2, undefined, 0]]);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 2);
    now = 218;
    raf.flush();
    assert.deepEqual(presented.map(item => item.tag), ['first', 'newest']);
    assert.deepEqual(paths, ['webcodecs:native', 'webcodecs:bitmap']);
    assert.deepEqual(waits, [16, 13]);
    assert.equal(newest.closed, true);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 3);

    now = 300;
    send('yuv', {
      coalesced: 5,
      y: new Uint8Array(8), u: new Uint8Array(2), v: new Uint8Array(2),
      yStride: 4, uStride: 2, vStride: 2, width: 4, height: 2,
      chromaWidth: 2, chromaHeight: 1, displayWidth: 4, displayHeight: 2,
    });
    now = 305;
    raf.flush();
    assert.deepEqual(paths, ['webcodecs:native', 'webcodecs:bitmap', 'webcodecs:yuv']);
    assert.deepEqual(waits, [16, 13, 5]);
    assert.equal(presented.length, 3);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 4);

    const cancelled = frame('cancelled');
    send('native', { frame: cancelled, coalesced: 5 });
    pipeline.selectCodec(null);
    assert.equal(cancelled.closed, true);
    assert.deepEqual(coalesced, [1]);
    assert.equal(waits.length, 3);
    assert.equal(presented.length, 3);
    // Only the results presented on an animation frame reported their time.
    assert.deepEqual(presentedAt, [116, 218, 305]);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 5);
  } finally {
    if (priorWorker === undefined) delete globalThis.Worker;
    else globalThis.Worker = priorWorker;
    raf.restore();
  }
});

function loadCanvasSink(withWebGL = false, options = {}) {
  const source = readFileSync(new URL('../api/resources/web/js/src/frame-sink.ts', import.meta.url), 'utf8');
  const body = source.slice(source.indexOf('export interface YuvFormat')).replace(/export /g, '');
  const workers = [], drawn = [], sizes = [], surfaces = [], yuvDraws = [], created = [];
  let glLost = false, glReleased = false;
  const now = options.now ?? (() => Date.now());
  const draw = args => {
    options.onDraw?.(args);
    if (options.failDraw?.(args)) throw new Error('draw failed');
    drawn.push(args);
  };
  const gl = {
    isContextLost: () => glLost,
    getExtension: () => ({ loseContext: () => { glReleased = true; } }),
  };
  const legacyCanvas = { width: 0, height: 0, getContext: () => gl };
  class FakeWorker {
    constructor() { workers.push(this); this.sent = []; }
    postMessage(frame) { this.sent.push(frame); }
    reply(pixels) { this.onmessage({data: { generation: this.sent.at(-1).presentationGeneration, pixels }}); }
    replyBitmap(bitmap) { this.onmessage({data: { generation: this.sent.at(-1).presentationGeneration, bitmap }}); }
    terminate() { this.terminated = true; }
  }
  class FakeImageData {
    constructor(pixels, width, height) { Object.assign(this, { pixels, width, height }); }
  }
  const canvas = {
    width: 0, height: 0,
    getContext: () => ({
      drawImage: (...args) => draw(args),
      putImageData: (...args) => draw(args),
    }),
  };
  const ctx = {
    Worker: FakeWorker, ImageData: FakeImageData,
    console: { warn() {} },
    YUVCanvas: withWebGL ? {
      WebGLFrameSink: { isAvailable: () => true, contextForCanvas: () => gl },
      attach: canvas => {
        assert.equal(canvas, legacyCanvas);
        return { drawFrame: frame => {
          options.onYuvDraw?.(frame);
          yuvDraws.push(frame);
          canvas.width = frame.format.displayWidth;
          canvas.height = frame.format.displayHeight;
        } };
      },
    } : undefined,
    webAssetUrl: value => new URL(value, 'https://desk.example/'),
    document: { createElement: () => {
      const canvas = { width: 0, height: 0, getContext: () => ({ putImageData() {} }) };
      created.push(canvas);
      return canvas;
    } },
  };
  const Sink = vm.runInNewContext(stripTypeScriptTypes(body) + '\nCanvasFrameSink;', ctx);
  const sink = new Sink(({ width, height, surface }) => {
    sizes.push([width, height]);
    surfaces.push(surface);
  }, now);
  sink.attach(canvas, legacyCanvas);
  return { sink, canvas, legacyCanvas, workers, drawn, sizes, surfaces, yuvDraws, created,
    loseGL: () => { glLost = true; }, glReleased: () => glReleased };

}

function yuv(value, width = 4, height = 2, crop = {}) {
  const plane = (w, h) => ({ bytes: new Uint8Array(w * h).fill(value), stride: w });
  return {
    y: plane(width, height), u: plane(width / 2, height / 2), v: plane(width / 2, height / 2),
    format: {
      width, height, chromaWidth: width / 2, chromaHeight: height / 2,
      cropLeft: 0, cropTop: 0, cropWidth: width, cropHeight: height,
      displayWidth: width, displayHeight: height, ...crop,
    },
  };
}

test('canvas sink samples draw timing, latest surface and backing dimensions per interval', () => {
  let now = 0;
  let duration = 2;
  const { sink, workers } = loadCanvasSink(false, {
    now: () => now,
    onDraw: () => { now += duration; },
  });
  const empty = {
    drawAvgMs: null, drawMaxMs: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
  };
  const bitmap = (width, height) => ({ width, height, closed: 0, close() { this.closed++; } });
  assert.deepEqual({...sink.takePresentationMetrics()}, empty);

  duration = 2;
  assert.equal(sink.drawNativeFrame({ displayWidth: 10, displayHeight: 6 }), true);
  assert.deepEqual({...sink.takePresentationMetrics()}, {
    drawAvgMs: 2, drawMaxMs: 2, presentationSurface: '2d', canvasWidth: 10, canvasHeight: 6,
  });
  assert.deepEqual({...sink.takePresentationMetrics()}, empty);

  duration = 3;
  sink.draw(yuv(1));
  workers[0].replyBitmap(bitmap(4, 2));
  duration = 2;
  assert.equal(sink.drawNativeFrame({ displayWidth: 10, displayHeight: 6 }), true);
  assert.equal(workers[0].terminated, true);
  assert.deepEqual({...sink.takePresentationMetrics()}, {
    drawAvgMs: 2.5, drawMaxMs: 3, presentationSurface: '2d', canvasWidth: 10, canvasHeight: 6,
  });

  assert.equal(sink.drawNativeFrame({ displayWidth: 4, displayHeight: 2 }), true);
  sink.reset();
  assert.deepEqual({...sink.takePresentationMetrics()}, empty);
});

test('canvas sink excludes failed draws and reports WebGL backing dimensions', () => {
  let now = 0;
  const failed = loadCanvasSink(false, {
    now: () => now,
    onDraw: () => { now += 5; },
    failDraw: () => true,
  });
  assert.equal(failed.sink.drawNativeFrame({ displayWidth: 4, displayHeight: 2 }), false);
  assert.deepEqual({...failed.sink.takePresentationMetrics()}, {
    drawAvgMs: null, drawMaxMs: null, presentationSurface: null, canvasWidth: null, canvasHeight: null,
  });

  const webgl = loadCanvasSink(true, {
    now: () => now,
    onYuvDraw: () => { now += 7; },
  });
  webgl.sink.draw(yuv(1));
  assert.equal(webgl.legacyCanvas.width, 4);
  assert.equal(webgl.legacyCanvas.height, 2);
  assert.deepEqual({...webgl.sink.takePresentationMetrics()}, {
    drawAvgMs: 7, drawMaxMs: 7, presentationSurface: 'webgl', canvasWidth: 4, canvasHeight: 2,
  });
});

test('canvas sink bounds WASM conversion, owns queued planes and uses result dimensions', () => {
  const { sink, canvas, workers, drawn, sizes } = loadCanvasSink();
  sink.draw(yuv(1));
  sink.draw(yuv(2));
  const latest = yuv(3, 8, 4, { cropLeft: 2, cropWidth: 4, displayWidth: 6 });
  sink.draw(latest);
  latest.y.bytes.fill(99);
  const worker = workers[0];
  assert.equal(worker.sent.length, 1);
  assert.equal(sink.takePresentedFrames(), 0);
  worker.reply(new Uint8Array(4 * 2 * 4));
  assert.equal(canvas.width, 4);
  assert.equal(canvas.height, 2);
  assert.equal(worker.sent.length, 2);
  assert.equal(worker.sent[1].y.bytes[0], 3);
  worker.reply(new Uint8Array(8 * 4 * 4));
  assert.equal(canvas.width, 6);
  assert.equal(canvas.height, 4);
  assert.deepEqual(drawn[1].slice(1), [2, 0, 4, 4, 0, 0, 6, 4]);
  assert.deepEqual(sizes, [[4, 2], [6, 4]]);
  assert.equal(sink.takePresentedFrames(), 2);
});

test('native draw cancels older conversion and detach rejects late results', () => {
  const { sink, canvas, workers, drawn } = loadCanvasSink();
  sink.draw(yuv(1));
  sink.draw(yuv(2));
  const worker = workers[0];
  const native = { displayWidth: 10, displayHeight: 6 };
  assert.equal(sink.drawNativeFrame(native), true);
  assert.equal(worker.terminated, true);
  worker.reply(new Uint8Array(4 * 2 * 4));
  assert.equal(drawn.length, 1);
  assert.equal(drawn[0][0], native);
  assert.equal(canvas.width, 10);
  sink.draw(yuv(3));
  const next = workers[1];
  sink.detach();
  next.reply(new Uint8Array(4 * 2 * 4));
  assert.equal(next.terminated, true);
  assert.equal(drawn.length, 1);
});

test('canvas sink accepts an explicit dropped completion without wedging the queue', () => {
  const { sink, workers, drawn } = loadCanvasSink();
  sink.draw(yuv(1));
  sink.draw(yuv(2));
  const worker = workers[0];
  worker.reply(null);
  assert.equal(worker.sent.length, 2);
  assert.equal(drawn.length, 0);
  worker.reply(new Uint8Array(4 * 2 * 4));
  assert.equal(sink.takePresentedFrames(), 1);
});

const workerBitmap = (width, height) => ({
  width, height, closed: 0, close() { this.closed++; },
});

test('canvas sink draws worker ImageBitmaps for direct and cropped frames and closes them once', () => {
  const { sink, canvas, workers, drawn, sizes, surfaces, created } = loadCanvasSink();
  sink.draw(yuv(1));
  const worker = workers[0];
  assert.equal(worker.sent[0].presentationVersion, 3);
  const direct = workerBitmap(4, 2);
  worker.replyBitmap(direct);
  assert.equal(drawn[0][0], direct);
  assert.deepEqual(drawn[0].slice(1), [0, 0, 4, 2]);
  assert.equal(direct.closed, 1);
  assert.deepEqual(sizes, [[4, 2]]);
  assert.deepEqual(surfaces, ['2d']);
  assert.equal(created.length, 0);
  const latest = yuv(3, 8, 4, { cropLeft: 2, cropWidth: 4, displayWidth: 6 });
  sink.draw(latest);
  const cropped = workerBitmap(8, 4);
  worker.replyBitmap(cropped);
  assert.equal(canvas.width, 6);
  assert.equal(canvas.height, 4);
  assert.equal(drawn[1][0], cropped);
  assert.deepEqual(drawn[1].slice(1), [2, 0, 4, 4, 0, 0, 6, 4]);
  assert.equal(cropped.closed, 1);
  assert.equal(created.length, 0);
  assert.deepEqual(sizes, [[4, 2], [6, 4]]);
  assert.equal(sink.takePresentedFrames(), 2);
});

test('canvas sink closes stale, mismatched, reset and detached worker bitmaps without drawing', () => {
  const { sink, workers, drawn, created } = loadCanvasSink();
  sink.draw(yuv(1));
  sink.draw(yuv(2));
  const worker = workers[0];
  assert.equal(worker.sent.length, 1);
  const stale = workerBitmap(4, 2);
  worker.onmessage({ data: { generation: 99, bitmap: stale } });
  assert.equal(stale.closed, 1);
  assert.equal(drawn.length, 0);
  assert.equal(worker.sent.length, 2);
  const wrong = workerBitmap(5, 2);
  worker.replyBitmap(wrong);
  assert.equal(wrong.closed, 1);
  assert.equal(drawn.length, 0);
  sink.reset();
  const afterReset = workerBitmap(4, 2);
  worker.replyBitmap(afterReset);
  assert.equal(afterReset.closed, 1);
  sink.draw(yuv(3));
  const next = workers[1];
  assert.equal(workers.length, 2);
  sink.detach();
  const afterDetach = workerBitmap(4, 2);
  next.replyBitmap(afterDetach);
  assert.equal(afterDetach.closed, 1);
  assert.equal(drawn.length, 0);
  assert.equal(created.length, 0);
});

test('native and legacy WebGL draw directly to their own visible surfaces', () => {
  const { sink, workers, drawn, surfaces, yuvDraws, loseGL, glReleased } = loadCanvasSink(true);
  const frame = yuv(1);
  sink.draw(frame);
  assert.deepEqual(yuvDraws, [frame]);
  assert.equal(drawn.length, 0); // no legacy WebGL to 2D copy
  assert.equal(workers.length, 0);
  assert.deepEqual(surfaces, ['webgl']);
  const native = { displayWidth: 4, displayHeight: 2 };
  assert.equal(sink.drawNativeFrame(native), true);
  assert.equal(drawn[0][0], native);
  assert.deepEqual(surfaces, ['webgl', '2d']);
  sink.reset();
  sink.draw(frame);
  assert.deepEqual(surfaces, ['webgl', '2d', 'webgl']);
  loseGL();
  sink.draw(frame);
  assert.equal(workers.length, 1);
  workers[0].reply(new Uint8Array(4 * 2 * 4));
  assert.deepEqual(surfaces, ['webgl', '2d', 'webgl', '2d']);
  assert.equal(glReleased(), true);
  sink.detach();
});

test('native transfer failure uses browser bitmap conversion before I420', async () => {
  const image = { width: 8, height: 6, closed: false, close() { this.closed = true; } };
  const frame = fakeFrame();
  frame.format = 'NV12';
  frame.displayWidth = 8;
  frame.displayHeight = 6;
  frame.copyTo = () => { throw new Error('unexpected plane extraction'); };
  const w = loadWorker(true, true, async (source, options) => {
    assert.equal(source, frame);
    assert.equal(options.resizeWidth, 8);
    assert.equal(options.resizeHeight, 6);
    return image;
  });
  w.frame('vp9', true, 0);
  w.instances[0].callbacks.output(frame);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(w.posted[0].t, 'bitmap');
  assert.equal(w.posted[0].frame, image);
  assert.equal(frame.closed, true);
  assert.equal(image.closed, false);
});

test('obsolete bitmap is closed instead of transferred after decoder reconfiguration', async () => {
  let complete;
  const w = loadWorker(true, true, () => new Promise(resolve => { complete = resolve; }));
  w.frame('vp9', true, 0);
  const old = fakeFrame();
  w.instances[0].callbacks.output(old);
  const image = { closed: false, close() { this.closed = true; } };
  w.send({ t: 'init', codecs: { ...CODECS, vp9: { ...CODECS.vp9, codedWidth: 3840 } } });
  complete(image);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(old.closed, true);
  assert.equal(image.closed, true);
  assert.equal(w.posted.some(m => m.t === 'bitmap'), false);
});

test('returning to a codec after another presentation source discards old decoded output', () => {
  const w = loadWorker(true);
  w.frame('vp9', true, 0);
  const oldDecoder = w.instances[0];
  const a = fakeFrame(), b = fakeFrame();
  oldDecoder.callbacks.output(a);
  oldDecoder.callbacks.output(b);
  w.select(null); // OGV, unsupported codec, or other source
  assert.equal(b.closed, true);
  w.frame('vp9', false, 1);
  assert.equal(oldDecoder.state, 'closed');
  assert.equal(w.chunks.length, 1);
  const late = fakeFrame();
  oldDecoder.callbacks.output(late);
  assert.equal(late.closed, true);
  w.frame('vp9', true, 2);
  const current = fakeFrame();
  w.instances.at(-1).callbacks.output(current);
  w.send({t: 'consumed'});
  const outputs = w.posted.filter(m => m.t === 'native');
  assert.equal(outputs.length, 2);
  assert.equal(outputs[0].generation, 1);
  assert.equal(outputs[1].generation, 3);
  assert.equal(outputs[1].frame, current);
});
test('connection discards queued video from a previously confirmed display before decoding', () => {
  const { conn } = loadConnection();
  conn._peerInfo = { version: '1.2.4', current_display: 0 };
  conn._setDecoderDisplay(1, 1920, 1080);
  let acknowledged = 0;
  conn.sendVideoReceived = () => { acknowledged++; };
  // No decoder, quality monitor or first-frame callback may be touched.
  conn.handleVideoFrame({ display: 0 });
  assert.equal(acknowledged, 1);
  assert.notEqual(conn._firstFrame, true);
});

// ACK-contract fixture: the same real Connection with only the transport
// boundary stubbed. Acks, refresh requests and decoded-output notifications
// are recorded instead of sent, so each assertion observes exactly what
// handleVideoFrame did and in which order.
function loadAckConnection() {
  const { conn } = loadConnection();
  conn._firstFrame = true;
  const acks = [];
  const refreshes = [];
  const decoded = [];
  const events = [];
  conn.sendVideoReceived = () => { acks.push('ack'); events.push('ack'); };
  conn._requestRefresh = () => refreshes.push('refresh');
  conn._quality = { video() {}, decoded() { decoded.push('decoded'); }, resetPresentation() {} };
  return { conn, acks, refreshes, decoded, events };
}

test('connection acks a WebCodecs frame on receipt, without decoder output', () => {
  const { conn, acks, refreshes, decoded, events } = loadAckConnection();
  const pushed = [];
  conn._webcodecs = {
    selectCodec() {},
    pushFrames(codec, frames) { pushed.push({ codec, frames }); events.push('push'); },
  };
  conn._probedDecoding = { vp9: CODECS.vp9 };
  const frames = [{ data: new Uint8Array([1]), key: true, pts: 0 }];
  conn.handleVideoFrame({ display: 0, vp9s: { frames } });
  assert.deepEqual(pushed, [{ codec: 'vp9', frames }]);
  // The ack follows the enqueue immediately: no decoded output ever ran,
  // so the peer is released even if the worker drops these frames.
  assert.deepEqual(events, ['push', 'ack']);
  assert.equal(acks.length, 1);
  assert.equal(decoded.length, 0);
  assert.equal(refreshes.length, 0);
});

test('connection acks OGV VP9 after the last frame of a batch completes, not on receipt', () => {
  const { conn, acks } = loadAckConnection();
  const completions = [];
  conn._videoDecoder = {
    processFrame(data, callback) { completions.push(callback); },
  };
  conn.handleVideoFrame({ display: 0, vp9s: { frames: [
    { data: new Uint8Array([1]), key: true, pts: 0 },
    { data: new Uint8Array([2]), key: false, pts: 1 },
  ] } });
  assert.equal(completions.length, 2);
  assert.equal(acks.length, 0); // OGV does not ack on receipt
  completions[0](true);
  assert.equal(acks.length, 0); // nor after the first frame completes
  completions[1](true);
  assert.equal(acks.length, 1); // one ack once every frame completed
});

test('connection acks one batched OGV frame set exactly once, not once per frame', () => {
  const { conn, acks } = loadAckConnection();
  const completions = [];
  conn._videoDecoder = {
    processFrame(data, callback) { completions.push(callback); },
  };
  conn.handleVideoFrame({ display: 0, vp9s: { frames: Array.from({ length: 5 }, (_, i) => ({
    data: new Uint8Array([i]), key: i === 0, pts: i,
  })) } });
  assert.equal(completions.length, 5);
  for (const complete of completions.slice(0, -1)) {
    complete(true);
    assert.equal(acks.length, 0);
  }
  completions.at(-1)(true);
  assert.equal(acks.length, 1); // a batch of N is one ack, not N
});

test('connection acks once and refreshes once when OGV awaits a key frame', () => {
  const { conn, acks, refreshes } = loadAckConnection();
  conn._ogvAwaitingKey = true;
  let submitted = 0;
  conn._videoDecoder = { processFrame() { submitted++; } };
  conn.handleVideoFrame({ display: 0, vp9s: { frames: [
    { data: new Uint8Array([1]), key: false, pts: 0 },
    { data: new Uint8Array([2]), key: false, pts: 1 },
  ] } });
  assert.equal(submitted, 0); // nothing is submitted without a key frame
  assert.equal(acks.length, 1);
  assert.equal(refreshes.length, 1);
});

test('connection acks once and refreshes once for an unsupported codec frame', () => {
  const { conn, acks, refreshes } = loadAckConnection();
  conn.handleVideoFrame({ display: 0, h264s: { frames: [
    { data: new Uint8Array([1]), key: true, pts: 0 },
  ] } });
  assert.equal(acks.length, 1);
  assert.equal(refreshes.length, 1);
});

test('worker reports decode queue size and dropped frames without changing the drop policy', async () => {
  const w = loadWorker();
  // Awaiting-key delta drop still posts need-key and records the drop.
  w.frame('vp9', false, 10);
  assert.equal(w.chunks.length, 0);
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].t, 'need-key');
  assert.equal(w.posted[0].queueSize, 0);
  assert.equal(w.posted[0].dropped, 1);
  w.frame('vp9', true, 20);
  assert.equal(w.chunks.length, 1);
  assert.equal(w.posted.length, 1);
  // Queue overflow still drops the delta and includes the actual queue size.
  w.instances[0].decodeQueueSize = 31;
  w.frame('vp9', false, 30);
  assert.equal(w.chunks.length, 1);
  assert.equal(w.posted.length, 2);
  assert.equal(w.posted.at(-1).t, 'need-key');
  assert.equal(w.posted.at(-1).queueSize, 31);
  assert.equal(w.posted.at(-1).dropped, 1);
  // I420 results carry queue size on the existing result message.
  w.instances[0].decodeQueueSize = 7;
  w.instances[0].callbacks.output(fakeFrame());
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(w.posted.length, 3);
  assert.equal(w.posted.at(-1).t, 'yuv');
  assert.equal(w.posted.at(-1).queueSize, 7);
  assert.equal(w.posted.at(-1).decoded, 1);
});

test('worker bitmap results include the observed decode queue size', async () => {
  const image = { width: 8, height: 6, closed: false, close() { this.closed = true; } };
  const frame = fakeFrame();
  frame.format = 'NV12';
  frame.displayWidth = 8;
  frame.displayHeight = 6;
  const w = loadWorker(true, true, async () => image);
  w.frame('vp9', true, 0);
  w.instances[0].decodeQueueSize = 4;
  w.instances[0].callbacks.output(frame);
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].t, 'bitmap');
  assert.equal(w.posted[0].queueSize, 4);
});

test('pipeline forwards decode telemetry and preserves result acknowledgements', () => {
  const priorWorker = globalThis.Worker;
  let worker;
  class FakeWorker {
    constructor() { worker = this; this.sent = []; }
    postMessage(m) { this.sent.push(m); }
    terminate() { this.terminated = true; }
  }
  globalThis.Worker = FakeWorker;
  const raf = fakeAnimationFrames();
  try {
    const telemetry = [], keys = [], decoded = [];
    const pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: () => true,
      onYuvFrame: () => {},
      onDecoded: count => decoded.push(count),
      onNeedKey: () => keys.push(1),
      onDecodeTelemetry: (queueSize, dropped) => telemetry.push([queueSize, dropped]),
      onError: () => assert.fail('unexpected error'),
    });
    pipeline.start(CODECS);
    worker.onmessage({ data: { t: 'need-key', codec: 'vp9', queueSize: 31, dropped: 1 } });
    assert.deepEqual(telemetry, [[31, 1]]);
    assert.equal(keys.length, 1);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 0);
    pipeline.pushFrames('vp9', [{ data: new Uint8Array(2), key: true }]);
    const frame = fakeFrame();
    worker.onmessage({ data: {
      t: 'native', codec: 'vp9', revision: 1, generation: 1, decoded: 2, queueSize: 4, frame,
    } });
    assert.deepEqual(telemetry.at(-1), [4, undefined]);
    assert.deepEqual(decoded, [2]);
    assert.equal(frame.closed, false);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 0);
    raf.flush();
    assert.equal(frame.closed, true);
    assert.equal(worker.sent.filter(m => m.t === 'consumed').length, 1);
  } finally {
    if (priorWorker === undefined) delete globalThis.Worker;
    else globalThis.Worker = priorWorker;
    raf.restore();
  }
});

test('connection forwards decode telemetry to the quality monitor for the current generation only', () => {
  const { conn, pipelines } = loadConnection();
  const calls = [];
  conn._quality = {
    video() {},
    decoded() {},
    decodeQueueSize(size) { calls.push(['queue', size]); },
    dropped(count) { calls.push(['dropped', count]); },
  };
  conn._installWebCodecs(0, { vp9: CODECS.vp9 });
  const callbacks = pipelines[0].callbacks;
  callbacks.onDecodeTelemetry(31, 2);
  callbacks.onDecodeTelemetry(0, undefined);
  callbacks.onDecodeTelemetry(undefined, 0);
  callbacks.onDecodeTelemetry(undefined, 1);
  assert.deepEqual(calls, [['queue', 31], ['dropped', 2], ['queue', 0], ['dropped', 1]]);
  conn._decoderGeneration = 1;
  callbacks.onDecodeTelemetry(99, 5);
  assert.deepEqual(calls, [['queue', 31], ['dropped', 2], ['queue', 0], ['dropped', 1]]);
});

test('connection forwards presentation attribution and samples sink metrics on TestDelay', async () => {
  const { conn, pipelines } = loadConnection();
  const calls = [];
  conn._quality = {
    video() {}, decoded() {}, decodeQueueSize() {}, dropped() {},
    workerCoalesced(count) { calls.push(['worker', count]); },
    mainCoalesced(count) { calls.push(['main', count]); },
    rafWait(ms) { calls.push(['raf', ms]); },
    presentationPath(path) { calls.push(['path', path]); },
    sendBuffered(bytes) { calls.push(['buffered', bytes]); },
    resetPresentation() { calls.push(['reset']); },
    sample(now, delay, target, presented, presentation) {
      calls.push(['sample', delay, target, presented, presentation]);
      return { codec: 'vp9' };
    },
  };
  conn._installWebCodecs(0, { vp9: CODECS.vp9 });
  const callbacks = pipelines[0].callbacks;
  callbacks.onDecodeTelemetry(undefined, undefined, 2);
  callbacks.onMainCoalesced(1);
  callbacks.onPresentationWait(12.5);
  callbacks.onPresentationPath('webcodecs:raster');
  conn._decoderGeneration = 1;
  callbacks.onDecodeTelemetry(undefined, undefined, 9);
  callbacks.onMainCoalesced(3);
  callbacks.onPresentationWait(99);
  callbacks.onPresentationPath('webcodecs:yuv');
  assert.deepEqual(calls, [
    ['worker', 2], ['main', 1], ['raf', 12.5], ['path', 'webcodecs:raster'],
  ]);

  conn._decoderGeneration = 0;
  const emitted = [];
  const metrics = {
    drawAvgMs: 1.5, drawMaxMs: 3, presentationSurface: '2d', canvasWidth: 1280, canvasHeight: 720,
  };
  conn.context.sink.emit = event => emitted.push(event);
  conn.context.sink.takePresentedFrames = () => 7;
  conn.context.sink.takePresentationMetrics = () => metrics;
  const ws = {
    sent: [], closed: false,
    async next() {
      if (ws.sent.length === 0) {
        return { test_delay: { from_client: false, last_delay: 20, target_bitrate: 5000 } };
      }
      throw new Error('done');
    },
    sendMessage(msg) { ws.sent.push(msg); }, close() {},
    bufferedAmount() { return 4096; },
  };
  conn._ws = ws;
  await conn.msgLoop(ws, conn._attempt).catch(() => {});
  assert.equal(emitted.length, 1);
  assert.equal(emitted[0].name, 'quality_status');
  assert.deepEqual(emitted[0].payload, { codec: 'vp9' });
  assert.deepEqual(calls.at(-2), ['buffered', 4096]);
  assert.deepEqual(calls.at(-1), ['sample', 20, 5000, 7, metrics]);
  conn.close();
});

test('connection forwards presented frames to the quality monitor for the current generation only', () => {
  const { conn, pipelines, presentedAt } = loadConnection();
  conn._installWebCodecs(0, { vp9: CODECS.vp9 });
  const callbacks = pipelines[0].callbacks;
  callbacks.onFramePresented(1234);
  assert.deepEqual(presentedAt, [1234]);
  conn._decoderGeneration = 1;
  callbacks.onFramePresented(2345);
  assert.deepEqual(presentedAt, [1234]);
});

test('connection timestamps only sent discrete input for latency attribution', () => {
  const { conn, inputs, buffered, setNow } = loadConnection();
  // No transport: nothing is sent and nothing is attributed.
  conn.inputKey('A', true, false, false, false, false, false);
  conn.inputString('x');
  conn.inputMouse(0, 1, 2);
  assert.deepEqual(inputs, []);
  assert.deepEqual(buffered, []);
  const sent = [];
  let queued = 0;
  conn._ws = {
    sendMessage: msg => sent.push(msg),
    bufferedAmount: () => queued,
    next: async () => { throw new Error('done'); },
    close() {},
  };
  setNow(111); queued = 10;
  conn.inputKey('A', true, false, false, false, false, false);
  setNow(222); queued = 20;
  conn.inputString('x');
  setNow(333); queued = 30;
  conn.inputMouse(0, 1, 2); // plain move: sent, but not discrete
  setNow(444); queued = 40;
  conn.inputMouse(1, 1, 2); // button
  setNow(555); queued = 50;
  conn.inputMouse(1 | (1 << 3), 1, 2); // wheel
  assert.equal(sent.length, 5);
  assert.deepEqual(inputs, [[111, true], [222, true], [333, false], [444, true], [555, true]]);
  // The outbound queue is read after each send.
  assert.deepEqual(buffered, [10, 20, 30, 40, 50]);
});

test('worker decodes shared-buffer batch descriptors in exact frame order', () => {
  const w = loadWorker();
  const bytes = Uint8Array.from({ length: 20 }, (_, i) => i + 1);
  const buffer = bytes.buffer;
  w.select('vp9');
  w.send({ t: 'batch', codec: 'vp9', buffer, frames: [
    { offset: 4, length: 3, key: true, pts: 10 },
    { offset: 12, length: 5, key: false, pts: 20 },
    { offset: 2, length: 2, key: false, pts: 30 },
  ] });
  assert.equal(w.chunks.length, 3);
  assert.deepEqual(w.chunks.map((c) => c.type), ['key', 'delta', 'delta']);
  assert.deepEqual(w.chunks.map((c) => c.timestamp), [10000, 20000, 30000]);
  assert.deepEqual(w.chunks.map((c) => c.data.byteOffset), [4, 12, 2]);
  assert.deepEqual(w.chunks.map((c) => c.data.byteLength), [3, 5, 2]);
  assert.deepEqual(w.chunks.map((c) => Array.from(c.data)), [
    Array.from(bytes.subarray(4, 7)),
    Array.from(bytes.subarray(12, 17)),
    Array.from(bytes.subarray(2, 4)),
  ]);
});

test('worker applies awaiting-key and queue-cap policy per frame in a batch', () => {
  const w = loadWorker();
  const buffer = new ArrayBuffer(8);
  new Uint8Array(buffer).set([1, 2, 3, 4, 5, 6, 7, 8]);
  w.select('vp9');
  w.send({ t: 'batch', codec: 'vp9', buffer, frames: [
    { offset: 0, length: 1, key: false, pts: 1 },
    { offset: 1, length: 1, key: true, pts: 2 },
    { offset: 2, length: 1, key: false, pts: 3 },
  ] });
  assert.deepEqual(w.chunks.map((c) => c.type), ['key', 'delta']);
  assert.deepEqual(w.chunks.map((c) => c.timestamp), [2000, 3000]);
  assert.deepEqual(w.chunks.map((c) => Array.from(c.data)), [[2], [3]]);
  assert.equal(w.posted.length, 1);
  assert.equal(w.posted[0].t, 'need-key');
  assert.equal(w.posted[0].codec, 'vp9');
  assert.equal(w.posted[0].queueSize, 0);
  assert.equal(w.posted[0].dropped, 1);

  w.instances[0].decodeQueueSize = 31;
  w.send({ t: 'batch', codec: 'vp9', buffer, frames: [
    { offset: 3, length: 1, key: false, pts: 4 },
    { offset: 4, length: 1, key: true, pts: 5 },
  ] });
  assert.deepEqual(w.chunks.map((c) => c.type), ['key', 'delta', 'key']);
  assert.deepEqual(w.chunks.map((c) => c.timestamp), [2000, 3000, 5000]);
  assert.equal(w.posted.length, 2);
  assert.equal(w.posted.at(-1).t, 'need-key');
  assert.equal(w.posted.at(-1).queueSize, 31);
  assert.equal(w.posted.at(-1).dropped, 1);
});

test('connection transfers one decoded message buffer through WebCodecsPipeline', () => {
  const { worker, restore } = fakePipelineWorker((m) => {
    if (m.t === 'batch') structuredClone(m.buffer, { transfer: [m.buffer] });
  });
  const raf = fakeAnimationFrames();
  let pipeline;
  try {
    pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: () => true,
      onYuvFrame: () => {},
      onDecoded: () => {},
      onNeedKey: () => {},
      onError: () => assert.fail('unexpected error'),
    });
    pipeline.start(CODECS);
    const { conn } = loadConnection();
    conn._webcodecs = pipeline;
    conn._probedDecoding = { vp9: CODECS.vp9 };
    conn._firstFrame = true;
    conn._quality = { video() {}, decoded() {}, resetPresentation() {} };
    let acks = 0;
    conn.sendVideoReceived = () => { acks++; };

    const encoded = message.Message.encode(message.Message.fromPartial({
      video_frame: {
        display: 0,
        vp9s: { frames: [
          { data: new Uint8Array([1, 2, 3]), key: true, pts: 10 },
          { data: new Uint8Array([4, 5, 6, 7]), key: false, pts: 20 },
        ] },
      },
    })).finish();
    const decoded = message.Message.decode(encoded);
    const frames = decoded.video_frame.vp9s.frames;
    assert.equal(frames[0].data.buffer, frames[1].data.buffer);
    const shared = frames[0].data.buffer;
    const expected = frames.map((f) => ({
      offset: f.data.byteOffset,
      length: f.data.byteLength,
      key: !!f.key,
      pts: Number(f.pts) || 0,
      bytes: Array.from(f.data),
    }));
    let slices = 0;
    for (const f of frames) trackSlices(f.data, () => { slices++; });

    conn.handleVideoFrame(decoded.video_frame);
    const batches = worker().sent.filter((m) => m.t === 'batch');
    assert.equal(batches.length, 1);
    assert.equal(batches[0].codec, 'vp9');
    assert.equal(batches[0].buffer, shared);
    assert.deepEqual(batches[0].frames, expected.map(({ bytes, ...descriptor }) => descriptor));
    assert.deepEqual(worker().transfers.at(-1), [shared]);
    assert.equal(slices, 0);
    assert.equal(worker().sent.some((m) => m.t === 'frame'), false);
    assert.equal(shared.byteLength, 0); // transferred once, then detached
    assert.equal(acks, 1);
  } finally {
    pipeline?.close();
    restore();
    raf.restore();
  }
});

test('pipeline copies generic frames and falls back for separate buffers', () => {
  const { worker, restore } = fakePipelineWorker();
  const raf = fakeAnimationFrames();
  let pipeline;
  try {
    pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: () => true,
      onYuvFrame: () => {},
      onDecoded: () => {},
      onNeedKey: () => {},
      onError: () => assert.fail('unexpected error'),
    });
    pipeline.start(CODECS);
    let slices = 0;
    const frame = (buffer, offset, length, key, pts) => ({
      data: trackSlices(new Uint8Array(buffer, offset, length), () => { slices++; }),
      key, pts,
    });
    const sharedBytes = Uint8Array.from({ length: 12 }, (_, i) => i + 1);
    const shared = sharedBytes.buffer;
    pipeline.pushFrames('vp9', [
      frame(shared, 3, 3, true, 5),
      frame(shared, 8, 2, false, 6),
    ]);
    assert.equal(slices, 2);
    assert.equal(shared.byteLength, 12);
    assert.deepEqual(Array.from(sharedBytes), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]);
    const framesSent = () => worker().sent.filter((m) => m.t === 'frame');
    assert.equal(framesSent().length, 2);
    assert.deepEqual(framesSent().map((m) => ({
      key: m.key, pts: m.pts, bytes: Array.from(new Uint8Array(m.data)),
    })), [
      { key: true, pts: 5, bytes: [4, 5, 6] },
      { key: false, pts: 6, bytes: [9, 10] },
    ]);
    for (const m of framesSent()) {
      assert.notEqual(m.data, shared);
      assert.deepEqual(worker().transfers[worker().sent.indexOf(m)], [m.data]);
    }

    const first = Uint8Array.from([10, 11, 12, 13, 14, 15, 16, 17]);
    const second = Uint8Array.from([20, 21, 22, 23, 24, 25, 26, 27]);
    pipeline.pushFrames('vp9', [
      frame(first.buffer, 2, 2, true, 7),
      frame(second.buffer, 1, 3, false, 8),
    ], true);
    assert.equal(slices, 4);
    assert.equal(first.buffer.byteLength, 8);
    assert.equal(second.buffer.byteLength, 8);
    assert.equal(worker().sent.some((m) => m.t === 'batch'), false);
    assert.deepEqual(framesSent().slice(2).map((m) => ({
      key: m.key, pts: m.pts, bytes: Array.from(new Uint8Array(m.data)),
    })), [
      { key: true, pts: 7, bytes: [12, 13] },
      { key: false, pts: 8, bytes: [21, 22, 23] },
    ]);
  } finally {
    pipeline?.close();
    restore();
    raf.restore();
  }
});

test('pipeline falls back to per-frame copies when shared-buffer transfer fails', () => {
  const { worker, restore } = fakePipelineWorker((m) => {
    if (m.t === 'batch') throw new Error('transfer unsupported');
  });
  const raf = fakeAnimationFrames();
  let pipeline;
  try {
    pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: () => true,
      onYuvFrame: () => {},
      onDecoded: () => {},
      onNeedKey: () => {},
      onError: () => assert.fail('unexpected error'),
    });
    pipeline.start(CODECS);
    let slices = 0;
    const bytes = Uint8Array.from({ length: 16 }, (_, i) => i + 1);
    const shared = bytes.buffer;
    const frame = (offset, length, key, pts) => ({
      data: trackSlices(new Uint8Array(shared, offset, length), () => { slices++; }),
      key, pts,
    });
    pipeline.pushFrames('vp9', [
      frame(6, 3, true, 11),
      frame(12, 2, false, 12),
    ], true);
    assert.equal(worker().sent.filter((m) => m.t === 'batch').length, 1);
    assert.equal(slices, 2);
    assert.equal(shared.byteLength, 16);
    assert.deepEqual(Array.from(bytes), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16]);
    const framesSent = worker().sent.filter((m) => m.t === 'frame');
    assert.equal(framesSent.length, 2);
    assert.deepEqual(framesSent.map((m) => ({
      key: m.key, pts: m.pts, bytes: Array.from(new Uint8Array(m.data)),
    })), [
      { key: true, pts: 11, bytes: [7, 8, 9] },
      { key: false, pts: 12, bytes: [13, 14] },
    ]);
    for (const m of framesSent) {
      assert.notEqual(m.data, shared);
      assert.deepEqual(worker().transfers[worker().sent.indexOf(m)], [m.data]);
    }
  } finally {
    pipeline?.close();
    restore();
    raf.restore();
  }
});
