// WebCodecs decoding (optional fast path), OGV remains the VP9 fallback.
//
// Adapted from marcpope/cortendesk webclient/src/media/video.ts
// @ fb1095305f851583c2dc8ebe8c7aca2d759ab91d (AGPL-3.0): the
// VideoDecoder.isConfigSupported probe + codec strings, await-key /
// decode-queue backpressure policy. The session, worker plumbing and
// canvas sink of that project are NOT copied: its VideoPipeline draws
// VideoFrames on an OffscreenCanvas inside a worker-resident session,
// whereas DeskForge retains its own main-thread canvas and OGV fallback.
// The worker transfers native VideoFrames when possible, with bounded I420
// extraction as a fallback. Only one result may await main-thread consumption;
// the newest decoded frame replaces any pending frame.
// See NOTICE-webcodecs.txt in this directory.
//
// Codec strings are cortendesk's (same RustDesk-protocol host family):
// vp9 'vp09.00.10.08', av1 'av01.0.08M.08', h264 'avc1.640033',
// hevc 'hev1.1.6.L93.B0', vp8 'vp8'. Note cortendesk deliberately
// advertises ability_h265=0 despite probing ok (some HW HEVC decoders
// accept the config then fail real streams); here HEVC is advertised
// when probed (owner ranking) but a fatal HEVC decode error marks the
// codec dead for the session and re-advertises without it.

// Advertisement preference (owner ranking); the wire format has no
// ordered list, only ability bits + a single `prefer` enum, so the
// preference is encoded as: abilities for every probed codec, prefer =
// highest-ranked probed-and-alive codec.
export const CODEC_PREFERENCE = ['av1', 'vp9', 'h264', 'h265', 'vp8'];

export const CODEC_STRINGS = {
  av1: 'av01.0.08M.08',
  vp9: 'vp09.00.10.08',
  h264: 'avc1.640033',
  h265: 'hev1.1.6.L93.B0',
  vp8: 'vp8',
};

// SupportedDecoding_PreferCodec enum values (message.ts / message.proto).
const PREFER_ENUM = { av1: 5, vp9: 1, h264: 2, h265: 3, vp8: 4 };

// Backpressure cap mirrored from cortendesk media/video.ts: above this
// many chunks queued in a decoder, delta frames are dropped until the
// next key frame instead of letting display latency grow without bound.
export const MAX_DECODE_QUEUE = 30;

let probePromise = null;

async function probeOne(VD, codecString) {
  try {
    const res = await VD.isConfigSupported({ codec: codecString, optimizeForLatency: true });
    return res.supported === true;
  } catch {
    return false;
  }
}

// Probe every codec once per page load and cache the promise. Returns
// {av1,vp9,h264,h265,vp8:boolean}. Non-secure context or no VideoDecoder
// resolves to all-false (OGV VP9 path). Never advertise a codec whose
// probe is false (see buildSupportedDecoding).
export function probeDecoding() {
  if (!probePromise) {
    probePromise = (async () => {
      const none = { av1: false, vp9: false, h264: false, h265: false, vp8: false };
      try {
        if (globalThis.isSecureContext !== true) return none;
        const VD = globalThis.VideoDecoder;
        if (typeof VD === 'undefined' || !VD || typeof VD.isConfigSupported !== 'function') return none;
        const entries = await Promise.all(
          CODEC_PREFERENCE.map(async (c) => [c, await probeOne(VD, CODEC_STRINGS[c])])
        );
        return Object.fromEntries(entries);
      } catch {
        return none;
      }
    })();
  }
  return probePromise;
}

// Build the wire SupportedDecoding object (message.ts shape) from a
// probe map + set of codecs dead this session. ability_vp9 is always 1:
// the OGV software decoder guarantees VP9 decode even when WebCodecs
// VP9 is absent/dead. prefer = highest-ranked probed-and-alive codec
// (VP9 when none, i.e. the OGV baseline), unless an available explicit
// preference is selected. prefer_chroma 0 = I420.
export function buildSupportedDecoding(probed, deadCodecs, preferred = 'auto') {
  const dead = new Set(deadCodecs || []);
  const alive = (c) => !!(probed && probed[c]) && !dead.has(c);
  // VP9 remains available via OGV even if its WebCodecs probe failed.
  const requested = preferred === 'vp9' || (CODEC_PREFERENCE.includes(preferred) && alive(preferred));
  const preferCodec = requested ? preferred : CODEC_PREFERENCE.find(alive) || 'vp9';
  return {
    ability_vp9: 1,
    ability_av1: alive('av1') ? 1 : 0,
    ability_h264: alive('h264') ? 1 : 0,
    ability_h265: alive('h265') ? 1 : 0,
    ability_vp8: alive('vp8') ? 1 : 0,
    prefer: PREFER_ENUM[preferCodec],
    i444: undefined,
    prefer_chroma: 0,
  };
}

