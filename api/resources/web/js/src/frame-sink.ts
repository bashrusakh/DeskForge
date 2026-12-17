// Canvas frame sink for the Vue shell: native VideoFrames and legacy YUV.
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
  drawNativeFrame?(frame: VideoFrame): boolean;
  reset?(): void;
  takePresentedFrames?(): number;
  detach(): void;
}

// Keep one visible canvas (including for capture), with a lazily created
// YUV conversion surface only when the legacy path is actually needed.
export class CanvasFrameSink implements FrameSink {
  private canvas?: HTMLCanvasElement;
  private ctx: CanvasRenderingContext2D | null = null;
  private yuvCanvas: any;
  private conversionCanvas?: HTMLCanvasElement;
  private worker?: Worker;
  private inFlight?: YuvFormat;
  private pending?: YuvFrame;
  private presented = 0;

  constructor(private readonly onPresented?: (width: number, height: number) => void) {}

  attach(canvas: HTMLCanvasElement): void {
    this.detach();
    this.canvas = canvas;
    this.ctx = canvas.getContext("2d", { alpha: false });
  }

  private size(width: number, height: number): void {
    if (!this.canvas) return;
    if (this.canvas.width !== width) this.canvas.width = width;
    if (this.canvas.height !== height) this.canvas.height = height;
  }

  private didPresent(width: number, height: number): void {
    this.presented++;
    this.onPresented?.(width, height);
  }

  drawNativeFrame(frame: VideoFrame): boolean {
    // The pipeline owns the VideoFrame and closes it after this call.
    if (!this.canvas) return true; // no attached consumer
    if (!this.ctx) return false;
    const { displayWidth: width, displayHeight: height } = frame;
    try {
      this.size(width, height);
      // Canvas uses the VideoFrame's visible rectangle and color space.
      this.ctx.drawImage(frame, 0, 0, width, height);
    } catch {
      return false;
    }
    // A previous OGV/I420 conversion must not overwrite this newer output.
    if (this.worker || this.yuvCanvas) this.reset();
    this.didPresent(width, height);
    return true;
  }

  draw(frame: YuvFrame): void {
    if (!this.canvas || !this.ctx) return;
    if (!this.yuvCanvas && !this.worker) this.startYuv();
    const { displayWidth: width, displayHeight: height } = frame.format;
    if (this.yuvCanvas && this.conversionCanvas) {
      this.yuvCanvas.drawFrame(frame);
      this.size(width, height);
      this.ctx.drawImage(this.conversionCanvas, 0, 0, width, height);
      this.didPresent(width, height);
    } else if (this.worker) {
      if (this.inFlight) {
        // OGV owns and may reuse its plane storage; retain an independent
        // snapshot only for the newest frame waiting for conversion.
        this.pending = {
          format: { ...frame.format },
          y: { ...frame.y, bytes: frame.y.bytes.slice() },
          u: { ...frame.u, bytes: frame.u.bytes.slice() },
          v: { ...frame.v, bytes: frame.v.bytes.slice() },
        };
      } else this.submit(frame);
    }
  }

  private startYuv(): void {
    if (typeof YUVCanvas !== "undefined" && YUVCanvas.WebGLFrameSink.isAvailable()) {
      try {
        this.conversionCanvas = document.createElement("canvas");
        this.yuvCanvas = YUVCanvas.attach(this.conversionCanvas, { webGL: true });
        return;
      } catch (e) {
        console.warn("[DeskForge] YUVCanvas WebGL attach failed; falling back to yuv.js", e);
        this.releaseConversionCanvas(true);
      }
    }
    const worker = new Worker(webAssetUrl("yuv.js"));
    this.worker = worker;
    worker.onmessage = (e: MessageEvent) => {
      if (this.worker !== worker) return;
      const format = this.inFlight;
      this.inFlight = undefined;
      try {
        if (format && e.data) this.drawRgba(e.data as Uint8Array, format);
      } finally {
        const next = this.pending;
        this.pending = undefined;
        if (next) this.submit(next);
      }
    };
    worker.onerror = () => {
      if (this.worker === worker) this.reset();
    };
  }

  private submit(frame: YuvFrame): void {
    if (!this.worker) return;
    this.inFlight = { ...frame.format };
    try {
      this.worker.postMessage(frame);
    } catch (e) {
      this.inFlight = undefined;
      throw e;
    }
  }

  private drawRgba(data: Uint8Array, format: YuvFormat): void {
    if (!this.ctx) return;
    const { width, height, cropLeft, cropTop, cropWidth, cropHeight, displayWidth, displayHeight } = format;
    const size = width * height * 4;
    if (data.length < size) return;
    const pixels = new Uint8ClampedArray(data.buffer as ArrayBuffer, data.byteOffset, size);
    const image = new ImageData(pixels, width, height);
    this.size(displayWidth, displayHeight);
    if (!cropLeft && !cropTop && cropWidth === width && cropHeight === height &&
        displayWidth === width && displayHeight === height) {
      this.ctx.putImageData(image, 0, 0);
    } else {
      const canvas = this.conversionCanvas ??= document.createElement("canvas");
      if (canvas.width !== width) canvas.width = width;
      if (canvas.height !== height) canvas.height = height;
      const ctx = canvas.getContext("2d");
      if (!ctx) return;
      ctx.putImageData(image, 0, 0);
      this.ctx.drawImage(canvas, cropLeft, cropTop, cropWidth, cropHeight, 0, 0, displayWidth, displayHeight);
    }
    this.didPresent(displayWidth, displayHeight);
  }

  private releaseConversionCanvas(webgl = !!this.yuvCanvas): void {
    if (webgl && this.conversionCanvas) {
      const gl = this.conversionCanvas.getContext("webgl") ||
        this.conversionCanvas.getContext("experimental-webgl") as WebGLRenderingContext | null;
      gl?.getExtension("WEBGL_lose_context")?.loseContext();
    }
    this.yuvCanvas = undefined;
    this.conversionCanvas = undefined;
  }

  reset(): void {
    this.worker?.terminate();
    this.worker = undefined;
    this.inFlight = undefined;
    this.pending = undefined;
    this.releaseConversionCanvas();
  }

  takePresentedFrames(): number {
    const count = this.presented;
    this.presented = 0;
    return count;
  }

  detach(): void {
    this.reset();
    this.ctx = null;
    this.canvas = undefined;
    this.presented = 0;
  }
}

export function createFrameSink(): FrameSink {
  return new CanvasFrameSink();
}
