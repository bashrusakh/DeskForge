// WebCodecs decoding (optional fast path), OGV remains the VP9 fallback.
//
// Adapted from marcpope/cortendesk webclient/src/media/video.ts
// @ fb1095305f851583c2dc8ebe8c7aca2d759ab91d (AGPL-3.0): the
// VideoDecoder.isConfigSupported probe + codec strings, await-key /
// decode-queue backpressure policy. The session, worker plumbing and
// canvas sink of that project are NOT copied: its VideoPipeline draws
// VideoFrames on an OffscreenCanvas inside a worker-resident session,
// whereas DeskForge's sink (YUVCanvas WebGL, or the yuv.js worker's RGBA
// output) consumes YUV420 plane objects on the main thread.
// This module therefore runs decoders (one per codec, lazily created)
// in a Blob-URL inline worker (Vite-emitted worker assets would land
// under dist/assets/ with root-absolute paths that break under the
// /webclient/ subpath), extracts I420 planes there, and hands
// main-thread code the same YUV frame shape the OGV decoder produces.
// See NOTICE-webcodecs.txt in this directory.
//
// Codec strings are cortendesk's (same RustDesk-protocol host family):
// vp9 'vp09.00.10.08', av1 'av01.0.08M.08', h264 'avc1.640033',
// hevc 'hev1.1.6.L93.B0', vp8 'vp8'. Note cortendesk deliberately
// advertises ability_h265=0 despite probing ok (some HW HEVC decoders
// accept the config then fail real streams); here HEVC is advertised
// when probed (owner ranking) but a fatal HEVC decode error marks the
// codec dead for the session and re-advertises without it.

// Deterministic fallback order when browser efficiency information is absent
// or tied. The wire format carries abilities and one preference, not a list.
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

// MediaCapabilities describes container playback, not raw WebCodecs streams.
// Use it only to rank configurations already accepted by VideoDecoder.
const CONTENT_TYPES = {
  av1: 'video/mp4', vp9: 'video/webm', h264: 'video/mp4',
  h265: 'video/mp4', vp8: 'video/webm',
};

async function supports(VD, config) {
  try {
    return (await VD.isConfigSupported(config)).supported === true;
  } catch {
    return false;
  }
}

async function probeOne(VD, codec, size) {
  const config = { codec: CODEC_STRINGS[codec], optimizeForLatency: true, ...size };
  if (!await supports(VD, config)) return null;
  const hardware = { ...config, hardwareAcceleration: 'prefer-hardware' };
  // Acceptance of a hardware preference is NOT evidence of hardware decoding.
  return await supports(VD, hardware) ? hardware : config;
}

async function efficiency(codec, size, workload) {
  if (!size.codedWidth) return 1;
  try {
    const mc = globalThis.navigator?.mediaCapabilities;
    if (typeof mc?.decodingInfo !== 'function') return 1;
    // The RustDesk peer does not advertise an exact encoded frame rate or
    // bitrate at login. Use a representative workload, not measured output
    // FPS (which would create a feedback loop when a decoder is overloaded).
    const framerate = workload?.framerate > 0 ? workload.framerate : 30;
    const bitrate = workload?.bitrate > 0 ? workload.bitrate :
      Math.min(50_000_000, Math.max(1, Math.round(size.codedWidth * size.codedHeight * framerate * 0.1)));
    const info = await mc.decodingInfo({
      type: 'file',
      video: {
        contentType: CONTENT_TYPES[codec] + '; codecs="' + CODEC_STRINGS[codec] + '"',
        width: size.codedWidth, height: size.codedHeight, framerate, bitrate,
      },
    });
    // Unsupported container playback or an incomplete result is unknown for
    // WebCodecs. Smooth, efficient > smooth > unknown > reported non-smooth.
    if (info?.supported !== true || typeof info.smooth !== 'boolean') return 1;
    return info.smooth ? (info.powerEfficient === true ? 3 : 2) : 0;
  } catch {
    return 1;
  }
}

// No page-wide cache: probe the configured codec/profile again for a new
// session or display. Only WebCodecs determines the advertised abilities.
// The returned configurations are also used by the lazy worker decoders.
/**
 * @param {{width: number, height: number}} [display]
 * @param {{framerate: number, bitrate: number}} [workload]
 */