// Shape plane buffers (as posted by the decode worker) into the exact
// YUV frame object the frame sink (YUVCanvas / yuv.js) consumes from the
// OGV decoder: {y|u|v: {bytes, stride}, format: {...}}.
export function yuvFrameFromPlanes(p) {
  const asBytes = (v) => (v instanceof Uint8Array ? v : new Uint8Array(v));
  return {
    y: { bytes: asBytes(p.y), stride: p.yStride },
    u: { bytes: asBytes(p.u), stride: p.uStride },
    v: { bytes: asBytes(p.v), stride: p.vStride },
    format: {
      width: p.width,
      height: p.height,
      chromaWidth: p.chromaWidth,
      chromaHeight: p.chromaHeight,
      cropLeft: p.cropLeft || 0,
      cropTop: p.cropTop || 0,
      cropWidth: p.cropWidth || p.displayWidth,
      cropHeight: p.cropHeight || p.displayHeight,
      displayWidth: p.displayWidth,
      displayHeight: p.displayHeight,
    },
  };
}

// Inline decode worker. Kept free of imports and backticks (the queue
// cap is the single MAX_DECODE_QUEUE constant interpolated below) so it
// can ship as a plain string and be created from a Blob URL, entirely
// avoiding Vite worker-asset emission (dist/assets/, root-absolute
// URLs). One VideoDecoder per codec, created lazily on the first frame
// of that codec; await-key and queue-drop state are per decoder.
// Protocol in: {t:'init', codecs:{av1:'...',...}} /
// {t:'frame', codec, data:ArrayBuffer, key, pts(ms)}.
// Out: {t:'native', frame, codec, decoded} or {t:'yuv', codec, decoded, ...planes};
// main returns {t:'consumed', fallback?} after handling each result.
// {t:'need-key', codec}, {t:'error', codec, message}.
export const WEBCODEC_WORKER_SOURCE = `
// noinspection
var CODECS = {};
var MAX_QUEUE = ${MAX_DECODE_QUEUE};
var decoders = {};
var failed = {};
var native = false;
var outstanding = false;
var extracting = false;
var pending = null;
var decoded = 0;
var activeCodec = null;
function dropPending() {
  if (pending) pending.frame.close();
  pending = null;
}
function teardown(codec) {
  var st = decoders[codec];
  delete decoders[codec];
  if (pending && pending.codec === codec) dropPending();
  if (st && st.dec && st.dec.state !== 'closed') {
    try { st.dec.close(); } catch (e) {}
  }
}
function postError(codec, e) {
  if (failed[codec]) return;
  failed[codec] = true;
  teardown(codec);
  self.postMessage({ t: 'error', codec: codec, message: String((e && e.message) || e) });
}
function getState(codec) {
  if (decoders[codec]) return decoders[codec];
  var str = CODECS[codec];
  if (!str) { postError(codec, 'no codec string for ' + codec); return null; }
  var st = { dec: null, awaitingKey: true };
  try {
    if (typeof VideoDecoder === 'undefined') throw new Error('VideoDecoder unavailable in worker');
    var dec = new VideoDecoder({
      output: function (frame) { onOutput(codec, frame); },
      error: function (e) { postError(codec, e); }
    });
    dec.configure({ codec: str, optimizeForLatency: true });
    st.dec = dec;
    decoders[codec] = st;
    return st;
  } catch (e) {
    postError(codec, e);
    return null;
  }
}
function onOutput(codec, frame) {
  if (failed[codec] || codec !== activeCodec) { frame.close(); return; }
  decoded++;
  dropPending();
  pending = { codec: codec, frame: frame };
  pump();
}
function pump() {
  if (outstanding || extracting || !pending) return;
  var item = pending;
  pending = null;
  var frame = item.frame;
  if (native) {
    try {
      self.postMessage({ t: 'native', codec: item.codec, frame: frame, decoded: decoded }, [frame]);
      outstanding = true;
      decoded = 0;
      return; // ownership moved to the receiving thread
    } catch (e) {
      // Transfer may be unsupported even when decoding is supported.
      native = false;
    }
  }
  extracting = true;
  extract(frame, item.codec).catch(function (e) {
    postError(item.codec, e);
  }).finally(function () {
    extracting = false;
    pump();
  });
}
function extract(frame, codec) {
  var buf = null;
  var copied = Promise.resolve().then(function () {
    var opts = { format: 'I420' };
    buf = new ArrayBuffer(frame.allocationSize(opts));
    return frame.copyTo(buf, opts);
  });
  return copied.then(function (layout) {
    // copyTo() copies the visible rectangle only: plane rows and chroma
    // dimensions follow visibleRect, while each row keeps the decoder's
    // stride. Using codedHeight here would read past the copied planes
    // whenever coded size exceeds the visible size (alignment padding).
    var rect = frame.visibleRect || { x: 0, y: 0, width: frame.displayWidth, height: frame.displayHeight };
    var rows = [rect.height, Math.ceil(rect.height / 2), Math.ceil(rect.height / 2)];
    function plane(i) {
      var lay = layout[i];
      var span = lay.stride * rows[i];
      var max = lay.allocationSize != null ? lay.allocationSize : span;
      var size = Math.min(span, max, buf.byteLength - lay.offset);
      return buf.slice(lay.offset, lay.offset + size);
    }
    var y = plane(0), u = plane(1), v = plane(2);
    if (failed[codec] || codec !== activeCodec) return;
    var msg = {
      t: 'yuv', codec: codec, decoded: decoded, y: y, u: u, v: v,
      yStride: layout[0].stride, uStride: layout[1].stride, vStride: layout[2].stride,
      // The extracted planes are the visible region: describe it as the
      // whole frame (no crop offset) so YUVCanvas' stride*height check on
      // the plane buffers holds, and let display* carry the scaling.
      width: rect.width, height: rect.height,
      chromaWidth: Math.ceil(rect.width / 2), chromaHeight: Math.ceil(rect.height / 2),
      cropLeft: 0, cropTop: 0,
      cropWidth: rect.width, cropHeight: rect.height,
      displayWidth: frame.displayWidth, displayHeight: frame.displayHeight
    };
    self.postMessage(msg, [y, u, v]);
    outstanding = true;
    decoded = 0;
  }).then(function () {
    try { frame.close(); } catch (e) {}
  }, function (e) {
    try { frame.close(); } catch (err) {}
    throw e;
  });
}
self.addEventListener('message', function (e) {
  var m = e.data;
  if (!m) return;
  if (m.t === 'init') { CODECS = m.codecs || {}; native = !!m.native; return; }
  if (m.t === 'consumed') {
    if (m.fallback) native = false;
    outstanding = false;
    pump();
    return;
  }
  if (m.t === 'frame') {
    if (failed[m.codec]) return;
    if (activeCodec !== m.codec) {
      activeCodec = m.codec;
      dropPending();
    }
    var st = getState(m.codec);
    if (!st) return;
    if (st.awaitingKey && !m.key) { self.postMessage({ t: 'need-key', codec: m.codec }); return; }
    if (!m.key && st.dec.decodeQueueSize > MAX_QUEUE) {
      st.awaitingKey = true;
      self.postMessage({ t: 'need-key', codec: m.codec });
      return;
    }
    try {
      st.dec.decode(new EncodedVideoChunk({
        type: m.key ? 'key' : 'delta',
        timestamp: m.pts * 1000,
        data: m.data
      }));
      st.awaitingKey = false;
    } catch (err) { postError(m.codec, err); }
  }
});
`;

