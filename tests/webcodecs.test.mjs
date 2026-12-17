import test from 'node:test';
import assert from 'node:assert/strict';
import vm from 'node:vm';

const modUrl = new URL('../api/resources/web/js/src/webcodecs.js', import.meta.url);
const mod = await import(modUrl.href);
const CODECS = {vp9: 'vp09.00.10.08', av1: 'av01.0.08M.08', h264: 'avc1.640033', vp8: 'vp8'};

// Run the shipped worker source against stub WebCodecs objects.
function loadWorker(native = false, rejectTransfer = false) {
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

test('probe is secure-context gated, checks each codec once and caches', async () => {
  const seen = [];
  globalThis.isSecureContext = true;
  globalThis.VideoDecoder = {
    isConfigSupported: async (cfg) => {
      seen.push(cfg.codec);
      assert.equal(cfg.optimizeForLatency, true);
      return {supported: true};
    },
  };
  const fresh = await import(modUrl.href + '?probe-all');
  const probed = await fresh.probeDecoding();
  assert.deepEqual(probed, {av1: true, vp9: true, h264: true, h265: true, vp8: true});
  assert.equal(seen.length, 5);
  assert.deepEqual(new Set(seen), new Set(Object.values(fresh.CODEC_STRINGS)));
  assert.equal(seen.length, 5); // cached, no re-probe

  globalThis.isSecureContext = false;
  const insecure = await import(modUrl.href + '?probe-insecure');
  assert.deepEqual(await insecure.probeDecoding(), {av1: false, vp9: false, h264: false, h265: false, vp8: false});
  assert.equal(seen.length, 5);
  delete globalThis.isSecureContext;
  delete globalThis.VideoDecoder;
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
