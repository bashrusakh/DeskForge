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
self.addEventListener('message', (e) => {
  var out = I420ToARGB(e.data);
  // Exactly one completion per submission, including a not-yet-ready drop.
  self.postMessage(out || null, out ? [out.buffer] : []);
  if (!out && !droppedBeforeReady) {
    droppedBeforeReady = true;
    console.warn('yuv: dropped frame before wasm init');
  }
});
