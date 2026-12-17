// Canvas frame sink for the Vue shell: renders decoded YUV frames straight to
// a <canvas>.
/// <reference path="./web-assets.d.ts" />
import { webAssetUrl } from "./web-root";

export interface YuvFormat {
  width: number;
  height: number;
  chromaWidth: number;
  chromaHeight: number;
  cropLeft: number;
  cropTop: number;
  cropWidth: number;
  cropHeight: number;
  displayWidth: number;
  displayHeight: number;
}

export interface YuvPlane {
  bytes: Uint8Array;
  stride: number;
}

// Same shape the OGV decoder and the WebCodecs worker emit.
export interface YuvFrame {
  y: YuvPlane;
  u: YuvPlane;
  v: YuvPlane;
  format: YuvFormat;
}

export interface FrameSink {
  attach(canvas: HTMLCanvasElement): void;
  draw(frame: YuvFrame): void;
  detach(): void;
}

type Mode = "webgl" | "worker";
type Presentation = { generation: number; width: number; height: number };
type WorkerFrame = Presentation & { pixels: Uint8Array };

export class CanvasFrameSink implements FrameSink {
  _mode: Mode | undefined;
  _canvas: HTMLCanvasElement | undefined;
  _yuvCanvas: any;
  _worker: Worker | undefined;
  _ctx: CanvasRenderingContext2D | null = null;
  _width = 0;
  _height = 0;
  private generation = 0;

  private readonly onPresented?: (presentation: Presentation) => void;

  constructor(onPresented?: (presentation: Presentation) => void) {
    this.onPresented = onPresented;
  }

  // A capture change invalidates queued conversions, even before another
  // frame arrives. The current canvas is retained until a new frame is drawn.
  setGeneration(generation: number): void {
    this.generation = generation;
  }

  attach(canvas: HTMLCanvasElement): void {
    this.detach();
    this._canvas = canvas;
    // Prefer YUVCanvas' WebGL frame sink: it draws YUV directly on the
    // visible canvas, no readback.
    if (typeof YUVCanvas !== "undefined" && YUVCanvas.WebGLFrameSink.isAvailable()) {
      try {
        this._yuvCanvas = YUVCanvas.attach(canvas, { webGL: true });
        this._mode = "webgl";
        return;
      } catch (e) {
        console.warn("[DeskForge] YUVCanvas WebGL attach failed; falling back to yuv.js", e);
        this._yuvCanvas = undefined;
      }
    }
    // Fallback: the shipped yuv.js worker converts YUV -> RGBA and posts the
    // pixels back; it has no canvas protocol, so the canvas stays on this
    // thread and the result is blitted with putImageData at the tracked
    // display dimensions. (transferControlToOffscreen would hand the canvas
    // to the worker, which cannot draw it.)
    this._ctx = canvas.getContext("2d");
    // yuv.js fetches yuv.wasm relative to its own script URL.
    // Version the worker message contract so a cached legacy worker cannot
    // produce an untagged result for a new client after an upgrade.
    const workerUrl = webAssetUrl("yuv.js");
    workerUrl.searchParams.set("presentation", "1");
    this._worker = new Worker(workerUrl);
    this._worker.onmessage = (e: MessageEvent<WorkerFrame>) => this._drawRgba(e.data);
    this._mode = "worker";
  }

  draw(frame: YuvFrame): void {
    const width = frame.format.displayWidth;
    const height = frame.format.displayHeight;
    const generation = this.generation;
    if (this._mode === "webgl") {
      this._yuvCanvas.drawFrame(frame);
      this.onPresented?.({ generation, width, height });
      return;
    }
    if (this._mode === "worker" && this._worker) {
      // The worker coalesces frames: tag the actual job, not a FIFO of
      // submissions. Its reply must carry the same generation and dimensions.
      this._worker.postMessage({ ...frame, presentationGeneration: generation });
    }
  }

  detach(): void {
    if (this._worker) {
      this._worker.terminate();
      this._worker = undefined;
    }
    this._yuvCanvas = undefined;
    this._ctx = null;
    this._canvas = undefined;
    this._mode = undefined;
    this._width = 0;
    this._height = 0;
  }

  _drawRgba(result: WorkerFrame): void {
    if (!this._ctx || !this._canvas || result?.generation !== this.generation) return;
    const { width, height, pixels: data } = result;
    const size = width * height * 4;
    if (!(width > 0 && height > 0) || !data || data.length !== size) return;
    // Resize only for the frame being presented, never a later queued job.
    if (width !== this._width || height !== this._height) {
      this._width = width;
      this._height = height;
      this._canvas.width = width;
      this._canvas.height = height;
    }
    const pixels = new Uint8ClampedArray(data.buffer as ArrayBuffer, data.byteOffset, size);
    this._ctx.putImageData(new ImageData(pixels, width, height), 0, 0);
    this.onPresented?.({ generation: result.generation, width, height });
  }
}

export function createFrameSink(): FrameSink {
  return new CanvasFrameSink();
}
