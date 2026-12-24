import { Message, type DeepPartial } from "./message";
import { PacketInbox, MAX_QUEUED_BYTES } from "./packet-inbox";
import { WebRtcStream, WebRtcRemoteClose } from "./webrtc-stream";
import { createWebRtcKeyReply } from "./webrtc-handshake";
import { extractTransportStats, type TransportStats } from "./transport-stats";

const HANDSHAKE_TIMEOUT_MS = 12_000;

export class WebRtcSession {
  private readonly inbox = new PacketInbox<Uint8Array>(
    bytes => bytes, reason => this.fail(reason), "WebRTC");
  private readonly stream: WebRtcStream;
  private state: "new" | "authenticating" | "ready" | "draining" | "closed" = "new";
  private failure?: Error;
  private cancelHandshake?: (reason: Error) => void;

  // Attach before applying the answer: the peer may send SignedId as soon
  // as the channel opens. The stream owns the peer until the session closes.
  constructor(private readonly peer: RTCPeerConnection, channel: RTCDataChannel) {
    this.stream = new WebRtcStream(peer, channel, MAX_QUEUED_BYTES,
      bytes => this.inbox.push(bytes), reason => this.streamEnded(reason));
    peer.addEventListener("connectionstatechange", this.connectionChanged);
  }

  async authenticate(peerId: string, serverKey: string | Uint8Array, signedPeerKey: Uint8Array, isCurrent: () => boolean) {
    if (this.state !== "new") throw this.failure ?? new Error("WebRTC handshake already started");
    this.state = "authenticating";
    let timer: ReturnType<typeof setTimeout> | undefined;
    try {
      const cancellation = new Promise<never>((_, reject) => {
        this.cancelHandshake = reject;
        timer = setTimeout(() => this.fail(new Error("WebRTC handshake timeout")), HANDSHAKE_TIMEOUT_MS);
      });
      const exchange = async () => {
        const first = await this.inbox.next(HANDSHAKE_TIMEOUT_MS);
        this.checkActive(isCurrent);
        const reply = await createWebRtcKeyReply(this.peer, peerId, serverKey, signedPeerKey, first);
        this.checkActive(isCurrent);
        await this.stream.send(reply);
        this.checkActive(isCurrent);
      };
      await Promise.race([exchange(), cancellation]);
      this.checkActive(isCurrent);
      this.state = "ready";
    } catch (reason) {
      this.fail(reason);
      throw this.failure;
    } finally {
      clearTimeout(timer);
      this.cancelHandshake = undefined;
    }
  }

  async next(timeout = 12000): Promise<Message> {
    if (this.state !== "ready" && this.state !== "draining") {
      throw this.failure ?? new Error("WebRTC session is not authenticated");
    }
    const bytes = await this.inbox.next(timeout, this.failure ? { reason: this.failure } : undefined);
    // A local cancellation or fatal fault must discard even a resolved read.
    if (this.isClosed()) throw this.failure;
    try {
      return Message.decode(bytes);
    } catch (error) {
      this.fail(error);
      throw this.failure;
    }
  }

  sendMessage(value: DeepPartial<Message>) {
    // UI actions cannot transmit before authentication or after retirement.
    if (this.state !== "ready") return;
    try {
      void this.stream.send(Message.encode(Message.fromPartial(value)).finish())
        .catch(reason => { if (this.state === "ready") this.fail(reason); });
    } catch (reason) {
      this.fail(reason);
    }
  }

  bufferedAmount(): number | null {
    return this.stream.bufferedAmount();
  }

  async getTransportStats(): Promise<TransportStats | null> {
    if (this.statsUnavailable()) return null;
    try {
      if (typeof this.peer.getStats !== "function") return null;
      const report = await this.peer.getStats();
      if (this.statsUnavailable()) return null;
      return extractTransportStats(report);
    } catch {
      return null;
    }
  }

  private statsUnavailable(): boolean {
    return this.state === "closed" || this.peer.connectionState === "closed";
  }

  private isClosed(): boolean {
    return this.state === "closed";
  }

  private checkActive(isCurrent?: () => boolean) {
    if (this.failure) throw this.failure;
    if (isCurrent && !isCurrent()) throw new Error("WebRTC attempt retired");
  }

  private streamEnded(reason: Error) {
    if (reason instanceof WebRtcRemoteClose && this.state === "ready") {
      this.state = "draining";
      this.failure = reason;
      this.peer.removeEventListener("connectionstatechange", this.connectionChanged);
      this.inbox.end(reason, false);
    } else {
      this.fail(reason);
    }
  }

  private connectionChanged = () => {
    if (this.peer.connectionState === "failed" || this.peer.connectionState === "closed") {
      this.fail(new Error("WebRTC connection closed"));
    }
  };

  close() {
    this.fail(new Error("WebRTC session closed"));
  }

  private fail(reason: unknown) {
    if (this.state === "closed") return;
    this.state = "closed";
    this.failure = reason instanceof Error ? reason : new Error(String(reason));
    this.peer.removeEventListener("connectionstatechange", this.connectionChanged);
    this.cancelHandshake?.(this.failure);
    this.inbox.end(this.failure, true);
    this.stream.close();
  }
}
