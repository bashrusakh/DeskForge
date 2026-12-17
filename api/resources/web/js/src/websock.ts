import * as message from "./message.js";
import * as rendezvous from "./rendezvous.js";
import { encrypt, decrypt } from "./crypto";

type Keys = "message" | "open" | "close" | "error";
type Packet = rendezvous.RendezvousMessage | message.Message;

// Keep one server-sized message (the relay's 64 MiB limit) admissible,
// and cap tiny/empty messages independently of their byte size.
const MAX_QUEUED_BYTES = 64 * 1024 * 1024;
const MAX_QUEUED_PACKETS = 1024;

export default class Websock {
  _websocket: WebSocket;
  _eventHandlers: { [key in Keys]: Function };
  private readonly queue: Array<Uint8Array | undefined> = new Array(MAX_QUEUED_PACKETS);
  private queueHead = 0;
  private queueCount = 0;
  private queuedBytes = 0;
  private pendingRead?: { resolve: (value: Packet) => void; reject: (reason: any) => void };
  private cancelOpen?: (reason: any) => void;
  private opening?: Promise<Websock>;
  private closed = false;
  _status: any;
  _latency: number;
  _secretKey: [Uint8Array, number, number] | undefined;
  _uri: string;
  _isRendezvous: boolean;

  constructor(uri: string, isRendezvous: boolean = true) {
    this._eventHandlers = {
      message: (_: any) => {},
      open: () => {},
      close: () => {},
      error: () => {},
    };
    this._uri = uri;
    this._status = "";
    this._websocket = new WebSocket(uri);
    this._websocket.onmessage = this._recv_message.bind(this);
    this._websocket.binaryType = "arraybuffer";
    this._latency = new Date().getTime();
    this._isRendezvous = isRendezvous;
  }

  latency(): number {
    return this._latency;
  }

  setSecretKey(key: Uint8Array) {
    this._secretKey = [key, 0, 0];
  }

  sendMessage(json: message.DeepPartial<message.Message>) {
    let data: Uint8Array = message.Message.encode(
      message.Message.fromPartial(json)
    ).finish();
    let k = this._secretKey;
    if (k) {
      k[1] += 1;
      data = encrypt(data, k[1], k[0]);
    }
    this._websocket.send(data);
  }

  sendRendezvous(data: rendezvous.DeepPartial<rendezvous.RendezvousMessage>) {
    this._websocket.send(
      rendezvous.RendezvousMessage.encode(
        rendezvous.RendezvousMessage.fromPartial(data)
      ).finish()
    );
  }

  parseMessage(data: Uint8Array) {
    return message.Message.decode(data);
  }

  parseRendezvous(data: Uint8Array) {
    return rendezvous.RendezvousMessage.decode(data);
  }

  // Event Handlers
  off(evt: Keys) {
    this._eventHandlers[evt] = () => {};
  }

  on(evt: Keys, handler: Function) {
    this._eventHandlers[evt] = handler;
  }

  open(timeout: number = 12000): Promise<Websock> {
    if (this.closed) return Promise.reject(this._status);
    if (this.opening) {
      // A Websock owns exactly one native socket. A fulfilled open promise
      // must not advertise a socket that has since terminated.
      return this.cancelOpen || this._status === "open"
        ? this.opening : Promise.reject(this._status);
    }
    this.opening = new Promise((resolve, reject) => {
      const finish = () => {
        clearTimeout(timer);
        this.cancelOpen = undefined;
      };
      this.cancelOpen = (reason) => {
        finish();
        reject(reason);
      };
      const timer = setTimeout(() => {
        this.cancelOpen?.("Timeout");
        this.close();
      }, timeout);
      this._websocket.onopen = () => {
        if (this.closed || !this.cancelOpen) return;
        this._latency = new Date().getTime() - this._latency;
        this._status = "open";
        finish();
        resolve(this);
        this._eventHandlers.open();
      };
      this._websocket.onclose = (e) => {
        if (this.closed) return;
        this._status = e;
        this._websocket.onmessage = null;
        this.cancelOpen?.("Reset by the peer");
        this.pendingRead?.reject(e);
        this._eventHandlers.close(e);
      };
      this._websocket.onerror = (e) => {
        if (this.closed) return;
        this._status = e;
        this._websocket.onmessage = null;
        if (this.cancelOpen) {
          this.cancelOpen("Failed to connect to " + (this._isRendezvous ? "rendezvous" : "relay") + " server");
          this.close();
          return;
        }
        this.pendingRead?.reject(e);
        this._eventHandlers.error(e);
      };
    });
    return this.opening;
  }

