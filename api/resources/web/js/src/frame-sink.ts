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

export const CANVAS_SURFACES = ["2d", "webgl"] as const;
export type CanvasSurface = (typeof CANVAS_SURFACES)[number];
export function isCanvasSurface(value: unknown): value is CanvasSurface {
  return typeof value === "string" && (CANVAS_SURFACES as readonly string[]).includes(value);
}
export type NativeFrame = VideoFrame | ImageBitmap;
export type Presentation = { generation: number; width: number; height: number; surface: CanvasSurface };

// Latest-interval presentation metrics pulled by the quality monitor at the
// same TestDelay sample boundary as presented frames.
export interface PresentationMetrics {
  drawAvgMs: number | null;
  drawMaxMs: number | null;
  presentationSurface: CanvasSurface | null;
  canvasWidth: number | null;
  canvasHeight: number | null;
}

export interface FrameSink {
  attach(canvas: HTMLCanvasElement, legacyCanvas?: HTMLCanvasElement): void;
  draw(frame: YuvFrame): void;
  drawNativeFrame?(frame: NativeFrame): boolean;
  reset?(): void;
  takePresentedFrames?(): number;
  takePresentationMetrics?(): PresentationMetrics | null;
  detach(): void;
}

function defaultNow(): number {
  return typeof performance !== "undefined" && typeof performance.now === "function"
    ? performance.now()
    : Date.now();
}

function roundMs(value: number): number {
  return Math.round(value * 1000) / 1000;
}

// Canvas context types cannot be changed after creation. Give the native/2D
// and legacy WebGL renderers their own surfaces; the UI exposes only the
// surface that actually received the latest draw. No inter-canvas blit for
// either normal path.
export class CanvasFrameSink implements FrameSink {
  private canvas?: HTMLCanvasElement;
  private ctx: CanvasRenderingContext2D | null = null;
  private legacyCanvas?: HTMLCanvasElement;
  private gl?: WebGLRenderingContext;
  private yuvCanvas: any;
  private webglAttempted = false;
  private conversionCanvas?: HTMLCanvasElement;
  private worker?: Worker;
  private inFlight?: YuvFormat;
  private generation = 0;
  private pending?: YuvFrame;
  private presented = 0;
  private drawCount = 0;
  private drawTotalMs = 0;
  private drawMaxMs = 0;
  private latestPresentation: { surface: CanvasSurface; width: number | null; height: number | null } | null = null;

  private readonly onPresented?: (presentation: Presentation) => void;
  private readonly now: () => number;

  constructor(onPresented?: (presentation: Presentation) => void, now: () => number = defaultNow) {
    this.onPresented = onPresented;
    this.now = now;
  }

  attach(canvas: HTMLCanvasElement, legacyCanvas?: HTMLCanvasElement): void {
    this.detach();
    this.canvas = canvas;
    this.legacyCanvas = legacyCanvas;
    this.ctx = canvas.getContext("2d", { alpha: false });
  }

  setGeneration(generation: number): void {
    if (generation === this.generation) return;
    this.reset();
    this.generation = generation;
  }

  private size(width: number, height: number): void {
    if (!this.canvas) return;
    if (this.canvas.width !== width) this.canvas.width = width;
    if (this.canvas.height !== height) this.canvas.height = height;
  }

  private recordDraw(durationMs: number, surface: CanvasSurface): void {
    const duration = Number.isFinite(durationMs) ? Math.max(0, durationMs) : 0;
    this.drawCount++;
    this.drawTotalMs += duration;
    if (duration > this.drawMaxMs) this.drawMaxMs = duration;
    const target = surface === "webgl" ? this.legacyCanvas : this.canvas;
    const width = target?.width;
    const height = target?.height;
    this.latestPresentation = {
      surface,
      width: typeof width === "number" && Number.isFinite(width) && width >= 0 ? width : null,
      height: typeof height === "number" && Number.isFinite(height) && height >= 0 ? height : null,
    };
  }

