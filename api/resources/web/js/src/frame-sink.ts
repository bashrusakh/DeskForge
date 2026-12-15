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

export class CanvasFrameSink implements FrameSink {
  _mode: Mode | undefined;
  _canvas: HTMLCanvasElement | undefined;
  _yuvCanvas: any;
  _worker: Worker | undefined;
  _ctx: CanvasRenderingContext2D | null = null;
  _width = 0;
  _height = 0;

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
    this._worker = new Worker(webAssetUrl("yuv.js"));
    this._worker.onmessage = (e: MessageEvent) => this._drawRgba(e.data as Uint8Array);
    this._mode = "worker";
  }

  draw(frame: YuvFrame): void {
    const width = frame.format.displayWidth;
    const height = frame.format.displayHeight;
    if (width !== this._width || height !== this._height) {
      this._width = width;
      this._height = height;
      // Worker/2d mode owns the backing store; YUVCanvas sizes its own
      // canvas from the frame in WebGL mode.
      if (this._mode === "worker" && this._canvas) {
        this._canvas.width = width;
        this._canvas.height = height;
      }
    }
    if (this._mode === "webgl") {
      this._yuvCanvas.drawFrame(frame);
      return;
    }
    if (this._mode === "worker" && this._worker) {
      // yuv.js detaches y/u/v buffers while converting in the worker, so the
      // sink choice above must happen before the frame is posted.
      this._worker.postMessage(frame);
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

  _drawRgba(data: Uint8Array): void {
    if (!this._ctx || !this._width || !this._height) return;
    const size = this._width * this._height * 4;
    if (data.length < size) return;
    const pixels = new Uint8ClampedArray(data.buffer as ArrayBuffer, data.byteOffset, size);
    this._ctx.putImageData(new ImageData(pixels, this._width, this._height), 0, 0);
  }
}

export function createFrameSink(): FrameSink {
  return new CanvasFrameSink();
}
