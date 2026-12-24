// Browser WebRTC transport selection: trickle signaling, verified-direct
// gating and the direct-vs-relay race. RustDesk 1.5.5 semantics; see
// libs/hbb_common/src/webrtc.rs and server/src/rendezvous_server.rs.
import { createWebRtcOfferer, decodeWebRtcEndpoint, encodeWebRtcEndpoint } from "./webrtc";
import { WebRtcSession } from "./webrtc-session";
import { WebRtcIdentityError, WebRtcTransportError } from "./webrtc-handshake";
import {
  formatTransportRoute,
  iceCandidateType,
  routeFromSelectedPair,
  type TransportRoute,
} from "./transport-route";

// Hard bound for one direct attempt: answer application, ICE, stats read.
export const DIRECT_ATTEMPT_DEADLINE_MS = 15_000;
// A relayed result is held this long so a still-racing direct attempt can win.
export const PREFER_DIRECT_WINDOW_MS = 2_500;
// The hbbs->host ICE hop can be UDP and lossy; remote ICE dedups repeats.
export const ICE_CANDIDATE_RESEND_MS = 400;
export const MAX_PENDING_CANDIDATES = 64;

export type WebRtcConnectErrorKind = "network" | "identity";

export class WebRtcConnectError extends Error {
  readonly kind: WebRtcConnectErrorKind;

  constructor(kind: WebRtcConnectErrorKind, message: string, options: { cause?: unknown } = {}) {
    super(message);
    this.name = "WebRtcConnectError";
    this.kind = kind;
    if (options.cause !== undefined) {
      // Error.cause is ES2022; keep the value without requiring that lib.
      Object.defineProperty(this, "cause", { value: options.cause, writable: true, configurable: true });
    }
  }
}

