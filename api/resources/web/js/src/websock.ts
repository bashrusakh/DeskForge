import * as message from "./message.js";
import * as rendezvous from "./rendezvous.js";
import { encrypt, decrypt } from "./crypto";
import { PacketInbox } from "./packet-inbox";

type Keys = "message" | "open" | "close" | "error";
type Packet = rendezvous.RendezvousMessage | message.Message;

export default class Websock {
  _websocket: WebSocket;
  _eventHandlers: { [key in Keys]: Function };
  private readonly inbox = new PacketInbox<Packet>(
    bytes => this.parsePacket(bytes), reason => this.failReceive(reason), "WebSocket");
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

  // Outbound queue depth for diagnostics; null when the socket is unavailable.
  bufferedAmount(): number | null {
    try {
      return typeof this._websocket?.bufferedAmount === "number" ? this._websocket.bufferedAmount : null;
    } catch {
      return null;
    }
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
        this.inbox.end(e, false);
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
        this.inbox.end(e, false);
        this._eventHandlers.error(e);
      };
    });
    return this.opening;
  }

  next(timeout = 12000): Promise<Packet> {
    return this.inbox.next(timeout, this._status === "open" ? undefined : { reason: this._status });
  }

  close() {
    this.terminate("");
  }

  private terminate(reason: unknown) {
    if (this.closed) return;
    this.closed = true;
    this._status = reason;
    this.cancelOpen?.(reason);
    this.inbox.end(reason, true);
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
      try {
        let bytes = new Uint8Array(e.data);
        // Decrypt on arrival, before a handshake can change the active key.
        const k = this._secretKey;
        if (k) {
          // Reject oversized ciphertext before allocating plaintext. The inbox
          // separately accounts for the retained decrypted backing buffer.
          if (!this.inbox.canAccept(bytes.byteLength)) {
            throw new Error("WebSocket receive queue overflow");
          }
          k[2] += 1;
          bytes = decrypt(bytes, k[2], k[0]);
        }
        this.inbox.push(bytes);
      } catch (error) {
        this.failReceive(error);
        return;
      }
    }
    this._eventHandlers.message(e.data);
  }
}
