var wasmExports;

fetch('yuv.wasm').then(function (res) { return res.arrayBuffer(); })
  .then(function (file) { return WebAssembly.instantiate(file); })
  .then(function (wasm) {
    wasmExports = wasm.instance.exports;
    console.log('yuv ready');
  });

var yPtr, yPtrLen, uPtr, uPtrLen, vPtr, vPtrLen, outPtr, outPtrLen;
let testSpeed = [0, 0];
function I420ToARGB(yb) {
  if (!wasmExports) return;
  var tm0 = new Date().getTime();
  var { malloc, free, memory } = wasmExports;
  let n = yb.y.bytes.length;
  if (yPtrLen != n) {
    if (yPtr) free(yPtr);
    yPtrLen = n;
    yPtr = malloc(n);
  }
  n = yb.u.bytes.length;
  if (uPtrLen != n) {
    if (uPtr) free(uPtr);
    uPtrLen = n;
    uPtr = malloc(n);
  }
  n = yb.v.bytes.length;
  if (vPtrLen != n) {
    if (vPtr) free(vPtr);
    vPtrLen = n;
    vPtr = malloc(n);
  }
  var w = yb.format.width;
  var h = yb.format.height;
  n = w * h * 4;
  const newOutput = outPtrLen !== n;
  if (newOutput) {
    if (outPtr) free(outPtr);
    outPtrLen = n;
    outPtr = malloc(n);
  }
  // malloc may grow WASM memory and detach the preceding buffer.
  var HEAPU8 = new Uint8Array(memory.buffer);
  HEAPU8.set(yb.y.bytes, yPtr);
  HEAPU8.set(yb.u.bytes, uPtr);
  HEAPU8.set(yb.v.bytes, vPtr);
  if (newOutput) HEAPU8.fill(255, outPtr, outPtr + n);
  // var res = wasmExports.I420ToARGB(yPtr, yb.y.stride, uPtr, yb.u.stride, vPtr, yb.v.stride, outPtr, w * 4, w, h);
  // var res = wasmExports.AVX_YUV_to_ARGB(outPtr, yPtr, yb.y.stride, uPtr, yb.u.stride, vPtr, yb.v.stride, w, h);
  var res = wasmExports.yuv420_rgb24_std(w, h, yPtr, uPtr, vPtr, yb.y.stride, yb.v.stride, outPtr, w * 4, 1);
  var out = HEAPU8.slice(outPtr, outPtr + n);
  testSpeed[1] += new Date().getTime() - tm0;
  testSpeed[0] += 1;
  if (testSpeed[0] > 30) {
    console.log('yuv: ' + parseInt('' + testSpeed[1] / testSpeed[0]));
    testSpeed = [0, 0];
  }
  return out;
}

var droppedBeforeReady = false;
var legacyFrame;
var legacyScheduled = false;

function convertToRgba(frame) {
  var out = I420ToARGB(frame);
  if (!out && !droppedBeforeReady) {
    droppedBeforeReady = true;
    console.warn('yuv: dropped frame before wasm init');
  }
  return out;
}

function convert(frame) {
  var out = convertToRgba(frame);
  // Version 2 uses one completion per request, including early drops.
  // Keep the older tagged and raw protocols for already-loaded clients.
  if (frame.presentationVersion === 2) {
    self.postMessage({ generation: frame.presentationGeneration, pixels: out || null }, out ? [out.buffer] : []);
  } else if (out) {
    if (typeof frame.presentationGeneration === 'number') {
      self.postMessage({ generation: frame.presentationGeneration, width: frame.format.displayWidth,
        height: frame.format.displayHeight, pixels: out }, [out.buffer]);
    } else self.postMessage(out, [out.buffer]);
  }
}

// Version 3 transfers an ImageBitmap when available and otherwise falls back
// to the version 2 RGBA pixel reply.
function convertBitmap(frame) {
  var out = convertToRgba(frame);
  var generation = frame.presentationGeneration;
  if (!out) {
    self.postMessage({ generation: generation, pixels: null });
    return;
  }
  function postPixels() {
    self.postMessage({ generation: generation, pixels: out }, [out.buffer]);
  }
  if (typeof ImageData !== 'function' || typeof createImageBitmap !== 'function') {
    postPixels();
    return;
  }
  var imageData;
  try {
    imageData = new ImageData(
      new Uint8ClampedArray(out.buffer, out.byteOffset, out.length),
      frame.format.width, frame.format.height);
  } catch (e) {
    postPixels();
    return;
  }
  var pending;
  try {
    pending = createImageBitmap(imageData);
  } catch (e) {
    postPixels();
    return;
  }
  Promise.resolve(pending).then(function (bitmap) {
    if (!bitmap) {
      postPixels();
      return;
    }
    try {
      self.postMessage({ generation: generation, bitmap: bitmap }, [bitmap]);
    } catch (e) {
      try { bitmap.close(); } catch (e) {}
      postPixels();
    }
  }, postPixels);
}

self.addEventListener('message', (e) => {
  if (e.data.presentationVersion === 3) {
    convertBitmap(e.data);
    return;
  }
  if (e.data.presentationVersion === 2) {
    convert(e.data);
    return;
  }
  // Coalesce legacy clients' submissions without an idle polling loop.
  legacyFrame = e.data;
  if (legacyScheduled) return;
  legacyScheduled = true;
  setTimeout(() => {
    legacyScheduled = false;
    var frame = legacyFrame;
    legacyFrame = undefined;
    convert(frame);
  }, 1);
});
