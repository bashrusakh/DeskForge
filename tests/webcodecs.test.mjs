import test from 'node:test';
import { acceptsDisplayFrame } from '../api/resources/web/js/src/display-protocol.ts';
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
function loadWorker(native = false, rejectTransfer = false, createBitmap) {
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
    createImageBitmap: createBitmap,
    self: {
      addEventListener: (ev, cb) => { handler = cb; },
      postMessage: (m) => {
        if (rejectTransfer && m.t === 'native') throw new Error('transfer unsupported');
        posted.push(m);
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
  return {posted, chunks, instances, send, frame, select};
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

test('Auto ranks smooth, efficient codecs, but only advertises supported WebCodecs profiles', async () => {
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


test('manual codec preference never advertises an unsupported or dead codec', () => {
  const all = {av1: true, vp9: true, h264: true, h265: true, vp8: true};
  assert.equal(mod.buildSupportedDecoding(all, [], 'h264').prefer, 2);
  assert.equal(mod.buildSupportedDecoding(all, [], 'h265').prefer, 3);
  assert.equal(mod.buildSupportedDecoding(all, ['h264'], 'h264').prefer, 5);
  assert.equal(mod.buildSupportedDecoding({av1: true}, [], 'vp9').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(null, [], 'av1').prefer, 1);
  assert.equal(mod.buildSupportedDecoding(all, [], 'unknown').prefer, 5);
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
  class FakePipeline {
    constructor(callbacks) { this.callbacks = callbacks; pipelines.push(this); }
    start(configs) { this.configs = configs; }
    setConfigs(configs) { this.configs = configs; }
    selectCodec(codec) { this.selected = codec; }
    close() { this.closed = true; }
  }
  const MAX_RECONNECT_ATTEMPTS = 3;
  class ReconnectBudget {
    constructor() { this.used = 0; this.terminal = false; this.retry = undefined; }
    get attempts() { return this.used; }
    get exhausted() { return this.used >= MAX_RECONNECT_ATTEMPTS; }
    get blocked() { return this.terminal; }
    get pending() { return this.retry !== undefined; }
    schedule(run) {
      if (this.terminal || this.exhausted) return false;
      this.used++;
      this.retry = run;
      return true;
    }
    cancel() { this.retry = undefined; }
    block() { this.terminal = true; this.cancel(); }
    reset() { this.cancel(); this.used = 0; this.terminal = false; }
  }
  const reconnectDelay = attempt => 1000 * 2 ** Math.max(0, attempt - 1);
  const formatTransportRoute = route => {
    if (route.transport === 'direct') return `direct (local ${route.local}, remote ${route.remote})`;
    if (route.local === undefined && route.remote === undefined) return 'relay';
    return `relay (local ${route.local ?? 'unknown'}, remote ${route.remote ?? 'unknown'})`;
  };
  const Connection = vm.runInNewContext(stripTypeScriptTypes(body) + '\nConnection;', {
    CODEC_PREFERENCE: mod.CODEC_PREFERENCE, CODEC_STRINGS: mod.CODEC_STRINGS,
    acceptsDisplayFrame,
    buildSupportedDecoding: mod.buildSupportedDecoding,
    probeDecoding: display => new Promise(resolve => pending.push({ display, resolve })),
    WebCodecsPipeline: FakePipeline,
    QualityMonitor: class {},
    loadVp9: callback => callback({ close() {} }),
    toDecodePath: path => path,
    setPeer() {},
    console: { info() {}, log() {}, warn() {} },
    // The Connection class body reads these reconnect/route helpers. This
    // harness never drives a reconnect, so the budget keeps the same public
    // shape and records the retry instead of scheduling it (the vm context
    // has no timers).
    MAX_RECONNECT_ATTEMPTS,
    ReconnectBudget,
    reconnectDelay,
    formatTransportRoute,
  });
  let resets = 0;
  const conn = new Connection({ emit() {}, resetFrames() { resets++; } });
  conn._options = {};
  conn._loginSent = true;
  conn._sendSupportedDecodingUpdate = () => advertisements.push(conn._supportedDecoding);
  conn._requestRefresh = () => {};
  const resolve = async (index, preference) => {
    const configs = Object.fromEntries(preference.map(c => [c, CODECS[c]]));
    pending[index].resolve({ configs, preference });
    await Promise.resolve();
  };
  return { conn, pending, advertisements, pipelines, resolve, resets: () => resets };
}

test('connection rejects stale probes, retains fatal failures across displays and avoids redundant negotiation', async () => {
  const { conn, pending, advertisements, pipelines, resolve, resets } = loadConnection();
  conn.loadVideoDecoder(); // unsized probe still pending
  conn._setDecoderDisplay(0, 1920, 1080);
  conn._refreshDecodingCapabilities();
  await resolve(1, ['h264', 'vp9']);
  assert.equal(conn._supportedDecoding.prefer, 2);
  assert.equal(advertisements.length, 1);
  await resolve(0, ['av1', 'vp9']); // stale login-time probe
  assert.equal(conn._supportedDecoding.prefer, 2);
  assert.equal(conn._supportedDecoding.ability_av1, 0);
  assert.equal(advertisements.length, 1);

  conn._usedCodecs.add('h264');
  conn._onCodecDead('h264', new Error('decoder failed'));
  assert.equal(conn._supportedDecoding.prefer, 1);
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
  assert.equal(b.closed, true);
  assert.equal(c.closed, false);
  w.send({t: 'consumed'});
  assert.equal(w.posted.length, 2);
  assert.equal(w.posted[1].frame, c);
  assert.equal(w.posted[1].decoded, 2);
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
    let drawFails = false;
    const pipeline = new mod.WebCodecsPipeline({
      onNativeFrame: frame => { presented.push(frame); return !drawFails; },
      onYuvFrame: frame => converted.push(frame),
      onDecoded: () => {},
      onNeedKey: () => keys.push(1),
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
  } finally {
    if (priorWorker === undefined) delete globalThis.Worker;
    else globalThis.Worker = priorWorker;
    raf.restore();
  }
});

function loadCanvasSink(withWebGL = false) {
  const source = readFileSync(new URL('../api/resources/web/js/src/frame-sink.ts', import.meta.url), 'utf8');
  const body = source.slice(source.indexOf('export interface YuvFormat')).replace(/export /g, '');
  const workers = [], drawn = [], sizes = [], surfaces = [], yuvDraws = [];
  let glLost = false, glReleased = false;
  const gl = {
    isContextLost: () => glLost,
    getExtension: () => ({ loseContext: () => { glReleased = true; } }),
  };
  const legacyCanvas = { getContext: () => gl };
  class FakeWorker {
    constructor() { workers.push(this); this.sent = []; }
    postMessage(frame) { this.sent.push(frame); }
    reply(pixels) { this.onmessage({data: { generation: this.sent.at(-1).presentationGeneration, pixels }}); }
    terminate() { this.terminated = true; }
  }
  class FakeImageData {
    constructor(pixels, width, height) { Object.assign(this, { pixels, width, height }); }
  }
  const canvas = {
    width: 0, height: 0,
    getContext: () => ({
      drawImage: (...args) => drawn.push(args),
      putImageData: (...args) => drawn.push(args),
    }),
  };
  const ctx = {
    Worker: FakeWorker, ImageData: FakeImageData,
    console: { warn() {} },
    YUVCanvas: withWebGL ? {
      WebGLFrameSink: { isAvailable: () => true, contextForCanvas: () => gl },
      attach: canvas => {
        assert.equal(canvas, legacyCanvas);
        return { drawFrame: frame => yuvDraws.push(frame) };
      },
    } : undefined,
    webAssetUrl: value => new URL(value, 'https://desk.example/'),
    document: { createElement: () => ({
      width: 0, height: 0, getContext: () => ({ putImageData() {} }),
    }) },
  };
  const Sink = vm.runInNewContext(stripTypeScriptTypes(body) + '\nCanvasFrameSink;', ctx);
  const sink = new Sink(({ width, height, surface }) => {
    sizes.push([width, height]);
    surfaces.push(surface);
  });
  sink.attach(canvas, legacyCanvas);
  return { sink, canvas, workers, drawn, sizes, surfaces, yuvDraws,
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
  conn._quality = { video() {}, decoded() { decoded.push('decoded'); } };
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
