// The relay admits logical messages up to 64 MiB. Keep a separate count
// limit for small messages and charge retained backing buffers to the budget.
export const MAX_QUEUED_BYTES = 64 * 1024 * 1024;
const MAX_QUEUED_PACKETS = 1024;

export class PacketInbox<T> {
  private readonly queue: Array<Uint8Array | undefined> = new Array(MAX_QUEUED_PACKETS);
  private head = 0;
  private count = 0;
  private bytes = 0;
  private pending?: { resolve: (value: T) => void; reject: (reason: unknown) => void };

  constructor(private readonly decode: (bytes: Uint8Array) => T,
              private readonly onFault: (reason: unknown) => void,
              private readonly label: string) {}

  canAccept(size: number): boolean {
    return !!this.pending || (this.count < MAX_QUEUED_PACKETS && size <= MAX_QUEUED_BYTES - this.bytes);
  }

  push(bytes: Uint8Array) {
    if (!this.canAccept(bytes.buffer.byteLength)) throw new Error(this.label + " receive queue overflow");
    if (this.pending) {
      this.pending.resolve(this.decode(bytes));
    } else {
      this.queue[(this.head + this.count) % MAX_QUEUED_PACKETS] = bytes;
      this.count++;
      this.bytes += bytes.buffer.byteLength;
    }
  }

  next(timeout: number, unavailable?: { reason: unknown }): Promise<T> {
    if (this.count) {
      const bytes = this.queue[this.head]!;
      this.queue[this.head] = undefined;
      this.head = (this.head + 1) % MAX_QUEUED_PACKETS;
      this.count--;
      this.bytes -= bytes.buffer.byteLength;
      try {
        return Promise.resolve(this.decode(bytes));
      } catch (error) {
        this.onFault(error);
        return Promise.reject(error);
      }
    }
    if (unavailable) return Promise.reject(unavailable.reason);
    if (this.pending) return Promise.reject(new Error("Concurrent " + this.label + " read"));
    return new Promise((resolve, reject) => {
      const finish = () => {
        clearTimeout(timer);
        this.pending = undefined;
      };
      const timer = setTimeout(() => this.pending?.reject("Timeout"), timeout);
      this.pending = {
        resolve: value => { finish(); resolve(value); },
        reject: reason => { finish(); reject(reason); },
      };
    });
  }

  end(reason: unknown, discard: boolean) {
    this.pending?.reject(reason);
    if (discard) {
      this.queue.fill(undefined);
      this.head = 0;
      this.count = 0;
      this.bytes = 0;
    }
  }
}
