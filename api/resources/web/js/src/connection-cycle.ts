// One connection cycle: the session-scoped state and the bounded retry policy
// that outlives a single transport attempt. Every attempt is a fresh
// Connection; the cycle never reopens a closed one.
import Connection, {
  failureText,
  type ConnectionContext,
} from "./connection";
import { MAX_RECONNECT_ATTEMPTS, ReconnectBudget, reconnectDelay } from "./reconnect-budget";
import { WebRtcConnectError } from "./webrtc-connect";

export default class ConnectionCycle {
  private readonly context: ConnectionContext;
  private readonly budget = new ReconnectBudget();
  // A bounded retry sequence is running: a later attempt failure stays a
  // retry even though no PeerInfo was delivered by this attempt.
  private retryActive = false;
  // Set by an attempt that wants a retry; settled once that attempt ends.
  private pendingFailure: { error: unknown } | undefined;
  private attempt: Connection | undefined;
  // A begin() older than the last reconnect()/close() must not settle.
  private generation = 0;
  private started = false;
  private closed = false;

  constructor(context: ConnectionContext) {
    this.context = context;
  }

  get connection(): Connection | undefined {
    return this.attempt;
  }

  async start(): Promise<void> {
    if (this.closed || this.started) return;
    this.started = true;
    await this.begin();
  }

  // Manual reconnect (toolbar/Retry): a fresh budget and session state, then
  // a fresh attempt. The authentication floor is not lowered.
  async reconnect(): Promise<void> {
    if (this.closed) return;
    this.budget.reset();
    this.context.established = false;
    this.retryActive = false;
    this.pendingFailure = undefined;
    const attempt = this.attempt;
    this.attempt = undefined;
    attempt?.close();
    await this.begin();
  }

  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.generation++;
    this.budget.cancel();
    this.retryActive = false;
    this.pendingFailure = undefined;
    const attempt = this.attempt;
    this.attempt = undefined;
    attempt?.close();
  }

  private async begin(): Promise<void> {
    if (this.closed) return;
    const generation = ++this.generation;
    const attempt = new Connection(this.context, {
      retry: error => this.retry(error),
      established: () => this.established(),
    });
    this.attempt = attempt;
    await attempt.start();
    if (generation !== this.generation) return;
    const failure = this.pendingFailure;
    this.pendingFailure = undefined;
    if (failure === undefined) {
      // The attempt ended without asking for a retry (user close, terminal
      // path, or a definitive rejection): nothing stays active.
      this.retryActive = false;
      return;
    }
    const scheduled = this.budget.schedule(() => {
      if (!this.retryActive) return;
      console.info("[DeskForge] reconnecting to " + this.context.id + " (attempt " +
        this.budget.attempts + "/" + MAX_RECONNECT_ATTEMPTS + ")");
      void this.begin();
    });
    if (!scheduled) {
      this.retryActive = false;
      this.context.sink.msgbox("error", "Connection Error", failureText(failure.error));
      return;
    }
    console.info("[DeskForge] transport lost; retrying in " +
      reconnectDelay(this.budget.attempts) + " ms");
  }

  // The attempt's retry decision. True means the attempt stops silently and
  // the cycle schedules its successor after the attempt ends.
  private retry(error: unknown): boolean {
    if (this.closed) return false;
    // An initial connect that never established a session keeps the existing
    // error dialog; only an established session (or an already-running retry)
    // is retried.
    if (!this.retryActive && !this.context.established) return false;
    // Identity/security failure is terminal: never retry and never fall back
    // to a weaker transport.
    if (error instanceof WebRtcConnectError && error.kind === "identity") {
      this.budget.block();
      this.retryActive = false;
      return false;
    }
    if (this.budget.blocked) return false;
    this.retryActive = true;
    this.pendingFailure = { error };
    return true;
  }

  // A delivered PeerInfo settles any retry sequence and restores the budget.
  private established(): void {
    this.budget.reset();
    this.retryActive = false;
    this.pendingFailure = undefined;
  }
}
