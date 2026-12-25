// RustDesk 1.5.5 / hbb_common 4aa4ed26: one header byte per SCTP message.
const FRAG_END = 0;
const FRAG_MORE = 1;
const MAX_FRAGMENT_PAYLOAD = 60_000;
const MAX_WIRE_MESSAGE = 0x3fff_ffff;
const HIGH_WATER = 256 * 1024;
const LOW_WATER = HIGH_WATER / 2;
const MAX_PENDING_MESSAGES = 256;
const SEND_TIMEOUT_MS = 12_000;

type Pending = {
  bytes: Uint8Array;
  offset: number;
  resolve: () => void;
  reject: (error: Error) => void;
};

export class WebRtcRemoteClose extends Error {}

export class WebRtcStream {
  private readonly peer: RTCPeerConnection;
  private readonly channel: RTCDataChannel;
  private readonly maxMessageBytes: number;
  private readonly onMessage: (bytes: Uint8Array) => void;
  private readonly onFailure: (error: Error) => void;
  private pending: Pending[] = [];
  private pendingBytes = 0;
  private fragments: Uint8Array[] = [];
  private received = 0;
  private closed = false;
  private stallTimer?: ReturnType<typeof setTimeout>;

  constructor(peer: RTCPeerConnection, channel: RTCDataChannel, maxMessageBytes: number,
              onMessage: (bytes: Uint8Array) => void, onFailure: (error: Error) => void) {
    if (!Number.isSafeInteger(maxMessageBytes) || maxMessageBytes < 1 || maxMessageBytes > MAX_WIRE_MESSAGE) {
      throw new RangeError("Invalid WebRTC message limit");
    }
    this.peer = peer;
    this.channel = channel;
    this.maxMessageBytes = maxMessageBytes;
    this.onMessage = onMessage;
    this.onFailure = onFailure;
    channel.binaryType = "arraybuffer";
    channel.bufferedAmountLowThreshold = LOW_WATER;
    channel.addEventListener("message", this.receive);
    channel.addEventListener("bufferedamountlow", this.pump);
    channel.addEventListener("close", this.ended);
    channel.addEventListener("error", this.errored);
  }

  // The caller must not mutate bytes until this write settles. Resolution means
  // queued in SCTP, not acknowledged by the remote peer.
  send(bytes: Uint8Array): Promise<void> {
    if (this.closed || this.channel.readyState !== "open") return Promise.reject(new Error("WebRTC channel is not open"));
    if (bytes.byteLength > this.maxMessageBytes) return Promise.reject(new RangeError("WebRTC message too large"));
    if (this.pending.length >= MAX_PENDING_MESSAGES || this.pendingBytes + bytes.byteLength > this.maxMessageBytes) {
      return Promise.reject(new Error("WebRTC send queue full"));
    }
    return new Promise((resolve, reject) => {
      this.pendingBytes += bytes.byteLength;
      this.pending.push({ bytes, offset: 0, resolve, reject });
      this.pump();
    });
  }

  // Queued SCTP bytes for diagnostics; null when the channel is gone.
  bufferedAmount(): number | null {
    try {
      return typeof this.channel?.bufferedAmount === "number" ? this.channel.bufferedAmount : null;
    } catch {
      return null;
    }
  }

  private pump = () => {
    if (this.closed || !this.pending.length) return;
    try {
      if (this.channel.readyState !== "open") throw new Error("WebRTC channel is not open");
      const limit = this.peer.sctp?.maxMessageSize;
      if (limit === undefined || !(limit >= 2)) throw new Error("Invalid SCTP message size");
      const payloadLimit = Math.min(MAX_FRAGMENT_PAYLOAD, Math.floor(limit) - 1);
      while (this.pending.length) {
        const item = this.pending[0];
        const size = Math.min(payloadLimit, item.bytes.byteLength - item.offset);
        if (this.channel.bufferedAmount + size + 1 > HIGH_WATER) {
          this.stallTimer ??= setTimeout(() => this.fail(new Error("WebRTC send timeout")), SEND_TIMEOUT_MS);
          return;
        }
        const end = item.offset + size;
        const last = end === item.bytes.byteLength;
        const fragment = new Uint8Array(size + 1);
        fragment[0] = last ? FRAG_END : FRAG_MORE;
        fragment.set(item.bytes.subarray(item.offset, end), 1);
        this.channel.send(fragment);
        this.clearStall();
        if (last) {
          this.pending.shift();
          this.pendingBytes -= item.bytes.byteLength;
          item.resolve();
        } else {
          item.offset = end;
        }
      }
    } catch (error) {
      // A failure after MORE leaves the peer with an unterminated message.
      this.fail(error instanceof Error ? error : new Error(String(error)));
    }
  };

  private receive = (event: MessageEvent) => {
    if (this.closed) return;
    try {
      if (!(event.data instanceof ArrayBuffer)) throw new Error("Non-binary WebRTC fragment");
      const fragment = new Uint8Array(event.data);
      const header = fragment[0];
      if (fragment.length < 1 || fragment.length > MAX_FRAGMENT_PAYLOAD + 1 ||
          (header !== FRAG_END && header !== FRAG_MORE) || (header === FRAG_MORE && fragment.length === 1)) {
        throw new Error("Invalid WebRTC fragment");
      }
      const payload = fragment.subarray(1);
      const length = this.received + payload.length;
      if (length > this.maxMessageBytes) throw new RangeError("WebRTC message too large");
      if (header === FRAG_END && this.received === 0) {
        this.onMessage(payload);
        return;
      }
      this.fragments.push(payload);
      this.received = length;
      if (header === FRAG_END) {
        const message = new Uint8Array(length);
        let offset = 0;
        for (const part of this.fragments) {
          message.set(part, offset);
          offset += part.length;
        }
        this.resetReceive();
        this.onMessage(message);
      }
    } catch (error) {
      this.fail(error instanceof Error ? error : new Error(String(error)));
    }
  };

  private resetReceive() {
    this.fragments = [];
    this.received = 0;
  }

  private clearStall() {
    clearTimeout(this.stallTimer);
    this.stallTimer = undefined;
  }

  private ended = () => this.fail(this.received
    ? new Error("WebRTC channel closed during fragmented message")
    : new WebRtcRemoteClose("WebRTC channel closed"));

  private errored = () => this.fail(new Error("WebRTC channel error"));

  private fail(error: Error) {
    if (this.closed) return;
    this.terminate(error, true);
  }

  close() {
    if (!this.closed) this.terminate(new Error("WebRTC stream closed"));
  }

  private terminate(error: Error, notify = false) {
    this.closed = true;
    this.clearStall();
    this.channel.removeEventListener("message", this.receive);
    this.channel.removeEventListener("bufferedamountlow", this.pump);
    this.channel.removeEventListener("close", this.ended);
    this.channel.removeEventListener("error", this.errored);
    for (const item of this.pending) item.reject(error);
    this.pending = [];
    this.pendingBytes = 0;
    this.resetReceive();
    try {
      if (notify) this.onFailure(error);
    } finally {
      this.peer.close();
    }
  }
}
