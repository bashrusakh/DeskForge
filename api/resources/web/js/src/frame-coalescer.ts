// Coalesces decoded video frames onto animation frames. At most one item is
// retained; a newer item discards the retained one, and cancelling drops the
// scheduled delivery. Each pushed item therefore ends in exactly one of
// `deliver` (on the animation frame) or `discard` (superseded or cancelled),
// which lets the owner release the frame or answer its producer. `flush`
// delivers a retained item immediately and cancels its scheduled frame.

export interface FrameScheduler {
  request(callback: () => void): number;
  cancel(handle: number): void;
}

export type FrameDiscardReason = 'superseded' | 'cancelled';

export const animationFrameScheduler: FrameScheduler = {
  request: (callback) => requestAnimationFrame(callback),
  cancel: (handle) => cancelAnimationFrame(handle),
};

export class FrameCoalescer<T> {
  private pending: { item: T } | undefined;
  private handle: number | undefined;
  private readonly scheduler: FrameScheduler;
  private readonly deliver: (item: T) => void;
  private readonly discard: (item: T, reason: FrameDiscardReason) => void;

  constructor(
    scheduler: FrameScheduler,
    deliver: (item: T) => void,
    discard: (item: T, reason: FrameDiscardReason) => void,
  ) {
    this.scheduler = scheduler;
    this.deliver = deliver;
    this.discard = discard;
  }

  push(item: T): void {
    const superseded = this.pending;
    this.pending = { item };
    if (superseded) this.discard(superseded.item, 'superseded');
    if (this.handle === undefined) {
      // A synchronous scheduler may run its callback before request() returns.
      let ran = false;
      const handle = this.scheduler.request(() => {
        ran = true;
        this.deliverPending();
      });
      if (!ran) this.handle = handle;
    }
  }

  cancel(): void {
    if (this.handle !== undefined) this.scheduler.cancel(this.handle);
    this.handle = undefined;
    const pending = this.pending;
    this.pending = undefined;
    if (pending) this.discard(pending.item, 'cancelled');
  }

  flush(): void {
    if (this.handle !== undefined) this.scheduler.cancel(this.handle);
    this.deliverPending();
  }

  private deliverPending(): void {
    this.handle = undefined;
    const pending = this.pending;
    this.pending = undefined;
    if (pending) this.deliver(pending.item);
  }
}
