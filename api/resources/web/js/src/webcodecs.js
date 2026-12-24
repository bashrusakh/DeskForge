// WebCodecs decoding (optional fast path), OGV remains the VP9 fallback.
//
// Adapted from marcpope/cortendesk webclient/src/media/video.ts
// @ fb1095305f851583c2dc8ebe8c7aca2d759ab91d (AGPL-3.0): the
// VideoDecoder.isConfigSupported probe + codec strings, await-key /
// decode-queue backpressure policy. The session, worker plumbing and
// canvas sink of that project are NOT copied: DeskForge retains its own
// main-thread DOM canvas and OGV fallback, so the worker rasterizes frames
// on an OffscreenCanvas only for cheap ImageBitmap presentation. When that
// is unavailable it transfers VideoFrames for direct main-thread drawing,
// with browser ImageBitmap conversion and actual I420 data as further
// fallbacks. Only one result may await main-thread consumption; the main
// thread presents at most one result per animation frame, always the newest.
// See NOTICE-webcodecs.txt in this directory.
//
// Codec strings are cortendesk's (same RustDesk-protocol host family):
// vp9 'vp09.00.10.08', av1 'av01.0.08M.08', h264 'avc1.640033',
// hevc 'hev1.1.6.L93.B0', vp8 'vp8'. Note cortendesk deliberately
// advertises ability_h265=0 despite probing ok (some HW HEVC decoders
// accept the config then fail real streams); here HEVC is advertised
// when probed (owner ranking) but a fatal HEVC decode error marks the
// codec dead for the session and re-advertises without it.

import { animationFrameScheduler, FrameCoalescer } from "./frame-coalescer";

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
const PREFER_ENUM = { auto: 0, av1: 5, vp9: 1, h264: 2, h265: 3, vp8: 4 };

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

// Level limits for the existing 8-bit profiles (not a bitstream parser).
// [level, max picture units, units/sec, max width, max height].
// AVC uses 16x16 macroblocks; HEVC uses luma samples. Their maximum
// side is sqrt(8 * max picture units), per Annex A of H.264 / H.265.
// VP9: https://www.webmproject.org/vp9/levels/
// AV1: https://aomediacodec.github.io/av1-spec/#levels
// AVC / HEVC: https://www.itu.int/rec/T-REC-H.264/ and
// https://www.itu.int/rec/T-REC-H.265/ (Annex A).
const LEVELS = {
  vp9: [
    [10, 36864, 829440, 512], [11, 73728, 2764800, 768],
    [20, 122880, 4608000, 960], [21, 245760, 9216000, 1344],
    [30, 552960, 20736000, 2048], [31, 983040, 36864000, 2752],
    [40, 2228224, 83558400, 4160], [41, 2228224, 160432128, 4160],
    [50, 8912896, 311951360, 8384], [51, 8912896, 588251136, 8384],
    [52, 8912896, 1176502272, 8384], [60, 35651584, 1176502272, 16832],
    [61, 35651584, 2353004544, 16832], [62, 35651584, 4706009088, 16832],
  ],
  av1: [
    [0, 147456, 4423680, 2048, 1152], [1, 278784, 8363520, 2816, 1584],
    [4, 665856, 19975680, 4352, 2448], [5, 1065024, 31950720, 5504, 3096],
    [8, 2359296, 70778880, 6144, 3456], [9, 2359296, 141557760, 6144, 3456],
    [12, 8912896, 267386880, 8192, 4352], [13, 8912896, 534773760, 8192, 4352],
    [14, 8912896, 1069547520, 8192, 4352], [16, 35651584, 1069547520, 16384, 8704],
    [17, 35651584, 2139095040, 16384, 8704], [18, 35651584, 4278190080, 16384, 8704],
  ],
  h264: [
    [10, 99, 1485], [11, 396, 3000], [12, 396, 6000], [13, 396, 11880],
    [20, 396, 11880], [21, 792, 19800], [22, 1620, 20250], [30, 1620, 40500],
    [31, 3600, 108000], [32, 5120, 216000], [40, 8192, 245760],
    [42, 8704, 522240], [50, 22080, 589824], [51, 36864, 983040],
    [52, 36864, 2073600], [60, 139264, 4177920], [61, 139264, 8355840],
    [62, 139264, 16711680],
  ],
  h265: [
    [30, 36864, 552960], [60, 122880, 3686400], [63, 245760, 7372800],
    [90, 552960, 16588800], [93, 983040, 33177600], [120, 2228224, 66846720],
    [123, 2228224, 133693440], [150, 8912896, 267386880],
    [153, 8912896, 534773760], [156, 8912896, 1069547520],
    [180, 35651584, 1069547520], [183, 35651584, 2139095040],
    [186, 35651584, 4278190080],
  ],
};

