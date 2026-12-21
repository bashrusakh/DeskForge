// Bounded retry budget for re-establishing an application session whose
// transport failed. The budget is consumed by scheduling, not by a retry
// succeeding: a cancelled timer ends the cycle anyway, and a delivered session
// resets the budget.

export const MAX_RECONNECT_ATTEMPTS = 3;
export const RECONNECT_BASE_DELAY_MS = 1_000;

// Exponential backoff for the 1-based retry number: 1 s, 2 s, 4 s.
export function reconnectDelay(attempt: number): number {
  return RECONNECT_BASE_DELAY_MS * 2 ** Math.max(0, attempt - 1);
}

export type ReconnectTimer = ReturnType<typeof setTimeout>;

export class ReconnectBudget {
  private used = 0;
  private terminal = false;
  private timer: ReconnectTimer | undefined;

  constructor(readonly maxAttempts: number = MAX_RECONNECT_ATTEMPTS) {}

  get attempts(): number { return this.used; }

  get exhausted(): boolean { return this.used >= this.maxAttempts; }

  // A terminal failure (identity/security) permits no retry until reset.
  get blocked(): boolean { return this.terminal; }

  get pending(): boolean { return this.timer !== undefined; }

  // Schedules the next retry; false when blocked or exhausted. The delay is
  // fixed at schedule time from the attempt it consumes. A schedule replaces
  // any pending retry so no timer is ever orphaned.
  schedule(run: () => void): boolean {
    if (this.terminal || this.exhausted) return false;
    this.cancel();
    const delay = reconnectDelay(++this.used);
    this.timer = setTimeout(() => {
      this.timer = undefined;
      run();
    }, delay);
    return true;
  }

  // Cancels a pending retry without refunding it: the caller is ending the
  // cycle (user close, teardown) and a later cycle starts from reset().
  cancel(): void {
    if (this.timer === undefined) return;
    clearTimeout(this.timer);
    this.timer = undefined;
  }

  // A terminal failure never retries again, even if a timer was pending.
  block(): void {
    this.terminal = true;
    this.cancel();
  }

  // A delivered session or a manual reconnect starts a fresh budget.
  reset(): void {
    this.cancel();
    this.used = 0;
    this.terminal = false;
  }
}
