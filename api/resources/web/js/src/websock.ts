import * as message from "./message.js";
import * as rendezvous from "./rendezvous.js";
import { encrypt, decrypt } from "./crypto";

type Keys = "message" | "open" | "close" | "error";
type Packet = rendezvous.RendezvousMessage | message.Message;

export default class Websock {
  _websocket: WebSocket;
  _eventHandlers: { [key in Keys]: Function };
  _buf: Packet[];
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
    this._buf = [];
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
    if (this._buf.length) return Promise.resolve(this._buf.shift()!);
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
    if (this.closed) return;
    this.closed = true;
    this._status = "";
    this.cancelOpen?.(this._status);
    this.pendingRead?.reject(this._status);
    this._buf.length = 0;
    this._websocket.onmessage = null;
    if (
      this._websocket.readyState === WebSocket.OPEN ||
      this._websocket.readyState === WebSocket.CONNECTING
    ) {
      this._websocket.close();
    }
  }

  _recv_message(e: any) {
    if (this.closed || this._status !== "open") return;
    if (e.data instanceof window.ArrayBuffer) {
      let bytes = new Uint8Array(e.data);
      const k = this._secretKey;
      if (k) {
        k[2] += 1;
        bytes = decrypt(bytes, k[2], k[0]);
      }
      const packet = this._isRendezvous
        ? this.parseRendezvous(bytes)
        : this.parseMessage(bytes);
      if (this.pendingRead) {
        this.pendingRead.resolve(packet);
      } else {
        this._buf.push(packet);
      }
    }
    this._eventHandlers.message(e.data);
  }
}