// Main-thread handle for the decode worker. Decoding itself is async
// (VideoDecoder.decode only enqueues), so pushFrames never blocks the
// caller's message loop.
export class WebCodecsPipeline {
  constructor(callbacks) {
    this._onYuvFrame = callbacks.onYuvFrame;
    this._onNativeFrame = callbacks.onNativeFrame;
    this._onDecoded = callbacks.onDecoded;
    this._onNeedKey = callbacks.onNeedKey;
    this._onError = callbacks.onError;
    this._worker = null;
    this._objectUrl = null;
    this._disposed = false;
  }

  start(codecs) {
    const blob = new Blob([WEBCODEC_WORKER_SOURCE], { type: 'text/javascript' });
    this._objectUrl = URL.createObjectURL(blob);
    const worker = new Worker(this._objectUrl);
    this._worker = worker;
    worker.onmessage = (e) => {
      const m = e.data;
      if (!m) return;
      if (this._disposed) {
        if (m.t === 'native') m.frame.close();
        return;
      }
      if (m.t === 'native' || m.t === 'yuv') {
        let fallback = false;
        try {
          this._onDecoded?.(m.decoded);
          if (m.t === 'native') {
            fallback = !this._onNativeFrame?.(m.frame);
            if (fallback) this._onNeedKey(m.codec);
          } else {
            this._onYuvFrame(yuvFrameFromPlanes(m));
          }
        } catch (err) {
          if (m.t === 'native') {
            fallback = true;
            this._onNeedKey(m.codec);
          } else this._onError(m.codec, err);
        } finally {
          if (m.t === 'native') m.frame.close();
          if (!this._disposed) worker.postMessage({ t: 'consumed', fallback });
        }
      } else if (m.t === 'need-key') this._onNeedKey(m.codec);
      else if (m.t === 'error') this._onError(m.codec, new Error(m.message || 'webcodecs worker error'));
    };
    worker.onerror = (e) => {
      if (!this._disposed) this._onError('unknown', e);
    };
    worker.postMessage({ t: 'init', codecs: codecs || {}, native: !!this._onNativeFrame });
  }

  pushFrames(codec, frames) {
    if (!this._worker || this._disposed) return;
    for (const f of frames) {
      // slice() copies, so the transferred buffer holds exactly this
      // frame's bytes even when f.data is a view into a larger buffer.
      const data = f.data.slice().buffer;
      this._worker.postMessage(
        { t: 'frame', codec, data, key: !!f.key, pts: Number(f.pts) || 0 },
        [data]
      );
    }
  }

  close() {
    this._disposed = true;
    try { this._worker?.terminate(); } catch { /* already gone */ }
    this._worker = null;
    if (this._objectUrl) {
      try { URL.revokeObjectURL(this._objectUrl); } catch { /* already gone */ }
      this._objectUrl = null;
    }
  }
}