export async function probeDecoding(display, workload) {
  const empty = { configs: {}, preference: CODEC_PREFERENCE };
  const VD = globalThis.VideoDecoder;
  if (globalThis.isSecureContext !== true || typeof VD?.isConfigSupported !== 'function') return empty;
  const width = display?.width, height = display?.height;
  const size = Number.isSafeInteger(width) && width > 0 &&
    Number.isSafeInteger(height) && height > 0 ? { codedWidth: width, codedHeight: height } : {};
  const entries = await Promise.all(CODEC_PREFERENCE.map(async (codec) => {
    const config = await probeOne(VD, codec, size);
    return { codec, config, score: config ? await efficiency(codec, size, workload) : -1 };
  }));
  const supported = entries.filter((entry) => entry.config);
  return {
    configs: Object.fromEntries(supported.map(({ codec, config }) => [codec, config])),
    // ECMAScript's stable sort preserves the existing fallback order on ties.
    preference: supported.sort((a, b) => b.score - a.score).map(({ codec }) => codec),
  };
}

// The wire carries abilities for accepted, live decoders. VP9 is always
// available through OGV, even when WebCodecs is unavailable or has failed.
export function buildSupportedDecoding(probed, deadCodecs, preferred = 'auto', ranking = CODEC_PREFERENCE) {
  const dead = new Set(deadCodecs || []);
  const alive = (c) => !!(probed && probed[c]) && !dead.has(c);
  const requested = preferred === 'vp9' || (CODEC_PREFERENCE.includes(preferred) && alive(preferred));
  const preferCodec = requested ? preferred : ranking.find(alive) || 'vp9';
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
// Protocol in: {t:'init', codecs:{av1:VideoDecoderConfig,...}} /
// {t:'frame', codec, data:ArrayBuffer, key, pts(ms)}.
// Out: {t:'yuv', codec, ...planes} (buffers transferred),
// {t:'need-key', codec}, {t:'error', codec, message}.
export const WEBCODEC_WORKER_SOURCE = `
// noinspection
var CODECS = {};
var MAX_QUEUE = ${MAX_DECODE_QUEUE};
var decoders = {};
var failed = {};
var extractChain = Promise.resolve();
function teardown(codec) {
  var st = decoders[codec];
  delete decoders[codec];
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
  var config = CODECS[codec];
  if (!config) { postError(codec, 'no decoder config for ' + codec); return null; }
  var st = { dec: null, awaitingKey: true };
  try {
    if (typeof VideoDecoder === 'undefined') throw new Error('VideoDecoder unavailable in worker');
    var dec = new VideoDecoder({
      output: function (frame) { onOutput(frame); },
      error: function (e) { postError(codec, e); }
    });
    st.dec = dec;
    decoders[codec] = st;
    dec.configure(config);
    return st;
  } catch (e) {
    postError(codec, e);
    return null;
  }
}
function onOutput(frame) {
  // Serialise plane extraction so outputs reach the sink in decode order.
  extractChain = extractChain.then(function () { return extract(frame); }).catch(function (e) { postError('unknown', e); });
}
function extract(frame) {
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
    var msg = {
      t: 'yuv', y: y, u: u, v: v,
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
  if (m.t === 'init') {
    CODECS = m.codecs || {};
    // A withdrawn codec may be usable on a later display. Its old decoder
    // must not resume across a gap in input without waiting for a key frame.
    for (var codec of Object.keys(decoders)) {
      if (!CODECS[codec]) teardown(codec);
    }
    return;
  }
  if (m.t === 'frame') {
    if (failed[m.codec]) return;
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
      if (this._disposed) return;
      const m = e.data;
      if (!m) return;
      if (m.t === 'yuv') this._onYuvFrame(yuvFrameFromPlanes(m));
      else if (m.t === 'need-key') this._onNeedKey(m.codec);
      else if (m.t === 'error') this._onError(m.codec, new Error(m.message || 'webcodecs worker error'));
    };
    worker.onerror = (e) => {
      if (!this._disposed) this._onError('unknown', e);
    };
    this.setConfigs(codecs);
  }

  // Update configurations for future lazy decoders without interrupting an
  // already decoding stream. Display changes recreate the worker as before.
  setConfigs(codecs) {
    this._worker?.postMessage({ t: 'init', codecs: codecs || {} });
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