export function codecStringForWorkload(codec, size, framerate = 30) {
  if (!size.codedWidth || codec === 'vp8') return CODEC_STRINGS[codec];
  const unit = codec === 'h264' ? 16 : 1;
  const width = Math.ceil(size.codedWidth / unit);
  const height = Math.ceil(size.codedHeight / unit);
  const picture = width * height;
  const entry = LEVELS[codec]?.find(([, maxPicture, maxRate, maxWidth = Math.sqrt(8 * maxPicture), maxHeight = maxWidth]) =>
    picture <= maxPicture && picture * framerate <= maxRate && width <= maxWidth && height <= maxHeight);
  if (!entry) return null;
  const [level] = entry;
  switch (codec) {
    case 'vp9': return 'vp09.00.' + String(level).padStart(2, '0') + '.08';
    case 'av1': return 'av01.0.' + String(level).padStart(2, '0') + 'M.08';
    case 'h264': return 'avc1.6400' + level.toString(16).padStart(2, '0');
    case 'h265': return 'hev1.1.6.L' + level + '.B0';
  }
}

async function probeOne(VD, codecString, size) {
  if (!codecString) return null;
  const config = { codec: codecString, optimizeForLatency: true, ...size };
  if (!await supports(VD, config)) return null;
  const hardware = { ...config, hardwareAcceleration: 'prefer-hardware' };
  // Acceptance of a hardware preference is NOT evidence of hardware decoding.
  return await supports(VD, hardware) ? hardware : config;
}