// Accept a hostname or IPv6 literal; the STUN URI always keeps IPv6 in
// brackets, matching URL.hostname in direct mode.
function stunHost(host: string): string | null {
  if (typeof host !== "string") return null;
  const value = host.trim();
  if (!value || /[\s/?#@]/.test(value)) return null;
  const authority = value.includes(":") && !(value.startsWith("[") && value.endsWith("]"))
    ? `[${value}]`
    : value;
  try {
    const url = new URL(`http://${authority}/`);
    if (url.username || url.password || url.port || url.pathname !== "/" || url.search || url.hash) return null;
    return url.hostname || null;
  } catch {
    return null;
  }
}

// hbbs answers STUN on its UDP port when STUN=Y. No public STUN: a
// self-hosted client must not leak addresses to third parties. Direct mode
// derives the port from the rendezvous URI; gateway mode uses the injected
// public origin host and HBBS UDP port only when enabled.
export function iceServersFor(
  rendezvousUri: string,
  proxied: boolean,
  gatewayStun?: { host: string; port: number } | null,
): RTCIceServer[] {
  if (proxied) {
    if (!gatewayStun) return [];
    const host = stunHost(gatewayStun.host);
    const port = gatewayStun.port;
    if (!host || !Number.isInteger(port) || port < 1 || port > 65535) return [];
    return [{ urls: `stun:${host}:${port}` }];
  }
  let url: URL;
  try {
    url = new URL(rendezvousUri);
  } catch {
    return [];
  }
  if (url.protocol !== "ws:" && url.protocol !== "wss:") return [];
  const port = url.port ? Number(url.port) - 2 : 21116;
  if (!Number.isInteger(port) || port < 1 || port > 65535) return [];
  return [{ urls: `stun:${url.hostname}:${port}` }];
}

// Mirror hbbs `webrtc_offer_session_key`: the session-level fingerprint,
// else the first one in an `m=application` section. This is the wire
// `session_key` of the ICE candidate exchange.
export function sdpFingerprint(sdp: string): string {
  let inMedia = false;
  let applicationMedia = false;
  let session: string | undefined;
  let application: string | undefined;
  for (const raw of sdp.split("\n")) {
    const line = raw.endsWith("\r") ? raw.slice(0, -1) : raw;
    if (line.startsWith("m=")) {
      inMedia = true;
      applicationMedia = line.slice(2).startsWith("application ");
      continue;
    }
    if (!line.startsWith("a=fingerprint:")) continue;
    const fingerprint = line.slice("a=fingerprint:".length).trim();
    if (!fingerprint || fingerprint.length > 256) continue;
    const separator = fingerprint.indexOf(" ");
    if (separator <= 0 || separator === fingerprint.length - 1) continue;
    if (!inMedia) session ??= fingerprint;
    else if (applicationMedia) application ??= fingerprint;
  }
  const result = session ?? application;
  if (!result) throw new Error("SDP fingerprint attribute not found");
  return result;
}

// Rust `str::lines`: split on \n, drop a trailing \r, no final empty line.
function sdpLines(sdp: string): string[] {
  if (!sdp) return [];
  const lines = sdp.split("\n");
  if (lines[lines.length - 1] === "") lines.pop();
  return lines.map(line => (line.endsWith("\r") ? line.slice(0, -1) : line));
}

// The endpoint a trickling peer signals: candidates ride IceCandidate
// messages, and `a=end-of-candidates` would stop the remote agent waiting.
export function trickleEndpoint(description: RTCSessionDescriptionInit, policy: RTCIceTransportPolicy): string {
  const sdp = sdpLines(description.sdp ?? "")
    .filter(line => !line.startsWith("a=candidate:") && !line.startsWith("a=end-of-candidates"))
    .map(line => line + "\r\n")
    .join("");
  return encodeWebRtcEndpoint({ type: description.type, sdp }, policy);
}

// W3C RTCIceCandidateInit spelling; webrtc-rs serde reads `sdpMLineIndex`.
export function encodeCandidate(candidate: RTCIceCandidate): string {
  return JSON.stringify({
    candidate: candidate.candidate,
    sdpMid: candidate.sdpMid,
    sdpMLineIndex: candidate.sdpMLineIndex,
    usernameFragment: candidate.usernameFragment,
  });
}

// Accept both the W3C camelCase spelling and the native snake_case one.
export function decodeCandidate(json: string): RTCIceCandidateInit {
  const value: unknown = JSON.parse(json);
  if (!value || typeof value !== "object" || Array.isArray(value)) {
    throw new Error("Invalid ICE candidate");
  }
  const record = value as Record<string, unknown>;
  if (typeof record.candidate !== "string") throw new Error("Invalid ICE candidate");
  const read = <T>(native: string, fallback: string, valid: (value: unknown) => value is T): T | null => {
    const field = record[native] ?? record[fallback];
    return valid(field) ? field : null;
  };
  return {
    candidate: record.candidate,
    sdpMid: read("sdpMid", "sdp_mid", (field): field is string => typeof field === "string"),
    sdpMLineIndex: read("sdpMLineIndex", "sdp_m_line_index", (field): field is number => typeof field === "number"),
    usernameFragment: read("usernameFragment", "username_fragment", (field): field is string => typeof field === "string"),
  };
}

export interface WebRtcOffer {
  peer: RTCPeerConnection;
  channel: RTCDataChannel;
  endpoint: string;
  sessionKey: string;
  // Detaches the offer-phase collector once a direct attempt owns the peer,
  // so a candidate is never reported by both collectors.
  stopCandidates(): void;
}

export async function createWebRtcOffer(
  configuration: RTCConfiguration,
  onCandidate: (candidate: RTCIceCandidate) => void,
): Promise<WebRtcOffer> {
  const { peer, channel } = createWebRtcOfferer(configuration);
  const handleCandidate = (event: RTCPeerConnectionIceEvent) => {
    if (event.candidate) onCandidate(event.candidate);
  };
  let collecting = true;
  const stopCandidates = () => {
    if (!collecting) return;
    collecting = false;
    peer.removeEventListener("icecandidate", handleCandidate);
  };
  try {
    peer.addEventListener("icecandidate", handleCandidate);
    await peer.setLocalDescription(await peer.createOffer());
    const local = peer.localDescription;
    if (!local?.sdp) throw new Error("WebRTC local description is missing");
    return {
      peer,
      channel,
      endpoint: trickleEndpoint(local, peer.getConfiguration().iceTransportPolicy ?? "all"),
      sessionKey: sdpFingerprint(local.sdp),
      stopCandidates,
    };
  } catch (error) {
    stopCandidates();
    peer.close();
    throw error;
  }
}

interface CandidateStats {
  type?: string;
  selected?: boolean;
  selectedCandidatePairId?: string;
  localCandidateId?: string;
  remoteCandidateId?: string;
  candidateType?: string;
}

function selectedCandidatePair(report: RTCStatsReport): { local?: CandidateStats; remote?: CandidateStats } | undefined {
  const stats = new Map<string, CandidateStats>();
  report.forEach((value: CandidateStats, key: string) => stats.set(key, value));
  let pair: CandidateStats | undefined;
  for (const stat of stats.values()) {
    if (stat.type === "transport" && stat.selectedCandidatePairId) {
      pair = stats.get(stat.selectedCandidatePairId);
      if (pair) break;
    }
  }
  if (!pair) {
    for (const stat of stats.values()) {
      if (stat.type === "candidate-pair" && stat.selected) {
        pair = stat;
        break;
      }
    }
  }
  if (!pair) return undefined;
  return {
    local: pair.localCandidateId ? stats.get(pair.localCandidateId) : undefined,
    remote: pair.remoteCandidateId ? stats.get(pair.remoteCandidateId) : undefined,
  };
}

const CONNECTED_STATES = ["connected", "completed"];
// A connected peer can report its selected pair a stats tick late.
const VERIFY_RETRY_MS = 100;

// Resolves only with evidence of a direct path: the peer is connected and
// its selected candidate pair is non-relayed on both sides, returning the
// actual route. Unknown is not evidence, so it keeps retrying rather than
// claiming P2P; a relayed pair rejects with the actual route.
export function waitForVerifiedDirect(peer: RTCPeerConnection, timeoutMs: number): Promise<TransportRoute> {
  return new Promise((resolve, reject) => {
    let settled = false;
    let checking = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    const release = () => {
      settled = true;
      clearTimeout(timer);
      clearTimeout(retry);
      peer.removeEventListener("connectionstatechange", check);
      peer.removeEventListener("iceconnectionstatechange", check);
    };
    const succeed = (route: TransportRoute) => {
      if (settled) return;
      release();
      resolve(route);
    };
    const finish = (error: Error) => {
      if (settled) return;
      release();
      reject(error);
    };
    const terminal = () => {
      const connection: string = peer.connectionState;
      const ice: string = peer.iceConnectionState;
      return connection === "failed" || connection === "closed" || ice === "failed" || ice === "closed";
    };
    const check = () => {
      if (settled || checking) return;
      clearTimeout(retry);
      retry = undefined;
      if (terminal()) {
        finish(new WebRtcConnectError("network", "WebRTC connection failed"));
        return;
      }
      const connection: string = peer.connectionState;
      const ice: string = peer.iceConnectionState;
      if (!CONNECTED_STATES.includes(connection) && !CONNECTED_STATES.includes(ice)) return;
      checking = true;
      peer.getStats().then(report => {
        checking = false;
        if (settled) return;
        // The peer can die while the snapshot resolves; a dead transport
        // never proves a direct path, whatever the stale report says.
        if (terminal()) {
          finish(new WebRtcConnectError("network", "WebRTC connection failed"));
          return;
        }
        const pair = selectedCandidatePair(report);
        if (!pair || !pair.local || !pair.remote) {
          // Connected but not selected yet: retry until the deadline
          // instead of failing on the first incomplete snapshot.
          retry = setTimeout(check, VERIFY_RETRY_MS);
          return;
        }
        const route = routeFromSelectedPair(
          iceCandidateType(pair.local.candidateType),
          iceCandidateType(pair.remote.candidateType),
        );
        if (!route) {
          // A missing/unknown candidate type is not evidence of anything:
          // keep waiting for a snapshot that names both sides.
          retry = setTimeout(check, VERIFY_RETRY_MS);
          return;
        }
        if (route.transport === "relay") {
          finish(new WebRtcConnectError("network",
            "WebRTC selected candidate pair is relayed: " + formatTransportRoute(route)));
          return;
        }
        succeed(route);
      }, error => {
        checking = false;
        finish(new WebRtcConnectError("network", "WebRTC statistics are unavailable", { cause: error }));
      });
    };
    timer = setTimeout(() => finish(new WebRtcConnectError("network", "WebRTC direct verification timed out")), timeoutMs);
    peer.addEventListener("connectionstatechange", check);
    peer.addEventListener("iceconnectionstatechange", check);
    check();
  });
}

export interface Attempt<T> {
  promise: Promise<T>;
  cancel(): void;
}

// The subset of the rendezvous socket the direct attempt reads and writes.
export interface SignalingSocket {
  next(timeout?: number): Promise<unknown>;
  sendRendezvous(value: unknown): void;
  close(): void;
}

export interface DirectAttemptOptions {
  ws: SignalingSocket;
  peer: RTCPeerConnection;
  channel: RTCDataChannel;
  sessionKey: string;
  peerId: string;
  serverKey: string | Uint8Array;
  signedPeerKey: Uint8Array;
  answer: string;
  isCurrent: () => boolean;
  // Offer-phase candidates never put on the wire: JSON strings or the
  // browser objects. They enter the attempt's bounded local queue before it
  // starts sending, so the attempt owns their (single) re-send.
  initialCandidates?: Array<string | RTCIceCandidate>;
  // Remote candidates hbbs forwarded before the answer: JSON strings,
  // decoded into the attempt's bounded remote queue so the post-answer flush
  // applies them in arrival order.
  initialRemoteCandidates?: string[];
  deadlineMs?: number;
}

// One authenticated direct session plus the route its ICE pair proved.
export interface DirectSession {
  session: WebRtcSession;
  route: TransportRoute;
}

// One trickle-signaled WebRTC attempt: apply the answer, exchange ICE,
// prove a direct pair, then authenticate the RustDesk identity. The
// returned session is usable only while the attempt is not cancelled.
export function startDirectAttempt(options: DirectAttemptOptions): Attempt<DirectSession> {
  const { ws, peer, channel, sessionKey, peerId, serverKey, signedPeerKey, answer, isCurrent } = options;
  const deadlineMs = options.deadlineMs ?? DIRECT_ATTEMPT_DEADLINE_MS;

  let cancelled = false;
  let released = false;
  let handedOff = false;
  let remoteApplied = false;
  let loopActive = false;
  let session: WebRtcSession | undefined;
  let deadlineTimer: ReturnType<typeof setTimeout> | undefined;
  const resendTimers = new Set<ReturnType<typeof setTimeout>>();
  const pendingRemote: RTCIceCandidateInit[] = [];
  const pendingLocal: string[] = [];
  let rejectCancelled: (reason: Error) => void = () => {};
  const cancellation = new Promise<never>((_, reject) => { rejectCancelled = reject; });
  let rejectExpiry: (reason: Error) => void = () => {};
  const expiry = new Promise<never>((_, reject) => { rejectExpiry = reject; });

  const releaseSignaling = () => {
    if (released) return;
    released = true;
    clearTimeout(deadlineTimer);
    for (const handle of resendTimers) clearTimeout(handle);
    resendTimers.clear();
    peer.removeEventListener("icecandidate", onLocalCandidate);
    try {
      ws.close();
    } catch {
      // The signaling socket is already gone.
    }
  };
  // Once the session is attached it owns the peer: retire it through the
  // session so its listeners and the peer close together.
  const abandon = () => {
    releaseSignaling();
    if (handedOff) return;
    if (session) session.close();
    else peer.close();
  };

  const sendLocal = (json: string) => {
    if (released) return;
    try {
      ws.sendRendezvous({ ice_candidate: { id: peerId, session_key: sessionKey, candidate: json } });
    } catch {
      // A closing socket drops later candidates; ICE retries the rest.
    }
  };
  const queueLocal = (json: string) => {
    if (!loopActive) {
      if (pendingLocal.length >= MAX_PENDING_CANDIDATES) pendingLocal.shift();
      pendingLocal.push(json);
      return;
    }
    sendLocal(json);
    const handle = setTimeout(() => {
      resendTimers.delete(handle);
      sendLocal(json);
    }, ICE_CANDIDATE_RESEND_MS);
    resendTimers.add(handle);
  };
  const onLocalCandidate = (event: RTCPeerConnectionIceEvent) => {
    if (released || !event.candidate) return;
    try {
      queueLocal(encodeCandidate(event.candidate));
    } catch (error) {
      console.warn("WebRTC local ICE candidate could not be encoded", error);
    }
  };
  peer.addEventListener("icecandidate", onLocalCandidate);

  const addRemote = (init: RTCIceCandidateInit) => {
    if (released) return;
    try {
      void Promise.resolve(peer.addIceCandidate(init)).catch(reason =>
        console.warn("WebRTC remote ICE candidate rejected", reason));
    } catch (reason) {
      console.warn("WebRTC remote ICE candidate rejected", reason);
    }
  };
  const onSignal = (value: unknown) => {
    if (!value || typeof value !== "object") return;
    const ice = (value as { ice_candidate?: unknown }).ice_candidate;
    if (!ice || typeof ice !== "object") return;
    const { session_key: key, candidate } = ice as { session_key?: unknown; candidate?: unknown };
    if (key !== sessionKey || typeof candidate !== "string" || !candidate) return;
    let init: RTCIceCandidateInit;
    try {
      init = decodeCandidate(candidate);
    } catch {
      return;
    }
    if (remoteApplied) {
      addRemote(init);
    } else {
      if (pendingRemote.length >= MAX_PENDING_CANDIDATES) pendingRemote.shift();
      pendingRemote.push(init);
    }
  };
  const readSignaling = async () => {
    while (!released) {
      let value: unknown;
      try {
        // Bounded by the attempt deadline: a silent socket must not outlive it.
        value = await ws.next(deadlineMs);
      } catch {
        return;
      }
      if (released) return;
      onSignal(value);
    }
  };
  // Offer-phase candidates collected before this attempt took over the peer.
  for (const candidate of options.initialCandidates ?? []) {
    const json = typeof candidate === "string" ? candidate : encodeCandidate(candidate);
    if (pendingLocal.length >= MAX_PENDING_CANDIDATES) pendingLocal.shift();
    pendingLocal.push(json);
  }
  // Pre-answer remote candidates: decoded now, flushed after the answer.
  for (const candidate of options.initialRemoteCandidates ?? []) {
    let init: RTCIceCandidateInit;
    try {
      init = decodeCandidate(candidate);
    } catch {
      continue;
    }
    if (pendingRemote.length >= MAX_PENDING_CANDIDATES) pendingRemote.shift();
    pendingRemote.push(init);
  }
  loopActive = true;
  void readSignaling();
  // Buffered candidates are sent (and re-sent once) like later ones.
  for (const json of pendingLocal.splice(0)) queueLocal(json);

  deadlineTimer = setTimeout(() => {
    cancelled = true;
    abandon();
    rejectExpiry(new WebRtcConnectError("network", "WebRTC direct attempt timed out"));
  }, deadlineMs);

  const run = async (): Promise<DirectSession> => {
    const { description } = decodeWebRtcEndpoint(answer, "answer");
    if (cancelled) throw new WebRtcConnectError("network", "WebRTC direct attempt was cancelled");
    // Attach the session (and its channel listener) before applying the
    // answer: the host may send SignedId as soon as the channel opens.
    const attached = new WebRtcSession(peer, channel);
    session = attached;
    try {
      await peer.setRemoteDescription(description);
      remoteApplied = true;
      for (const init of pendingRemote.splice(0)) addRemote(init);
      if (cancelled) throw new WebRtcConnectError("network", "WebRTC direct attempt was cancelled");
      const route = await waitForVerifiedDirect(peer, deadlineMs);
      if (cancelled) throw new WebRtcConnectError("network", "WebRTC direct attempt was cancelled");
      releaseSignaling();
      await attached.authenticate(peerId, serverKey, signedPeerKey, isCurrent);
      if (cancelled) throw new WebRtcConnectError("network", "WebRTC direct attempt was cancelled");
      handedOff = true;
      return { session: attached, route };
    } catch (error) {
      attached.close();
      throw error;
    }
  };

  const promise = Promise.race([run(), expiry, cancellation]).catch((error: unknown) => {
    abandon();
    if (error instanceof WebRtcConnectError) throw error;
    // An unavailable DTLS transport is a network failure, not an identity
    // verdict, so the relay fallback stays available. An actual identity
    // error is terminal for the race.
    if (error instanceof WebRtcTransportError) {
      throw new WebRtcConnectError("network", error.message, { cause: error });
    }
    if (error instanceof WebRtcIdentityError) {
      throw new WebRtcConnectError("identity", error.message, { cause: error });
    }
    throw new WebRtcConnectError("network", error instanceof Error ? error.message : String(error), { cause: error });
  });

  return {
    promise,
    cancel: () => {
      if (cancelled) return;
      cancelled = true;
      abandon();
      rejectCancelled(new WebRtcConnectError("network", "WebRTC direct attempt was cancelled"));
    },
  };
}

// Prefer a verified direct result; hold a relayed one briefly so a direct
// attempt still racing can win. Identity failure never falls back.
export function raceDirectRelay<T>(
  direct: Attempt<T>,
  relay: Attempt<T>,
  windowMs: number = PREFER_DIRECT_WINDOW_MS,
): Promise<{ winner: "direct" | "relay"; value: T }> {
  return new Promise((resolve, reject) => {
    let settled = false;
    let relayValue: T | undefined;
    let relayResolved = false;
    let relayRejected = false;
    let directRejected = false;
    let directError: unknown;
    let windowTimer: ReturnType<typeof setTimeout> | undefined;

    const settle = (winner: "direct" | "relay", value: T) => {
      if (settled) return;
      settled = true;
      if (windowTimer !== undefined) clearTimeout(windowTimer);
      resolve({ winner, value });
    };
    const fail = (reason: unknown) => {
      if (settled) return;
      settled = true;
      if (windowTimer !== undefined) clearTimeout(windowTimer);
      reject(reason);
    };

    direct.promise.then(value => {
      if (settled) return;
      relay.cancel();
      settle("direct", value);
    }, (error: unknown) => {
      if (settled) return;
      directRejected = true;
      directError = error;
      if (error instanceof WebRtcConnectError && error.kind === "identity") {
        relay.cancel();
        fail(error);
        return;
      }
      if (relayResolved) settle("relay", relayValue as T);
      else if (relayRejected) fail(error);
    });

    relay.promise.then(value => {
      if (settled) return;
      relayResolved = true;
      relayValue = value;
      if (directRejected) {
        settle("relay", value);
        return;
      }
      windowTimer = setTimeout(() => {
        if (settled) return;
        direct.cancel();
        settle("relay", value);
      }, windowMs);
    }, () => {
      if (settled) return;
      relayRejected = true;
      if (directRejected) fail(directError);
    });
  });
}