  next(timeout = 12000): Promise<Packet> {
    // The RustDesk session has one sequential reader. Deliver queued packets
    // first (including packets received just before a remote close).
    if (this.queueCount) {
      const bytes = this.queue[this.queueHead]!;
      this.queue[this.queueHead] = undefined;
      this.queueHead = (this.queueHead + 1) % MAX_QUEUED_PACKETS;
      this.queueCount--;
      this.queuedBytes -= bytes.byteLength;
      try {
        return Promise.resolve(this.parsePacket(bytes));
      } catch (error) {
        this.failReceive(error);
        return Promise.reject(error);
      }
    }
    if (this._status !== "open") return Promise.reject(this._status);
    if (this.pendingRead) return Promise.reject(new Error("Concurrent WebSocket read"));

    return new Promise((resolve, reject) => {
      const finish = () => {
        clearTimeout(timer);
        this.pendingRead = undefined;
      };
      const timer = setTimeout(() => this.pendingRead?.reject("Timeout"), timeout);
      this.pendingRead = {
        resolve: (value) => { finish(); resolve(value); },
        reject: (reason) => { finish(); reject(reason); },
      };
    });
  }

  close() {
    this.terminate("");
  }

  private terminate(reason: unknown) {
    if (this.closed) return;
    this.closed = true;
    this._status = reason;
    this.cancelOpen?.(reason);
    this.pendingRead?.reject(reason);
    this.queue.fill(undefined);
    this.queueHead = 0;
    this.queueCount = 0;
    this.queuedBytes = 0;
    this._websocket.onmessage = null;
    if (
      this._websocket.readyState === WebSocket.OPEN ||
      this._websocket.readyState === WebSocket.CONNECTING
    ) {
      this._websocket.close();
    }
  }

  private parsePacket(bytes: Uint8Array): Packet {
    return this._isRendezvous ? this.parseRendezvous(bytes) : this.parseMessage(bytes);
  }

  private failReceive(reason: unknown) {
    this.terminate(reason);
    this._eventHandlers.error(reason);
  }

  _recv_message(e: any) {
    if (this.closed || this._status !== "open") return;
    if (e.data instanceof window.ArrayBuffer) {
      // Check the (possibly encrypted) wire size before allocating plaintext.
      if (!this.pendingRead && (this.queueCount === MAX_QUEUED_PACKETS ||
          e.data.byteLength > MAX_QUEUED_BYTES - this.queuedBytes)) {
        this.failReceive(new Error("WebSocket receive queue overflow"));
        return;
      }
      try {
        let bytes = new Uint8Array(e.data);
        // Decrypt on arrival, before a handshake can change the active key.
        const k = this._secretKey;
        if (k) {
          k[2] += 1;
          bytes = decrypt(bytes, k[2], k[0]);
        }
        if (this.pendingRead) {
          this.pendingRead.resolve(this.parsePacket(bytes));
        } else {
          // Retain payloads, not expanded protobuf object graphs.
          const tail = (this.queueHead + this.queueCount) % MAX_QUEUED_PACKETS;
          this.queue[tail] = bytes;
          this.queueCount++;
          this.queuedBytes += bytes.byteLength;
        }
      } catch (error) {
        this.failReceive(error);
        return;
      }
    }
    this._eventHandlers.message(e.data);
  }
}