async function efficiency(codec, config, size, framerate, workload) {
  if (!size.codedWidth) return 1;
  try {
    const mc = globalThis.navigator?.mediaCapabilities;
    if (typeof mc?.decodingInfo !== 'function') return 1;
    // The RustDesk peer does not advertise an exact encoded frame rate or
    // bitrate at login. Use a representative workload, not measured output
    // FPS (which would create a feedback loop when a decoder is overloaded).
    const bitrate = workload?.bitrate > 0 ? workload.bitrate :
      Math.min(50_000_000, Math.max(1, Math.round(size.codedWidth * size.codedHeight * framerate * 0.1)));
    const info = await mc.decodingInfo({
      type: 'file',
      video: {
        contentType: CONTENT_TYPES[codec] + '; codecs="' + config.codec + '"',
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
  const framerate = Number.isFinite(workload?.framerate) && workload.framerate > 0 ? workload.framerate : 30;
  const entries = await Promise.all(CODEC_PREFERENCE.map(async (codec) => {
    const config = await probeOne(VD, codecStringForWorkload(codec, size, framerate), size);
    return { codec, config, score: config ? await efficiency(codec, config, size, framerate, workload) : -1 };
  }));
  const supported = entries.filter((entry) => entry.config);
  return {
    configs: Object.fromEntries(supported.map(({ codec, config }) => [codec, config])),
    // ECMAScript's stable sort preserves the existing fallback order on ties.
    preference: supported.sort((a, b) => b.score - a.score).map(({ codec }) => codec),
  };
}

const PEER_ENCODED_CODECS = ['h264', 'h265', 'vp8', 'av1'];

// Host encoder availability from PeerInfo.encoding / Misc.supported_encoding.
// Older peers without an encoding payload stay unrestricted; VP9 is the
// implicit RustDesk baseline, and SupportedEncoding has no vp9 field.
export function peerSupportsCodec(encoding, codec) {
  if (codec === 'vp9') return true;
  if (!PEER_ENCODED_CODECS.includes(codec)) return false;
  if (!encoding) return true;
  return !!encoding[codec];
}

// The wire carries abilities for accepted, live decoders. VP9 is always
// available through OGV, even when WebCodecs is unavailable or has failed.
/**
 * @param {Record<string, unknown> | null | undefined} probed
 * @param {Iterable<string> | null | undefined} deadCodecs
 * @param {string} [preferred]
 * @param {string[]} [ranking]
 * @param {{ h264?: boolean, h265?: boolean, vp8?: boolean, av1?: boolean } | undefined} [peerEncoding]
 */
export function buildSupportedDecoding(
  probed, deadCodecs, preferred = 'auto', ranking = CODEC_PREFERENCE, peerEncoding = undefined
) {
  const dead = new Set(deadCodecs || []);
  const alive = (c) => !!(probed && probed[c]) && !dead.has(c);
  const requested = preferred === 'vp9' || (CODEC_PREFERENCE.includes(preferred) && alive(preferred));
  let preferCodec;
  if (preferred === 'auto') {
    preferCodec = 'auto';
  } else if (requested) {
    preferCodec = peerSupportsCodec(peerEncoding, preferred) ? preferred : 'auto';
  } else {
    preferCodec = ranking.find(alive) || 'vp9';
  }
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
// {t:'select', codec, generation} / {t:'frame', codec, data:ArrayBuffer, key, pts(ms)} /
// {t:'batch', codec, buffer:ArrayBuffer, frames:[{offset, length, key, pts(ms)}]}.
// A batch transfers one decoded message buffer and decodes frame views in order.
// Out: {t:'native'|'raster'|'bitmap', frame, codec, revision, decoded, queueSize, coalesced} or
// {t:'yuv', codec, revision, decoded, queueSize, coalesced, ...planes};
// coalesced is the cumulative count of decoded results replaced while pending.
// native carries a transferred VideoFrame, raster a worker-rasterized
// ImageBitmap, and bitmap a createImageBitmap result.
// main returns {t:'consumed', fallback?} after handling each result.
// {t:'need-key', codec, queueSize?, dropped?}, {t:'error', codec, message}.
export const WEBCODEC_WORKER_SOURCE = `
// noinspection
var CODECS = {};
var MAX_QUEUE = ${MAX_DECODE_QUEUE};
var decoders = {};
var failed = {};
// One retry with the previously accepted default configuration per codec
// per worker. Do not retry the hardware hint on later config updates.
var defaultOnly = {};
var native = null;
var bitmap = false;
var raster = false;
var rasterCanvas = null;
var rasterCtx = null;
var revisions = {};
var outstanding = false;
var extracting = false;
var pending = null;
var decoded = 0;
var coalesced = 0;
var activeCodec = null;
var activeGeneration = 0;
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
function decoderConfig(codec) {
  var config = CODECS[codec];
  if (!config || !defaultOnly[codec]) return config;
  var fallback = Object.assign({}, config);
  delete fallback.hardwareAcceleration;
  return fallback;
}
function decoderError(codec, st, e) {
  if (decoders[codec] !== st) return;
  if (st.config.hardwareAcceleration === 'prefer-hardware' && !defaultOnly[codec]) {
    defaultOnly[codec] = true;
    teardown(codec);
    self.postMessage({ t: 'need-key', codec: codec, coalesced: coalesced });
    return;
  }
  postError(codec, e);
}
function getState(codec) {
  if (decoders[codec]) return decoders[codec];
  var config = decoderConfig(codec);
  if (!config) { postError(codec, 'no decoder config for ' + codec); return null; }
  var st = { dec: null, awaitingKey: true, config: config, revision: revisions[codec] || 0, generation: activeGeneration };
  decoders[codec] = st;
  try {
    if (typeof VideoDecoder === 'undefined') throw new Error('VideoDecoder unavailable in worker');
    var dec = new VideoDecoder({
      output: function (frame) { onOutput(codec, st, frame); },
      error: function (e) { decoderError(codec, st, e); }
    });
    st.dec = dec;
    dec.configure(config);
    return decoders[codec] === st ? st : null;
  } catch (e) {
    decoderError(codec, st, e);
    return null;
  }
}
function onOutput(codec, st, frame) {
  if (decoders[codec] !== st || codec !== activeCodec || st.generation !== activeGeneration) { frame.close(); return; }
  decoded++;
  if (pending) coalesced++;
  dropPending();
  pending = { codec: codec, st: st, frame: frame };
  pump();
}
function disableRaster() {
  raster = false;
  rasterCanvas = null;
  rasterCtx = null;
}
function rasterize(frame) {
  if (!raster) return null;
  try {
    var width = frame.displayWidth;
    var height = frame.displayHeight;
    if (!(width > 0) || !(height > 0)) throw new Error('Invalid frame display size');
    var canvas = rasterCanvas;
    if (!canvas) {
      if (typeof OffscreenCanvas !== 'function') throw new Error('OffscreenCanvas unavailable');
      canvas = new OffscreenCanvas(width, height);
      var ctx = canvas.getContext('2d', { alpha: false });
      if (!ctx || typeof canvas.transferToImageBitmap !== 'function') {
        throw new Error('OffscreenCanvas 2D unavailable');
      }
      rasterCanvas = canvas;
      rasterCtx = ctx;
    }
    if (canvas.width !== width) canvas.width = width;
    if (canvas.height !== height) canvas.height = height;
    rasterCtx.drawImage(frame, 0, 0, width, height);
    var image = canvas.transferToImageBitmap();
    if (!image) throw new Error('OffscreenCanvas produced no bitmap');
    return image;
  } catch (e) {
    disableRaster();
    return null;
  }
}
function pump() {
  if (outstanding || extracting || !pending) return;
  var item = pending;
  pending = null;
  var frame = item.frame;
  if (raster) {
    var image = rasterize(frame);
    if (image) {
      var posted = false;
      try {
        self.postMessage({ t: 'raster', codec: item.codec, revision: item.st.revision, generation: item.st.generation, frame: image, decoded: decoded, queueSize: item.st.dec.decodeQueueSize, coalesced: coalesced }, [image]);
        posted = true;
      } catch (e) {
        try { image.close(); } catch (closeError) {}
        disableRaster();
      }
      if (posted) {
        outstanding = true;
        decoded = 0;
        frame.close();
        return;
      }
    }
  }
  if (native) {
    try {
      self.postMessage({ t: 'native', codec: item.codec, revision: item.st.revision, generation: item.st.generation, frame: frame, decoded: decoded, queueSize: item.st.dec.decodeQueueSize, coalesced: coalesced }, [frame]);
      outstanding = true;
      decoded = 0;
      return; // ownership moved to the receiving thread
    } catch (e) {
      // Transfer may be unsupported even when decoding is supported.
      native = false;
    }
  }
  extracting = true;
  extract(item.codec, item.st, frame).catch(function (e) {
    decoderError(item.codec, item.st, e);
  }).finally(function () {
    extracting = false;
    pump();
  });
}
async function extract(codec, st, frame) {
  function current() {
    return decoders[codec] === st && codec === activeCodec && st.generation === activeGeneration;
  }
  try {
    if (!current()) return;
    if (bitmap) {
      var image = null;
      try {
        // Browser conversion honors visibleRect and color space; explicitly
        // retain the display dimensions (including non-square pixel scaling).
        image = await createImageBitmap(frame, {
          resizeWidth: frame.displayWidth, resizeHeight: frame.displayHeight
        });
        if (!current()) return;
        self.postMessage({ t: 'bitmap', codec: codec, revision: st.revision, generation: st.generation, frame: image, decoded: decoded, queueSize: st.dec.decodeQueueSize, coalesced: coalesced }, [image]);
        image = null; // ownership moved
        outstanding = true;
        decoded = 0;
        return;
      } catch (e) {
        if (!current()) return;
        bitmap = false;
      } finally {
        if (image) image.close();
      }
    }
    if (!current()) return;
    // copyTo does not promise conversion to a YUV format. Only extract
    // I420 when that is already the frame's native pixel format.
    if (frame.format !== 'I420') throw new Error('Unsupported readback format: ' + frame.format);
    var buf = new ArrayBuffer(frame.allocationSize());
    var layout = await frame.copyTo(buf);
    if (!current()) return;
    var rect = frame.visibleRect;
    var cw = Math.ceil(rect.width / 2), ch = Math.ceil(rect.height / 2);
    var rows = [rect.height, ch, ch], widths = [rect.width, cw, cw];
    if (layout.length !== 3) throw new Error('Invalid I420 plane count');
    function plane(i) {
      var lay = layout[i];
      var size = lay.stride * rows[i];
      if (!Number.isSafeInteger(lay.stride) || lay.stride < widths[i] ||
          !Number.isSafeInteger(lay.offset) || lay.offset < 0 ||
          lay.offset + size > buf.byteLength) throw new Error('Invalid I420 plane layout');
      // Views of one transferred allocation, not three additional copies.
      return new Uint8Array(buf, lay.offset, size);
    }
    var y = plane(0), u = plane(1), v = plane(2);
    self.postMessage({
      t: 'yuv', codec: codec, revision: st.revision, generation: st.generation, decoded: decoded, queueSize: st.dec.decodeQueueSize, coalesced: coalesced, y: y, u: u, v: v,
      yStride: layout[0].stride, uStride: layout[1].stride, vStride: layout[2].stride,
      width: rect.width, height: rect.height, chromaWidth: cw, chromaHeight: ch,
      cropLeft: 0, cropTop: 0, cropWidth: rect.width, cropHeight: rect.height,
      displayWidth: frame.displayWidth, displayHeight: frame.displayHeight
    }, [buf]);
    outstanding = true;
    decoded = 0;
  } finally {
    frame.close();
  }
}
function decodeFrame(codec, data, key, pts) {
  if (failed[codec] || codec !== activeCodec) return;
  var st = getState(codec);
  if (!st) return;
  if (st.awaitingKey && !key) {
    self.postMessage({ t: 'need-key', codec: codec, queueSize: st.dec.decodeQueueSize, dropped: 1, coalesced: coalesced });
    return;
  }
  if (!key && st.dec.decodeQueueSize > MAX_QUEUE) {
    st.awaitingKey = true;
    self.postMessage({ t: 'need-key', codec: codec, queueSize: st.dec.decodeQueueSize, dropped: 1, coalesced: coalesced });
    return;
  }
  try {
    st.dec.decode(new EncodedVideoChunk({
      type: key ? 'key' : 'delta',
      timestamp: pts * 1000,
      data: data
    }));
    st.awaitingKey = false;
  } catch (err) { decoderError(codec, st, err); }
}
self.addEventListener('message', function (e) {
  var m = e.data;
  if (!m) return;
  if (m.t === 'consumed') {
    if (m.fallback === 'raster') disableRaster();
    else if (m.fallback) {
      native = false;
      disableRaster();
      if (m.fallback === 'bitmap') bitmap = false;
    }
    outstanding = false;
    pump();
    return;
  }
  if (m.t === 'init') {
    if (native === null) {
      native = !!m.native;
      bitmap = native && typeof createImageBitmap === 'function';
      raster = native && typeof OffscreenCanvas === 'function';
    }
    CODECS = m.codecs || {};
    revisions = m.revisions || {};
    // Changed or withdrawn configurations invalidate the old decoder.
    // The next key frame starts a fresh decoder with the accepted config.
    for (var codec of Object.keys(decoders)) {
      var next = decoderConfig(codec);
      if (!next || JSON.stringify(next) !== JSON.stringify(decoders[codec].config)) {
        teardown(codec);
        if (next) self.postMessage({ t: 'need-key', codec: codec, coalesced: coalesced });
      } else {
        decoders[codec].revision = revisions[codec] || 0;
      }
    }
    return;
  }
  if (m.t === 'select') {
    // A stream may leave and later return to the same codec. Its old
    // decoded output and reference frames must not cross that boundary.
    // Re-enter at a key frame; retain the session-wide failure policy.
    dropPending();
    if (m.codec) teardown(m.codec);
    activeCodec = m.codec;
    activeGeneration = m.generation;
    return;
  }
  if (m.t === 'frame') {
    decodeFrame(m.codec, m.data, m.key, m.pts);
    return;
  }
  if (m.t === 'batch') {
    for (var i = 0; i < m.frames.length; i++) {
      var f = m.frames[i];
      decodeFrame(m.codec, new Uint8Array(m.buffer, f.offset, f.length), f.key, f.pts);
    }
  }
});
`;

function isImageResult(type) {
  return type === 'native' || type === 'raster' || type === 'bitmap';
}

function presentationPathFor(type) {
  switch (type) {
    case 'raster': return 'webcodecs:raster';
    case 'native': return 'webcodecs:native';
    case 'bitmap': return 'webcodecs:bitmap';
    case 'yuv': return 'webcodecs:yuv';
    default: return null;
  }
}

function defaultNow() {
  return typeof performance !== 'undefined' && typeof performance.now === 'function'
    ? performance.now()
    : Date.now();
}

// Decoded RustDesk frames are protobuf byte views into one message
// ArrayBuffer. Transfer it once with descriptors; non-shared or
// caller-owned frames keep the per-frame copy path.
function sharedFrameBatch(frames) {
  const first = frames[0]?.data;
  if (!ArrayBuffer.isView(first)) return null;
  const buffer = first.buffer;
  if (Object.prototype.toString.call(buffer) !== '[object ArrayBuffer]') return null;
  const descriptors = [];
  for (const f of frames) {
    const data = f?.data;
    if (!ArrayBuffer.isView(data) || data.buffer !== buffer) return null;
    const offset = data.byteOffset;
    const length = data.byteLength;
    if (!Number.isSafeInteger(offset) || !Number.isSafeInteger(length) ||
        offset < 0 || length < 0 || offset + length > buffer.byteLength) return null;
    descriptors.push({ offset, length, key: !!f.key, pts: Number(f.pts) || 0 });
  }
  return { buffer, frames: descriptors };
}

// Main-thread handle for the decode worker. Decoding itself is async
// (VideoDecoder.decode only enqueues), so pushFrames never blocks the
// caller's message loop.
export class WebCodecsPipeline {
  constructor(callbacks) {
    this._onYuvFrame = callbacks.onYuvFrame;
    this._onNativeFrame = callbacks.onNativeFrame;
    this._onDecoded = callbacks.onDecoded;
    this._activeCodec = null;
    this._activeGeneration = 0;
    this._configs = {};
    this._revisions = {};
    this._onNeedKey = callbacks.onNeedKey;
    this._onDecodeTelemetry = callbacks.onDecodeTelemetry;
    this._onMainCoalesced = callbacks.onMainCoalesced;
    this._onPresentationWait = callbacks.onPresentationWait;
    this._onPresentationPath = callbacks.onPresentationPath;
    this._onFramePresented = callbacks.onFramePresented;
    this._onError = callbacks.onError;
    this._now = typeof callbacks.now === 'function' ? callbacks.now : defaultNow;
    this._lastWorkerCoalesced = 0;
    this._worker = null;
    this._objectUrl = null;
    this._disposed = false;
    // Presentation runs at most once per animation frame; a result that is
    // still waiting when a newer one arrives is answered and released.
    this._presentation = new FrameCoalescer(
      animationFrameScheduler,
      (entry) => this._present(entry),
      (entry, reason) => this._discard(entry, reason)
    );
  }

  start(codecs) {
    this._lastWorkerCoalesced = 0;
    const blob = new Blob([WEBCODEC_WORKER_SOURCE], { type: 'text/javascript' });
    this._objectUrl = URL.createObjectURL(blob);
    const worker = new Worker(this._objectUrl);
    this._worker = worker;
    worker.onmessage = (e) => {
      const m = e.data;
      if (!m) return;
      const image = isImageResult(m.t);
      if (this._disposed) {
        if (image) m.frame.close();
        return;
      }
      const arrivedAt = image || m.t === 'yuv' ? this._now() : 0;
      let coalescedDelta;
      if (typeof m.coalesced === 'number' && Number.isFinite(m.coalesced) && m.coalesced >= 0) {
        coalescedDelta = Math.max(0, m.coalesced - this._lastWorkerCoalesced);
        this._lastWorkerCoalesced = m.coalesced;
      }
      if (typeof m.queueSize === 'number' || typeof m.dropped === 'number' || coalescedDelta !== undefined) {
        try { this._onDecodeTelemetry?.(m.queueSize, m.dropped, coalescedDelta); } catch { /* ignored */ }
      }
      if (image || m.t === 'yuv') {
        // Statistics must not interrupt the frame-consumption protocol.
        try { this._onDecoded?.(m.decoded); } catch { /* ignored */ }
        if (this._current(m)) this._presentation.push({ message: m, arrivedAt });
        else this._settle(m, false);
      } else if (m.t === 'need-key') this._onNeedKey(m.codec);
      else if (m.t === 'error') this._onError(m.codec, new Error(m.message || 'webcodecs worker error'));
    };
    worker.onerror = (e) => {
      if (!this._disposed) this._onError('unknown', e);
    };
    this.setConfigs(codecs);
  }

  // The worker retains unchanged decoders and restarts only those whose
  // accepted configuration changed, waiting for the next key frame.
  setConfigs(codecs) {
    const next = codecs || {};
    for (const codec of new Set([...Object.keys(this._configs), ...Object.keys(next)])) {
      if (JSON.stringify(this._configs[codec]) !== JSON.stringify(next[codec])) {
        this._revisions[codec] = (this._revisions[codec] || 0) + 1;
      }
    }
    this._configs = next;
    this._worker?.postMessage({ t: 'init', codecs: this._configs, revisions: this._revisions, native: !!this._onNativeFrame });
  }

  selectCodec(codec) {
    if (!this._worker || this._disposed || this._activeCodec === codec) return;
    this._activeCodec = codec;
    this._worker.postMessage({ t: 'select', codec, generation: ++this._activeGeneration });
    // A retained result belongs to the previous selection.
    this._presentation.cancel();
  }

  // transferSharedBuffer marks frames from a consumed decoded message whose
  // shared buffer may be transferred; generic callers keep ownership and copy.
  pushFrames(codec, frames, transferSharedBuffer = false) {
    if (!this._worker || this._disposed || !frames.length) return;
    this.selectCodec(codec);
    if (transferSharedBuffer) {
      const batch = sharedFrameBatch(frames);
      if (batch) {
        try {
          this._worker.postMessage(
            { t: 'batch', codec, buffer: batch.buffer, frames: batch.frames },
            [batch.buffer]
          );
          return;
        } catch {
          // Transfer may be unsupported or rejected; fall back to copies.
        }
      }
    }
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
    // Terminating the worker needs no answer; just release what it sent.
    this._presentation.cancel();
    try { this._worker?.terminate(); } catch { /* already gone */ }
    this._worker = null;
    if (this._objectUrl) {
      try { URL.revokeObjectURL(this._objectUrl); } catch { /* already gone */ }
      this._objectUrl = null;
    }
  }

  _current(m) {
    return m.codec === this._activeCodec && !!this._configs[m.codec] &&
      m.revision === this._revisions[m.codec] && m.generation === this._activeGeneration;
  }

  _notify(callback, value) {
    if (!callback) return;
    try { callback(value); } catch { /* statistics must not interrupt presentation */ }
  }

  _discard(entry, reason) {
    if (reason === 'superseded') this._notify(this._onMainCoalesced, 1);
    this._settle(entry.message, false);
  }

  _reportPath(type) {
    const path = presentationPathFor(type);
    if (path) this._notify(this._onPresentationPath, path);
  }

  // Only a result actually handed to the sink counts: stale, superseded,
  // cancelled and failed results never reach here.
  _reportPresented() {
    this._notify(this._onFramePresented, this._now());
  }

  // Runs on the animation frame for the retained newest result.
  _present(entry) {
    const m = entry.message;
    this._notify(this._onPresentationWait, Math.max(0, this._now() - entry.arrivedAt));
    if (this._disposed || !this._current(m)) return this._settle(m, false);
    const image = isImageResult(m.t);
    let fallback = false;
    try {
      if (image) {
        if (!this._onNativeFrame?.(m.frame, m.codec)) {
          fallback = m.t;
          this._onNeedKey(m.codec);
        } else {
          this._reportPath(m.t);
          this._reportPresented();
        }
      } else {
        this._onYuvFrame(yuvFrameFromPlanes(m), m.codec);
        this._reportPath(m.t);
        this._reportPresented();
      }
    } catch (err) {
      if (image) {
        fallback = m.t;
        this._onNeedKey(m.codec);
      } else this._onError(m.codec, err);
    } finally {
      this._settle(m, fallback);
    }
  }

  // The worker keeps one result outstanding until it is answered. Every
  // received result reaches exactly one consumed, including frames that are
  // superseded or cancelled before presentation.
  _settle(m, fallback) {
    if (isImageResult(m.t)) m.frame.close();
    if (!this._disposed) this._worker?.postMessage({ t: 'consumed', fallback });
  }
}
