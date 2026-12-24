// Typed session contract between the core Connection and a presentation
// layer. The Vue shell implements the same interface with reactive state
// instead of window callbacks.
import type * as message from "./message";
import type { NativeFrame, PresentationMetrics, YuvFrame } from "./frame-sink";
import type { DecodePath } from "./decode-path";
import type { QualityStatus } from "./quality-monitor";
import type { TransportRoute } from "./transport-route";
export type { QualityStatus } from "./quality-monitor";

export type { DecodePath } from "./decode-path";
export type { IceCandidateType, TransportRoute } from "./transport-route";

export interface ConnectionReadyPayload {
  secure: boolean;
  direct: boolean;
  // The actual selected route when the transport proved one (ICE pair or the
  // WSS relay leg). Omitted when only the transport kind is known.
  route?: TransportRoute;
}

export type PermissionPayload = Partial<Record<"keyboard" | "clipboard" | "audio", boolean>>;

export interface CursorIdPayload {
  id: string;
}

// Typed event channel. Payloads are what the presentation layer consumes:
// clipboard/chat are plain strings, everything else keeps the regenerated
// message.ts shape.
export type SessionEvent =
  | { name: "connection_ready"; payload: ConnectionReadyPayload }
  | { name: "peer_info"; payload: message.PeerInfo }
  | { name: "supported_encoding"; payload: message.SupportedEncoding }
  | { name: "displays_changed"; payload: message.DisplayInfo[] }
  | { name: "switch_display"; payload: message.SwitchDisplay }
  | { name: "permission"; payload: PermissionPayload }
  | { name: "cursor_data"; payload: message.CursorData }
  | { name: "cursor_id"; payload: CursorIdPayload }
  | { name: "cursor_position"; payload: message.CursorPosition }
  | { name: "clipboard"; payload: string }
  | { name: "chat_client_mode"; payload: string }
  | { name: "available_codecs"; payload: string[] }
  | { name: "quality_status"; payload: QualityStatus };

export interface SessionSink {
  msgbox(type: string, title: string, text: string): void;
  emit(event: SessionEvent): void;
  // Separate channel from the event union: frame data is hot and carries
  // transferable buffers.
  drawFrame(frame: YuvFrame): void;
  drawNativeFrame?(frame: NativeFrame): boolean;
  resetFrames?(): void;
  takePresentedFrames?(): number;
  takePresentationMetrics?(): PresentationMetrics | null;
  copyToClipboard(text: string, isCurrent: () => boolean): void | boolean | Promise<void | boolean>;
  initAudio(channels: number, sampleRate: number): void;
  playAudio(packet: Uint8Array): void;
  // Display-only decode-path notification; sinks that do not show it omit it.
  onDecodePath?(path: DecodePath): void;
}