  private timedDraw(draw: () => void): number {
    const start = this.now();
    draw();
    return Math.max(0, this.now() - start);
  }

  private didPresent(width: number, height: number, surface: CanvasSurface, durationMs: number): void {
    this.presented++;
    this.recordDraw(durationMs, surface);
    this.onPresented?.({ generation: this.generation, width, height, surface });
  }

  drawNativeFrame(frame: NativeFrame): boolean {
    // The pipeline owns the transferred frame/bitmap and closes it after this call.
    if (!this.canvas) return true; // no attached consumer
    const ctx = this.ctx;
    if (!ctx) return false;
    const width = "displayWidth" in frame ? frame.displayWidth : frame.width;
    const height = "displayHeight" in frame ? frame.displayHeight : frame.height;
    let duration: number;
    try {
      this.size(width, height);
      // Canvas uses the VideoFrame's visible rectangle and color space.
      duration = this.timedDraw(() => ctx.drawImage(frame, 0, 0, width, height));
    } catch {
      return false;
    }
    // A previous OGV/I420 conversion must not overwrite this newer output.
    if (this.worker) this.stopYuvWorker();
    this.didPresent(width, height, "2d", duration);
    return true;
  }

  draw(frame: YuvFrame): void {
    if (!this.canvas) return;
    if (!this.webglAttempted) this.startWebGL();
    const { displayWidth: width, displayHeight: height } = frame.format;
    if (this.yuvCanvas) {
      try {
        if (this.gl?.isContextLost()) throw new Error("WebGL context lost");
        const duration = this.timedDraw(() => this.yuvCanvas.drawFrame(frame));
        this.didPresent(width, height, "webgl", duration);
        return;
      } catch (e) {
        console.warn("[DeskForge] YUVCanvas WebGL draw failed; falling back to yuv.js", e);
        this.releaseWebGL();
      }
    }
    if (!this.ctx) return;
    if (!this.worker) this.startYuvWorker();
    if (this.worker) {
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

  private startWebGL(): void {
    this.webglAttempted = true;
    if (!this.legacyCanvas || typeof YUVCanvas === "undefined") return;
    try {
      // Keep the library's availability check (including its stripe-texture
      // compatibility detection) and its original context attributes.
      if (!YUVCanvas.WebGLFrameSink.isAvailable()) return;
      this.gl = YUVCanvas.WebGLFrameSink.contextForCanvas(this.legacyCanvas) ?? undefined;
      if (this.gl) this.yuvCanvas = YUVCanvas.attach(this.legacyCanvas, { webGL: true });
    } catch (e) {
      console.warn("[DeskForge] YUVCanvas WebGL attach failed; falling back to yuv.js", e);
      this.releaseWebGL();
    }
  }

  private startYuvWorker(): void {
    const url = webAssetUrl("yuv.js");
    url.searchParams.set("presentation", "3");
    const worker = new Worker(url);
    this.worker = worker;
    worker.onmessage = (e: MessageEvent) => {
      const data = e.data;
      const bitmap = data?.bitmap as ImageBitmap | null | undefined;
      if (this.worker !== worker) {
        bitmap?.close();
        return;
      }
      const format = this.inFlight;
      this.inFlight = undefined;
      try {
        if (format && data?.generation === this.generation) {
          if (bitmap) this.drawBitmap(bitmap, format);
          else if (data.pixels) this.drawRgba(data.pixels as Uint8Array, format);
        }
      } finally {
        try {
          bitmap?.close();
        } finally {
          const next = this.pending;
          this.pending = undefined;
          if (next) this.submit(next);
        }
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
      this.worker.postMessage({ ...frame, presentationGeneration: this.generation, presentationVersion: 3 });
    } catch (e) {
      this.inFlight = undefined;
      throw e;
    }
  }

  // The caller owns and closes the worker's ImageBitmap after this call.
  private drawBitmap(bitmap: ImageBitmap, format: YuvFormat): void {
    const ctx = this.ctx;
    if (!ctx) return;
    const { width, height, cropLeft, cropTop, cropWidth, cropHeight, displayWidth, displayHeight } = format;
    if (bitmap.width !== width || bitmap.height !== height) return;
    this.size(displayWidth, displayHeight);
    let duration: number;
    if (!cropLeft && !cropTop && cropWidth === width && cropHeight === height &&
        displayWidth === width && displayHeight === height) {
      duration = this.timedDraw(() => ctx.drawImage(bitmap, 0, 0, displayWidth, displayHeight));
    } else {
      duration = this.timedDraw(() => ctx.drawImage(
        bitmap, cropLeft, cropTop, cropWidth, cropHeight, 0, 0, displayWidth, displayHeight));
    }
    this.didPresent(displayWidth, displayHeight, "2d", duration);
  }

  private drawRgba(data: Uint8Array, format: YuvFormat): void {
    const ctx = this.ctx;
    if (!ctx) return;
    const { width, height, cropLeft, cropTop, cropWidth, cropHeight, displayWidth, displayHeight } = format;
    const size = width * height * 4;
    if (data.length !== size) return;
    const pixels = new Uint8ClampedArray(data.buffer as ArrayBuffer, data.byteOffset, size);
    const image = new ImageData(pixels, width, height);
    this.size(displayWidth, displayHeight);
    let duration: number;
    if (!cropLeft && !cropTop && cropWidth === width && cropHeight === height &&
        displayWidth === width && displayHeight === height) {
      duration = this.timedDraw(() => ctx.putImageData(image, 0, 0));
    } else {
      const canvas = this.conversionCanvas ??= document.createElement("canvas");
      if (canvas.width !== width) canvas.width = width;
      if (canvas.height !== height) canvas.height = height;
      const conversion = canvas.getContext("2d");
      if (!conversion) return;
      conversion.putImageData(image, 0, 0);
      duration = this.timedDraw(() => ctx.drawImage(
        canvas, cropLeft, cropTop, cropWidth, cropHeight, 0, 0, displayWidth, displayHeight));
    }
    this.didPresent(displayWidth, displayHeight, "2d", duration);
  }

  private releaseWebGL(): void {
    this.gl?.getExtension("WEBGL_lose_context")?.loseContext();
    this.gl = undefined;
    this.yuvCanvas = undefined;
  }

  private clearPresentationMetrics(): void {
    this.drawCount = 0;
    this.drawTotalMs = 0;
    this.drawMaxMs = 0;
    this.latestPresentation = null;
  }

  private stopYuvWorker(): void {
    this.worker?.terminate();
    this.worker = undefined;
    this.inFlight = undefined;
    this.pending = undefined;
    this.conversionCanvas = undefined;
  }

  reset(): void {
    this.stopYuvWorker();
    this.clearPresentationMetrics();
  }

  takePresentedFrames(): number {
    const count = this.presented;
    this.presented = 0;
    return count;
  }

  takePresentationMetrics(): PresentationMetrics {
    const count = this.drawCount;
    const metrics: PresentationMetrics = {
      drawAvgMs: count > 0 ? roundMs(this.drawTotalMs / count) : null,
      drawMaxMs: count > 0 ? roundMs(this.drawMaxMs) : null,
      presentationSurface: this.latestPresentation?.surface ?? null,
      canvasWidth: this.latestPresentation?.width ?? null,
      canvasHeight: this.latestPresentation?.height ?? null,
    };
    this.clearPresentationMetrics();
    return metrics;
  }

  detach(): void {
    this.reset();
    this.releaseWebGL();
    this.webglAttempted = false;
    this.legacyCanvas = undefined;
    this.ctx = null;
    this.canvas = undefined;
    this.presented = 0;
  }
}

export function createFrameSink(): FrameSink {
  return new CanvasFrameSink();
}
