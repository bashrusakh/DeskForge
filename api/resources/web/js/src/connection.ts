import Websock from "./websock";
import type { WebRtcSession } from "./webrtc-session";
import * as message from "./message.js";
import * as rendezvous from "./rendezvous.js";
import { loadVp9 } from "./codec";
import { probeDecoding, buildSupportedDecoding, peerSupportsCodec, CODEC_PREFERENCE, WebCodecsPipeline } from "./webcodecs";
import { passwordHash, credentialHash, challengeResponse } from "./password";
import type { SharedPeer, ShareCredential } from "./share";
import { SessionSink } from "./session-sink";
import type { ConnectionReadyPayload } from "./session-sink";
import { toDecodePath } from "./decode-path";
import type { NativeFrame, YuvFrame } from "./frame-sink";
import { QualityMonitor } from "./quality-monitor";
import { decompress, mapKey, sleep } from "./common";
import { setPeer } from "./peers-store";
import { peerOptionFlag, SHOW_REMOTE_CURSOR_DEFAULT } from "./peer-options";
import { qualityProfile } from "./quality-profile";
import { acceptsDisplayFrame } from "./display-protocol";
import { verify, genBoxKeyPair, genSecretKey, seal } from "./crypto";
import { isDesktop } from "./platform";
import {
  createWebRtcOffer,
  DIRECT_ATTEMPT_DEADLINE_MS,
  iceServersFor,
  MAX_PENDING_CANDIDATES,
  raceDirectRelay,
  startDirectAttempt,
  WebRtcConnectError,
  type Attempt,
  type WebRtcOffer,
} from "./webrtc-connect";
import { formatTransportRoute, type TransportRoute } from "./transport-route";
import type { TransportStats } from "./transport-stats";

// What one racing transport hands to the session once selected.
type SelectedLeg =
  | { transport: "direct"; session: WebRtcSession; route: TransportRoute }
  | { transport: "relay"; ws: Websock; secure: boolean };

// The pending controller-initiated relay request: close() cancels it through
// the attempt's cancel hook, ending both its socket and its wait.
interface RelayRequestState {
  readonly uuid: string;
  ws?: Websock;
  cancelled: boolean;
}

// Overall bound for one relay request (socket open and RelayResponse) after a
// failed punch-only direct attempt. hbbs matches the target's RelayResponse
// back to the request socket.
const RELAY_REQUEST_DEADLINE_MS = 15_000;

const PORT = 21116;
// Use server from config instead of hardcoded public servers
const apiServer = localStorage.getItem("api-server") || "";
const defaultHost = apiServer ? new URL(apiServer).hostname : location.hostname;
let HOST = localStorage.getItem("rendezvous-server") || localStorage.getItem("custom-rendezvous-server") || defaultHost;
//根据协议设置为ws或wss
const SCHEMA=location.protocol=="https:"?"wss://":"ws://";

//const cursorCanvas = document.createElement("canvas");

// Signaling and WSS-specific key installation stay outside the session loop.
type SessionTransport = Pick<Websock, "next" | "sendMessage" | "close"> & {
  bufferedAmount?(): number | null;
};
const RS_PK = "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw=";

// Session-scoped state shared by every transport attempt of one connection
// cycle. The cycle owns it; an attempt only reads or updates it through this
// reference, so a retry keeps the password, guest identity and security floor
// without reusing the attempt object itself.
export interface ConnectionContext {
  readonly id: string;
  readonly options: any;
  readonly sink: SessionSink;
  // Unsaved password hash: kept across attempts, cleared on a wrong password.
  password?: Uint8Array;
  // Guest share identity; its options stay in memory, never in the peer store.
  guest?: Omit<SharedPeer, "credential">;
  // Share credential consumed by the first hash challenge of the cycle.
  pendingShareCredential?: ShareCredential;
  // Live-only image-quality override shared by retry attempts, never persisted.
  imageQualityOverride?: string;
  // Authentication floor: set once a leg authenticated, never lowered.
  secure: boolean;
  // A PeerInfo was delivered in this cycle, so the session was established.
  established: boolean;
}

// Cycle callbacks. An attempt never schedules its own successor; it reports
// the failure and the cycle decides.
export interface ConnectionHooks {
  // True means this failure becomes a bounded retry: the attempt ends without
  // showing the error dialog and the cycle settles it after the attempt ends.
  retry?(error: unknown): boolean;
  // A PeerInfo was delivered; the cycle's retry sequence is settled.
  established?(): void;
}

// One text for both the attempt's dialog and the cycle's exhausted report.
export function failureText(error: unknown): string {
  const reason = error as { type?: unknown } | undefined;
  return reason?.type == "close" ? "Reset by the peer" : String(error);
}

export default class Connection {
  _ws: SessionTransport | undefined;
  _hash: message.Hash | undefined;
  _peerInfo: message.PeerInfo | undefined;
  _firstFrame: Boolean | undefined;
  _videoDecoder: any;
  _webcodecs: any;
  _probedDecoding: any;
  _codecRanking: string[] = CODEC_PREFERENCE;
  _display: { display: number; width: number; height: number } | undefined;
  _capabilityRevision = 0;
  _capabilitiesCurrent = false;
  _deadCodecs: Set<string>;
  _usedCodecs: Set<string>;
  _warnedCodecs: Set<string>;
  _supportedDecoding: any;
  _loginSent: boolean;
  _webcodecsFailureLogged: boolean;
  _decodePathLogged: boolean;
  _ogvAwaitingKey: boolean;
  _decoderGeneration: number;
  private _presentationSource = "";
  private _presentationRevision = 0;
  _lastRefreshMs: number;
  _videoTestSpeed: number[];
  private _quality = new QualityMonitor();
  _closed: boolean;
  _attempt: number;
  private _started = false;
  private sessionAttempt?: number;
  // Cancels both legs of an in-flight direct/relay race on close().
  private cancelRace?: () => void;
  // The offer peer until a direct attempt adopts it; close() must release it
  // even while the rendezvous response is still pending.
  private offerPeer?: WebRtcOffer;
  // Session state belongs to the cycle; this attempt holds the shared
  // reference, never a copy of the fields.
  private readonly context: ConnectionContext;
  private readonly hooks: ConnectionHooks;
  //_cursors: { [name: number]: any };

  constructor(context: ConnectionContext, hooks: ConnectionHooks = {}) {
    this.context = context;
    this.hooks = hooks;
    this._probedDecoding = null;
    this._deadCodecs = new Set();
    this._usedCodecs = new Set();
    this._warnedCodecs = new Set();
    this._supportedDecoding = buildSupportedDecoding(null, []);
    this._loginSent = false;
    this._webcodecsFailureLogged = false;
    this._decodePathLogged = false;
    this._ogvAwaitingKey = false;
    this._decoderGeneration = 0;
    this._lastRefreshMs = 0;
    this._videoTestSpeed = [0, 0];
    this._closed = false;
    this._attempt = 0;
    //this._cursors = {};
  }

  async start() {
    // One attempt per instance: a cycle creates a fresh Connection instead of
    // restarting a closed one.
    if (this._started || this._closed) throw new Error("Connection already started");
    this._started = true;
    const attempt = ++this._attempt;
    this._hash = undefined;
    // The keyframe-refresh rate limit belongs to one attempt: a reconnect
    // must not inherit the previous attempt's throttle window.
    this._lastRefreshMs = 0;
    try {
      await this._start(attempt);
    } catch (e: any) {
      // User close() / reconnect: the pending open()/next() rejects with the
      // socket status. That is not a peer error, so no dialog and no phase
      // flip. A genuine remote close keeps the original reporting.
      if (!this.ownsAttempt(attempt) || this.sessionAttempt === attempt) return;
      // An established session's transport failure gets a bounded retry
      // instead of the dialog. The cycle owns that decision and schedules the
      // next attempt after this one ends.
      if (this.hooks.retry?.(e)) return;
      this.msgbox(
        "error",
        "Connection Error",
        failureText(e)
      );
    } finally {
      // A refused, failed or completed attempt must release its socket.
      if (this.ownsAttempt(attempt) && this.sessionAttempt !== attempt) this.close();
    }
  }

  private ownsAttempt(attempt: number, ws?: SessionTransport): boolean {
    return !this._closed && this._attempt === attempt &&
      (ws === undefined || this._ws === ws);
  }

  async _start(attempt: number) {
    const context = this.context;
    // A stale temporary credential from an older web client must not bypass a
    // token exchange. Guest options are in-memory and never persisted.
    if (!context.guest && context.options.tmppwd !== undefined) {
      delete context.options.tmppwd;
      setPeer(context.id, context.options);
    }
    if (!context.guest && !context.password) {
      const p = this.getOption("password");
      if (p) {
        try {
          context.password = Uint8Array.from(JSON.parse("[" + p + "]"));
        } catch (e) {
          console.error(e);
        }
      }
    }
    // Decoder failures and browser capabilities belong to this connection,
    // not to the page or a previous reconnect.
    this._probedDecoding = null;
    this._deadCodecs = new Set();
    this._codecRanking = CODEC_PREFERENCE;
    this._display = undefined;
    this._capabilitiesCurrent = false;
    this._loginSent = false;
    this.loadVideoDecoder();
    const uri = context.guest?.idServer ? getrUriFromRs(context.guest.idServer) : getDefaultUri();
    const ws = new Websock(uri, true);
    this._ws = ws;
    console.log(
      new Date() + ": Conntecting to rendezvoous server: " + uri + ", for " + context.id
    );
    await ws.open();
    if (!this.ownsAttempt(attempt, ws)) return;
    console.log(new Date() + ": Connected to rendezvoous server");
    // Offer-phase candidates stay buffered for the direct attempt's bounded
    // queue: it sends each one after the answer registers the hbbs ICE route
    // and re-sends it once, instead of an unbounded early flush.
    const earlyCandidates: RTCIceCandidate[] = [];
    let offer: WebRtcOffer | undefined;
    let adopted = false;
    const releaseOffer = () => {
      if (!offer || adopted || this.offerPeer !== offer) return;
      this.offerPeer = undefined;
      offer.stopCandidates();
      offer.peer.close();
    };
    try {
      offer = await this.prepareWebRtcOffer(uri, candidate => {
        if (earlyCandidates.length < MAX_PENDING_CANDIDATES) earlyCandidates.push(candidate);
      });
      this.offerPeer = offer;
      // close() during offer creation owns the peer from here on.
      if (!this.ownsAttempt(attempt, ws)) return;
      const conn_type = rendezvous.ConnType.DEFAULT_CONN;
      const nat_type = rendezvous.NatType.SYMMETRIC;
      const punch_hole_request = rendezvous.PunchHoleRequest.fromPartial({
        id: context.id,
        licence_key: (context.guest ? context.guest.key : localStorage.getItem("key")) || undefined,
        conn_type,
        nat_type,
        // A share supplies a device credential, not an account authorization.
        // Preserve the existing account token for servers requiring login.
        token: localStorage.getItem("access_token") || undefined,
        // An offer carries local interface addresses, so it only travels on
        // encrypted signaling (wss://), as prepareWebRtcOffer enforces.
        webrtc_sdp_offer: offer?.endpoint,
      });
      ws.sendRendezvous({ punch_hole_request });
      const remoteCandidates: string[] = [];
      const msg = await this.nextRendezvousResponse(ws, attempt, remoteCandidates);
      if (!msg) return;
      const phr = msg.punch_hole_response;
      const rr = msg.relay_response;
      // The response can carry the answer SDP (ICE credentials, host
      // addresses, DTLS fingerprint): log only a bounded summary.
      const hasAnswer = !!(phr ? phr.webrtc_sdp_answer : rr?.webrtc_sdp_answer);
      console.log(new Date() + ": Got " + (phr ? "punch hole response" : "relay response") +
        (hasAnswer ? " with a WebRTC answer" : "") + (rr?.uuid ? " (relay uuid present)" : ""));
      if (phr) {
        // A successful punch answer carries the native answerer's SDP and pk.
        // `failure` is the proto3 default (ID_NOT_EXIST) on success, so it is
        // only read below when there is no WebRTC answer.
        if (offer && phr.webrtc_sdp_answer && phr.pk.length) {
          await this.connectWebRtcSelection(ws, offer, phr.webrtc_sdp_answer, phr.pk, attempt, undefined,
            () => { adopted = true; this.offerPeer = undefined; }, earlyCandidates, remoteCandidates,
            phr.relay_server);
          return;
        }
        ws.close();
        if (phr?.other_failure) {
          this.msgbox("error", "Error", phr?.other_failure);
          return;
        }
        if (phr.failure != rendezvous.PunchHoleResponse_Failure.UNRECOGNIZED) {
          switch (phr?.failure) {
            case rendezvous.PunchHoleResponse_Failure.ID_NOT_EXIST:
              this.msgbox("error", "Error", "ID does not exist");
              break;
            case rendezvous.PunchHoleResponse_Failure.OFFLINE:
              this.msgbox("error", "Error", "Remote desktop is offline");
              break;
            case rendezvous.PunchHoleResponse_Failure.LICENSE_MISMATCH:
              this.msgbox("error", "Error", "Key mismatch");
              break;
            case rendezvous.PunchHoleResponse_Failure.LICENSE_OVERUSE:
              this.msgbox("error", "Error", "Key overuse");
              break;
          }
        }
        return;
      }
      if (rr) {
        if (!rr.version) {
          ws.close();
          this.msgbox("error", "Error", "Remote version is low, not support web");
          return;
        }
        if (offer && rr.webrtc_sdp_answer && rr.pk?.length) {
          // hbbs keeps the rendezvous WS open for trickled ICE, so the relay
          // attempt races it without taking over the signaling socket.
          await this.connectWebRtcSelection(ws, offer, rr.webrtc_sdp_answer, rr.pk, attempt, rr,
            () => { adopted = true; this.offerPeer = undefined; }, earlyCandidates, remoteCandidates);
          return;
        }
        ws.close();
        releaseOffer();
        await this.connectRelay(rr, attempt);
      }
    } finally {
      releaseOffer();
    }
  }

  // hbbs forwards the answer and trickled ICE on separate paths, so an
  // ice_candidate can arrive before the response carrying the SDP. Read until
  // the response, keeping candidates for the direct attempt, and bound the
  // whole wait rather than each read.
  private async nextRendezvousResponse(
    ws: SessionTransport,
    attempt: number,
    remoteCandidates: string[],
  ): Promise<rendezvous.RendezvousMessage | undefined> {
    const deadline = Date.now() + DIRECT_ATTEMPT_DEADLINE_MS;
    while (true) {
      const remaining = deadline - Date.now();
      if (remaining <= 0) throw new Error("Timeout");
      const msg = (await ws.next(remaining)) as rendezvous.RendezvousMessage;
      if (!this.ownsAttempt(attempt, ws)) return undefined;
      if (msg.punch_hole_response || msg.relay_response) return msg;
      const candidate = msg.ice_candidate?.candidate;
      if (typeof candidate === "string" && candidate) {
        if (remoteCandidates.length >= MAX_PENDING_CANDIDATES) remoteCandidates.shift();
        remoteCandidates.push(candidate);
      }
    }
  }

  async connectRelay(rr: rendezvous.RelayResponse, attempt: number, requireSecure = false, punchPk?: Uint8Array) {
    if (!this.ownsAttempt(attempt)) return;
    const uri = this.relayUri(rr);
    console.log(new Date() + ": Connecting to relay server: " + uri);
    const ws = new Websock(uri, false);
    await this.withSession(ws, attempt, async () => {
      const secure = await this.runRelayHandshake(ws, rr, attempt, () => this.ownsAttempt(attempt, ws), punchPk);
      if (!this.ownsAttempt(attempt, ws)) return;
      // Once a session was authenticated, a later leg must not silently
      // downgrade to a non-secure relay. Ordinary first connects keep the
      // legacy fallback for older peers; a punch-only recovery requires
      // authentication from the start.
      if (!secure && (requireSecure || this.context.secure)) {
        throw new WebRtcConnectError("identity", "Relay transport is not authenticated");
      }
      await this.runSession(ws, attempt, secure, false, { transport: "relay" });
    });
  }

  // Opens a relay socket, requests the relay and runs the legacy key exchange.
  // `current` owns the attempt's liveness: a cancelled race leg is not current.
  // `punchPk` is the peer key a punch answer established, used when the relay
  // response itself carries none. Returns whether the exchange authenticated
  // the transport; callers decide whether a non-secure result is acceptable.
  private async runRelayHandshake(
    ws: Websock,
    rr: rendezvous.RelayResponse,
    attempt: number,
    current: () => boolean,
    punchPk?: Uint8Array,
  ): Promise<boolean> {
    await ws.open();
    if (!current()) return false;
    console.log(new Date() + ": Connected to relay server");
    ws.sendRendezvous({
      request_relay: rendezvous.RequestRelay.fromPartial({
        licence_key: (this.context.guest ? this.context.guest.key : localStorage.getItem("key")) || undefined,
        uuid: rr.uuid,
      }),
    });
    // hbbs signs a pk into a RelayResponse only when the target's reply names
    // an id; a controller-initiated reply is forwarded unsigned. Prefer the
    // key bound to this relay response, and fall back to the peer identity the
    // punch answer already established for the attempt.
    const peerPk = rr.pk?.length ? rr.pk : punchPk;
    return (await this.secure(peerPk, ws, attempt, current)) === true;
  }

  private relayUri(rr: rendezvous.RelayResponse): string {
    if (rr.relay_server) return getrUriFromRs(rr.relay_server, true, 2);
    return this.context.guest?.idServer ? getrUriFromRs(this.context.guest.idServer, true) : getDefaultUri(true);
  }

  // The relay leg of a race: open, request the relay and run the legacy key
  // exchange without installing the socket as the session transport.
  private startRelayAttempt(rr: rendezvous.RelayResponse, attempt: number): Attempt<SelectedLeg> {
    const ws = new Websock(this.relayUri(rr), false);
    let cancelled = false;
    const current = () => !cancelled && this.ownsAttempt(attempt);
    const promise = (async (): Promise<SelectedLeg> => {
      try {
        const secure = await this.runRelayHandshake(ws, rr, attempt, current);
        if (!current()) throw new Error("Relay attempt retired");
        // The race must never select a relay leg whose key exchange fell
        // back to a non-secure session; connectRelay keeps that legacy
        // fallback for older clients on the ordinary WSS path.
        if (!secure) throw new WebRtcConnectError("identity", "Relay transport is not authenticated");
        return { transport: "relay", ws, secure };
      } catch (error) {
        ws.close();
        throw error;
      }
    })();
    return {
      promise,
      cancel: () => {
        if (cancelled) return;
        cancelled = true;
        ws.close();
      },
    };
  }

  // Selects between the verified direct WebRTC attempt and, when hbbs
  // offered one, the relay attempt, then runs the winning session.
  private async connectWebRtcSelection(
    ws: Websock,
    offer: WebRtcOffer,
    answer: string,
    pk: Uint8Array,
    attempt: number,
    rr: rendezvous.RelayResponse | undefined,
    adopt: () => void,
    initialCandidates: RTCIceCandidate[],
    initialRemoteCandidates: string[],
    punchRelayServer?: string,
  ) {
    // The attempt takes over the peer here: stop the offer-phase collector
    // first so a candidate is never reported twice, then hand the buffered
    // ones to the attempt's own bounded queue.
    offer.stopCandidates();
    adopt();
    const serverKey = (this.context.guest ? this.context.guest.key : localStorage.getItem("key")) || RS_PK;
    const directAttempt = startDirectAttempt({
      ws,
      peer: offer.peer,
      channel: offer.channel,
      sessionKey: offer.sessionKey,
      peerId: this.context.id,
      serverKey,
      signedPeerKey: pk,
      answer,
      initialCandidates: initialCandidates.splice(0),
      initialRemoteCandidates: initialRemoteCandidates.splice(0),
      isCurrent: () => this.ownsAttempt(attempt, ws),
    });
    if (!rr) {
      const relayRequest: RelayRequestState = { uuid: relayRequestUuid(), cancelled: false };
      const cancel = () => {
        directAttempt.cancel();
        relayRequest.cancelled = true;
        relayRequest.ws?.close();
      };
      this.cancelRace = cancel;
      try {
        const { session, route } = await directAttempt.promise;
        if (!this.ownsAttempt(attempt)) {
          session.close();
          return;
        }
        await this.withSession(session, attempt, () => this.runSession(session, attempt, true, true, route));
      } catch (error) {
        if (!this.ownsAttempt(attempt)) return;
        let failure = error;
        // A punch-only answer carries no relay uuid, but hbbs can authorize a
        // relay leg on request. Only a network failure of the direct path may
        // use it: an identity failure is terminal and never downgrades.
        if (punchRelayServer && error instanceof WebRtcConnectError && error.kind === "network") {
          try {
            console.info("[DeskForge] punch-only direct attempt failed; requesting a relay leg");
            const grant = await this.requestPunchRelay(ws._uri, punchRelayServer, relayRequest, attempt);
            if (!this.ownsAttempt(attempt)) return;
            // The grant is forwarded unsigned, so the recovery leg
            // authenticates with the peer key from the punch answer.
            await this.connectRelay({ ...grant, uuid: relayRequest.uuid }, attempt, true, pk);
            return;
          } catch (recoveryError) {
            if (!this.ownsAttempt(attempt)) return;
            console.warn("[DeskForge] relay request failed: " + String(recoveryError));
            failure = recoveryError;
          }
        }
        if (!this.hooks.retry?.(failure)) {
          this.msgbox("error", "Connection Error", String(failure));
        }
      } finally {
        if (this.cancelRace === cancel) this.cancelRace = undefined;
      }
      return;
    }
    const direct: Attempt<SelectedLeg> = {
      promise: directAttempt.promise.then(({ session, route }) => ({ transport: "direct" as const, session, route })),
      cancel: () => directAttempt.cancel(),
    };
    const relayAttempt = this.startRelayAttempt(rr, attempt);
    const cancel = () => {
      directAttempt.cancel();
      relayAttempt.cancel();
    };
    this.cancelRace = cancel;
    let selected: SelectedLeg;
    try {
      selected = (await raceDirectRelay<SelectedLeg>(direct, relayAttempt)).value;
    } catch (error) {
      if (!this.ownsAttempt(attempt)) return;
      // Identity failure is terminal: never continue on the relay.
      if (!this.hooks.retry?.(error)) {
        this.msgbox("error", "Connection Error", String(error));
      }
      return;
    } finally {
      if (this.cancelRace === cancel) this.cancelRace = undefined;
    }
    if (!this.ownsAttempt(attempt)) {
      if (selected.transport === "direct") selected.session.close();
      else relayAttempt.cancel();
      return;
    }
    if (selected.transport === "direct") {
      await this.withSession(selected.session, attempt,
        () => this.runSession(selected.session, attempt, true, true, selected.route));
    } else {
      await this.withSession(selected.ws, attempt,
        () => this.runSession(selected.ws, attempt, selected.secure, false, { transport: "relay" }));
    }
  }

  // One controller-initiated relay request on a fresh rendezvous socket,
  // used only after a failed punch-only direct attempt. hbbs authorizes the
  // relay, pushes the grant to hbbr, forwards the request to the target and
  // matches the target's RelayResponse back to this socket (the stock
  // client's post-punch fallback). Resolves with the granted server and key.
  private async requestPunchRelay(
    uri: string,
    relayServer: string,
    request: RelayRequestState,
    attempt: number,
  ): Promise<rendezvous.RelayResponse> {
    const requestWs = new Websock(uri, true);
    request.ws = requestWs;
    const current = () => !request.cancelled && this.ownsAttempt(attempt);
    // One deadline covers the socket open and the RelayResponse wait; the
    // open's own default would otherwise add 12 s on top of this bound.
    const deadline = Date.now() + RELAY_REQUEST_DEADLINE_MS;
    try {
      try {
        await requestWs.open(Math.max(0, deadline - Date.now()));
      } catch (reason) {
        if (!current()) throw new Error("Relay request cancelled");
        throw new Error("Relay request failed: " + String(reason));
      }
      if (!current()) throw new Error("Relay request cancelled");
      requestWs.sendRendezvous({
        request_relay: rendezvous.RequestRelay.fromPartial({
          id: this.context.id,
          token: localStorage.getItem("access_token") || undefined,
          uuid: request.uuid,
          relay_server: relayServer,
          secure: true,
        }),
      });
      while (true) {
        const remaining = deadline - Date.now();
        if (remaining <= 0) throw new Error("Relay request timed out");
        let msg: rendezvous.RendezvousMessage;
        try {
          msg = (await requestWs.next(remaining)) as rendezvous.RendezvousMessage;
        } catch (reason) {
          if (!current()) throw new Error("Relay request cancelled");
          throw new Error("Relay request failed: " + String(reason));
        }
        if (!current()) throw new Error("Relay request cancelled");
        const grant = msg.relay_response;
        if (grant) {
          if (grant.refuse_reason) throw new Error("Relay request refused: " + grant.refuse_reason);
          if (!grant.relay_server) throw new Error("Relay response has no relay server");
          return grant;
        }
        // A punch refusal is hbbs's answer for a denied relay decision; any
        // other message is simply not the answer yet, so keep reading.
        const refusal = msg.punch_hole_response;
        if (refusal) {
          throw new Error("Relay request refused: " + (refusal.other_failure || "Connection not permitted"));
        }
      }
    } finally {
      requestWs.close();
    }
  }

  private async prepareWebRtcOffer(
    uri: string,
    onCandidate: (candidate: RTCIceCandidate) => void,
  ): Promise<WebRtcOffer | undefined> {
    if (typeof RTCPeerConnection === "undefined") return undefined;
    let protocol: string;
    try {
      protocol = new URL(uri).protocol;
    } catch {
      return undefined;
    }
    if (protocol !== "wss:") return undefined;
    const proxied = typeof window !== "undefined" && !!window.deskforgeWsProxy;
    let gatewayStun: { host: string; port: number } | null = null;
    if (proxied && window.deskforgeStun && typeof location !== "undefined") {
      gatewayStun = {
        host: location.hostname,
        port: window.deskforgeStunPort ?? 21116,
      };
    }
    try {
      return await createWebRtcOffer(
        { iceServers: iceServersFor(uri, proxied, gatewayStun) },
        onCandidate,
      );
    } catch (error) {
      // WebRTC is an optimization: the relay path must still connect.
      console.warn("[DeskForge] WebRTC offer setup failed; continuing with the relay path", error);
      return undefined;
    }
  }

  // Called by signaling after it selects a peer; ICE determines the route.
  async connectWebRtc(ws: WebRtcSession, signedPeerKey: Uint8Array, attempt: number, direct: boolean) {
    await this.withSession(ws, attempt, async () => {
      const serverKey = (this.context.guest ? this.context.guest.key : localStorage.getItem("key")) || RS_PK;
      await ws.authenticate(this.context.id, serverKey, signedPeerKey, () => this.ownsAttempt(attempt, ws));
      if (!this.ownsAttempt(attempt, ws)) return;
      await this.runSession(ws, attempt, true, direct);
    });
  }

  // Once selected, only this transport can report failure or end its session.
  private async withSession(ws: SessionTransport, attempt: number, run: () => Promise<void>) {
    if (!this.ownsAttempt(attempt)) {
      ws.close();
      return;
    }
    if (this.sessionAttempt === attempt && this._ws === ws) return;
    const previous = this._ws;
    this.sessionAttempt = attempt;
    this._ws = ws;
    try {
      if (previous !== ws) previous?.close();
      if (this.ownsAttempt(attempt, ws)) await run();
    } catch (e: any) {
      if (this.ownsAttempt(attempt, ws)) {
        if (!this.hooks.retry?.(e)) {
          this.msgbox("error", "Connection Error", failureText(e));
        }
      }
    } finally {
      if (this.ownsAttempt(attempt, ws)) this.close();
    }
  }

  private async runSession(
    ws: SessionTransport,
    attempt: number,
    secure: boolean,
    direct: boolean,
    route?: TransportRoute,
  ) {
    // The floor only rises: a later leg never selects a weaker authentication
    // than one this Connection already completed.
    if (secure) this.context.secure = true;
    if (route) console.info("[DeskForge] transport route: " + formatTransportRoute(route));
    const payload: ConnectionReadyPayload = { secure, direct };
    if (route) payload.route = route;
    this.context.sink.emit({ name: "connection_ready", payload });
    await this.msgLoop(ws, attempt);
  }

  // `isCurrent` lets a racing transport run the key exchange on a socket that
  // is not (yet) the installed session transport. Defaults to the legacy
  // ownership check on `_ws`.
  async secure(pk: Uint8Array | undefined, ws: Websock, attempt: number, isCurrent?: () => boolean) {
    const current = isCurrent ?? (() => this.ownsAttempt(attempt, ws));
    if (!current()) return;
    const peerId = this.context.id;
    if (pk) {
      try {
        pk = await verify(pk, (this.context.guest ? this.context.guest.key : localStorage.getItem("key")) || RS_PK);
        if (!current()) return;
        if (pk) {
          const idpk = rendezvous.IdPk.decode(pk);
          if (idpk.id == peerId) {
            pk = idpk.pk;
          }
        }
        if (pk?.length != 32) {
          pk = undefined;
        }
      } catch (e) {
        if (!current()) return;
        console.error(e);
        pk = undefined;
      }
      if (!pk)
        console.error(
          "Handshake failed: invalid public key from rendezvous server"
        );
    }
    if (!pk) {
      // send an empty message out in case server is setting up secure and waiting for first message
      const public_key = message.PublicKey.fromPartial({});
      ws.sendMessage({ public_key });
      return;
    }
    const msg = (await ws.next()) as message.Message;
    if (!current()) return;
    let signedId: any = msg?.signed_id;
    if (!signedId) {
      console.error("Handshake failed: invalid message type");
      const public_key = message.PublicKey.fromPartial({});
      ws.sendMessage({ public_key });
      return;
    }
    try {
      signedId = await verify(signedId.id, Uint8Array.from(pk!));
      if (!current()) return;
    } catch (e) {
      if (!current()) return;
      console.error(e);
      // fall back to non-secure connection in case pk mismatch
      console.error("pk mismatch, fall back to non-secure");
      const public_key = message.PublicKey.fromPartial({});
      ws.sendMessage({ public_key });
      return;
    }
    const idpk = rendezvous.IdPk.decode(signedId);
    const id = idpk.id;
    const theirPk = idpk.pk;
    if (id != peerId) {
      console.error("Handshake failed: sign failure");
      const public_key = message.PublicKey.fromPartial({});
      ws.sendMessage({ public_key });
      return;
    }
    if (theirPk.length != 32) {
      console.error(
        "Handshake failed: invalid public box key length from peer"
      );
      const public_key = message.PublicKey.fromPartial({});
      ws.sendMessage({ public_key });
      return;
    }
    const [mySk, asymmetric_value] = genBoxKeyPair();
    const secret_key = genSecretKey();
    const symmetric_value = seal(secret_key, theirPk, mySk);
    const public_key = message.PublicKey.fromPartial({
      asymmetric_value,
      symmetric_value,
    });
    ws.sendMessage({ public_key });
    ws.setSecretKey(secret_key);
    console.log("secured");
    return true;
  }

  async msgLoop(ws: SessionTransport, attempt: number) {
    while (this.ownsAttempt(attempt, ws)) {
      const msg = (await ws.next()) as message.Message;
      if (!this.ownsAttempt(attempt, ws)) return;
      // console.log("msg", msg);
      if (msg?.hash) {
        this._hash = msg?.hash;
        if (this.context.pendingShareCredential) {
          this.context.password = credentialHash(this.context.pendingShareCredential, msg.hash.salt);
          this.context.pendingShareCredential = undefined;
        }
        if (!this.context.password)
          this.msgbox("input-password", "Password Required", "");
        this.login();
      } else if (msg?.test_delay) {
        const test_delay = msg?.test_delay;
        if (!test_delay.from_client) {
          ws.sendMessage({ test_delay });
          const presented = this.context.sink.takePresentedFrames?.();
          const presentation = this.context.sink.takePresentationMetrics?.();
          this.observeSendBuffered();
          this.context.sink.emit({ name: "quality_status", payload: this._quality.sample(
            performance.now(), test_delay.last_delay, test_delay.target_bitrate,
            presented, presentation
          ) });
        }
      } else if (msg?.login_response) {
        const r = msg?.login_response;
        if (r.error) {
          if (r.error == "Wrong Password") {
            this.context.password = undefined;
            this.msgbox(
              "re-input-password",
              r.error,
              "Do you want to enter again?"
            );
          } else {
            this.msgbox("error", "Login Error", r.error);
          }
        } else if (r.peer_info) {
          this.handlePeerInfo(r.peer_info);
        }
      } else if (msg?.peer_info) {
        // Unlike LoginResponse.peer_info, this is a partial topology update.
        // Do not repeat authentication, auto-login or credential writes.
        if (this._peerInfo) {
          this._peerInfo = { ...this._peerInfo, displays: msg.peer_info.displays,
            platform_additions: msg.peer_info.platform_additions };
          this.context.sink.emit({ name: "displays_changed", payload: msg.peer_info.displays });
        }
      } else if (msg?.video_frame) {
        this.handleVideoFrame(msg?.video_frame!);
      } else if (msg?.clipboard) {
        const cb = msg?.clipboard;
        if (cb.compress) {
          const c = await decompress(cb.content);
          if (!this.ownsAttempt(attempt, ws)) return;
          if (!c) continue;
          cb.content = c;
        }
        const text = new TextDecoder().decode(cb.content);
        try {
          this.context.sink.copyToClipboard(text, () => this.ownsAttempt(attempt, ws));
        } catch (e) {
          console.error(e);
        }
        // Dart's "clipboard" handler reads payload.content as the clipboard
        // text string (Flutter Clipboard.setData), not the raw bytes.
        this.context.sink.emit({ name: "clipboard", payload: text });
      } else if (msg?.cursor_data) {
        const cd = msg?.cursor_data;
        const c = await decompress(cd.colors);
        if (!this.ownsAttempt(attempt, ws)) return;
        if (!c) continue;
        cd.colors = c;
        this.context.sink.emit({ name: "cursor_data", payload: cd });
        /*
        let ctx = cursorCanvas.getContext("2d");
        cursorCanvas.width = cd.width;
        cursorCanvas.height = cd.height;
        let imgData = new ImageData(
          new Uint8ClampedArray(c),
          cd.width,
          cd.height
        );
        ctx?.clearRect(0, 0, cd.width, cd.height);
        ctx?.putImageData(imgData, 0, 0);
        let url = cursorCanvas.toDataURL();
        const img = document.createElement("img");
        img.src = url;
        this._cursors[cd.id] = img;
        //cursorCanvas.width /= 2.;
        //cursorCanvas.height /= 2.;
        //ctx?.drawImage(img, cursorCanvas.width, cursorCanvas.height);
        url = cursorCanvas.toDataURL();
        document.body.style.cursor =
          "url(" + url + ")" + cd.hotx + " " + cd.hoty + ", default";
        console.log(document.body.style.cursor);
        */
      } else if (msg?.cursor_id !== undefined) {
        this.context.sink.emit({ name: "cursor_id", payload: { id: msg.cursor_id! } });
      } else if (msg?.cursor_position) {
        this.context.sink.emit({ name: "cursor_position", payload: msg.cursor_position! });
      } else if (msg?.misc) {
        if (!this.handleMisc(msg?.misc)) break;
      } else if (msg?.audio_frame) {
        this.context.sink.playAudio(msg?.audio_frame.data);
      }
    }
  }

  msgbox(type_: string, title: string, text: string) {
    this.context.sink.msgbox(type_, title, text);
  }

  private selectPresentationSource(source: string) {
    if (source !== this._presentationSource) {
      // A return to OGV after another stream requires a fresh key frame.
      if (this._presentationSource === "ogv-vp9") this._ogvAwaitingKey = true;
      if (!source.startsWith("webcodecs:")) this._webcodecs?.selectCodec(null);
      this._presentationSource = source;
      this._presentationRevision++;
      this.context.sink.resetFrames?.();
      this._quality.resetPresentation?.();
    }
    return this._presentationRevision;
  }

  draw(frame: YuvFrame) {
    this.context.sink.drawFrame(frame);
  }

  close() {
    // Terminal for this attempt: the cycle creates a new Connection instead of
    // reopening this one, so a second close is a no-op.
    if (this._closed) return;
    this._closed = true;
    // A pending direct/relay race owns sockets, a peer and timers of its own;
    // the attempt bump below makes both legs' liveness checks fail.
    this.cancelRace?.();
    this.cancelRace = undefined;
    // The offer peer exists before any attempt does; release it here so a
    // close while the rendezvous response is pending cannot leak it.
    const offer = this.offerPeer;
    this.offerPeer = undefined;
    offer?.stopCandidates();
    offer?.peer.close();
    this._peerInfo = undefined;
    this._quality = new QualityMonitor();
    this._presentationSource = "";
    this._presentationRevision++;
    this.context.sink.resetFrames?.();
    this.context.sink.takePresentedFrames?.();
    this.context.sink.takePresentationMetrics?.();
    this._attempt++;
    this._ws?.close();
    this._ws = undefined;
    this._hash = undefined;
    this._videoDecoder?.close();
    this._videoDecoder = undefined;
    this._decoderGeneration++;
    this._stopWebCodecs();
    this._loginSent = false;
    // A retry starts a new session state: let it report its decode path again
    // instead of inheriting this session's logged label.
    this._decodePathLogged = false;
  }

  refresh() {
    const misc = message.Misc.fromPartial({ refresh_video: true });
    this._ws?.sendMessage({ misc });
  }

  async getTransportStats(): Promise<TransportStats | null> {
    if (this._closed) return null;
    const ws = this._ws as
      | (SessionTransport & { getTransportStats?: () => Promise<TransportStats | null> })
      | undefined;
    if (!ws || typeof ws.getTransportStats !== "function") return null;
    try {
      return await ws.getTransportStats();
    } catch {
      return null;
    }
  }

  login(password: string | undefined = undefined) {
    if (!this._ws || this._closed || !this._hash) return;
    if (password) {
      const salt = this._hash?.salt;
      let p = passwordHash(password, salt!);
      this.context.password = p;
      const challenge = this._hash?.challenge;
      p = challengeResponse(p, challenge!);
      this.msgbox("connecting", "Connecting...", "Logging in...");
      this._sendLoginMessage(p);
    } else {
      let p = this.context.password;
      if (p) {
        const challenge = this._hash?.challenge;
        p = challengeResponse(p, challenge!);
      }
      this._sendLoginMessage(p);
    }
  }

  _sendLoginMessage(password: Uint8Array | undefined = undefined) {
    const login_request = message.LoginRequest.fromPartial({
      username: this.context.id,
      my_id: "web", // to-do
      my_name: "web", // to-do
      password,
      option: this.getOptionMessage(),
      video_ack_required: true,
    });
    this._ws?.sendMessage({ login_request });
    this._loginSent = true;
  }

  getOptionMessage(): message.OptionMessage | undefined {
    let n = 0;
    const msg = message.OptionMessage.fromPartial({});
    const profile = qualityProfile(this.getImageQuality());
    const q = profile && this.getImageQualityEnum(profile.quality, true);
    const yes = message.OptionMessage_BoolOption.Yes;
    if (q != undefined) {
      msg.image_quality = q;
      n += 1;
    }
    if (profile) {
      msg.custom_fps = profile.fps;
      n += 1;
    }
    msg.show_remote_cursor = peerOptionFlag(this.context.options, "show-remote-cursor", SHOW_REMOTE_CURSOR_DEFAULT)
      ? yes : message.OptionMessage_BoolOption.No;
    n += 1;
    if (this.context.options["lock-after-session-end"]) {
      msg.lock_after_session_end = yes;
      n += 1;
    }
    if (this.context.options["privacy-mode"]) {
      msg.privacy_mode = yes;
      n += 1;
    }
    if (this.context.options["disable-audio"]) {
      msg.disable_audio = yes;
      n += 1;
    }
    if (this.context.options["disable-clipboard"]) {
      msg.disable_clipboard = yes;
      n += 1;
    }
    // Wire advertisement: LoginRequest.option.supported_decoding
    // (OptionMessage field 10). Always present: ability_vp9 is
    // guaranteed by the OGV fallback, other abilities reflect the
    // WebCodecs probe minus codecs dead this session.
    msg.supported_decoding = message.SupportedDecoding.fromPartial(this._supportedDecoding);
    n += 1;
    return n > 0 ? msg : undefined;
  }

  sendVideoReceived() {
    const misc = message.Misc.fromPartial({ video_received: true });
    this._ws?.sendMessage({ misc });
  }

  handleVideoFrame(vf: message.VideoFrame) {
    // Explicit monitor switches can be acknowledged before queued frames
    // of the previous video service have drained. A modern peer identifies
    // those frames, including monitors with identical dimensions.
    // Reuse the codec pipeline's confirmed display rather than a second
    // competing current-display field.
    if (!acceptsDisplayFrame(this._peerInfo?.version, this._display?.display ?? this._peerInfo?.current_display, vf.display)) {
      this.sendVideoReceived();
      return;
    }
    if (!this._firstFrame) {
      this.msgbox("", "", "");
      this._firstFrame = true;
    }
    // Codec carrier is the VideoFrame oneof field (regenerated types
    // have no per-frame codec field): vp9s/h264s/h265s/vp8s/av1s, all
    // EncodedVideoFrames {frames:[{data,key,pts}]}.
    // VP9 takes the legacy OGV path whenever WebCodecs VP9 is not
    // active (probe pending/unsupported/dead); OGV block unchanged.
    if (vf.vp9s && !this._webCodecsActiveFor("vp9")) {
      const presentation = this.selectPresentationSource("ogv-vp9");
      const frames = vf.vp9s.frames;
      this._quality.video("vp9", frames);
      // OGV loads asynchronously, including after a display switch. Never
      // submit to a missing/closed decoder; recover at the next key frame.
      if (!this._videoDecoder) {
        this._ogvAwaitingKey = true;
        this.sendVideoReceived();
        this._requestRefresh();
        return;
      }
      let ogvFrames = frames;
      if (this._ogvAwaitingKey) {
        // Just fell back from WebCodecs mid-stream: OGV has not seen the
        // frames WebCodecs dropped/decoded, so resync on a key frame.
        const keyIdx = frames.findIndex((f) => f.key);
        if (keyIdx < 0) {
          this.sendVideoReceived();
          this._requestRefresh();
          return;
        }
        this._ogvAwaitingKey = false;
        ogvFrames = frames.slice(keyIdx);
      }
      const dec = this._videoDecoder;
      const generation = this._decoderGeneration;
      const attempt = this._attempt;
      var tm = new Date().getTime();
      var i = 0;
      const n = ogvFrames.length;
      ogvFrames.forEach((f) => {
        dec.processFrame(f.data.slice(0).buffer, (ok: any) => {
          // Ack pending frames on the same connection even if the display
          // changed; never ack or draw callbacks from a closed attempt.
          if (attempt !== this._attempt) return;
          i++;
          if (i == n) this.sendVideoReceived();
          if (generation === this._decoderGeneration && ok && dec.frameBuffer) this._quality.decoded();
          if (generation === this._decoderGeneration && presentation === this._presentationRevision && ok && dec.frameBuffer && n == i) {
            this.draw(dec.frameBuffer);
            const now = new Date().getTime();
            var elapsed = now - tm;
            this._videoTestSpeed[1] += elapsed;
            this._videoTestSpeed[0] += 1;
            if (this._videoTestSpeed[0] >= 30) {
              console.log(
                "video decoder: " +
                  parseInt(
                    "" + this._videoTestSpeed[1] / this._videoTestSpeed[0]
                  )
              );
              this._videoTestSpeed = [0, 0];
            }
          }
        });
      });
      return;
    }
    const carriers: Array<[string, string]> = [
      ["av1s", "av1"],
      ["vp9s", "vp9"],
      ["h264s", "h264"],
      ["h265s", "h265"],
      ["vp8s", "vp8"],
    ];
    for (const [carrier, codec] of carriers) {
      const framed: any = (vf as any)[carrier];
      if (!framed) continue;
      this._quality.video(codec, framed.frames);
      if (this._webcodecs && this._webCodecsActiveFor(codec)) {
        // Ack on receipt, mirroring cortendesk's WebCodecs mode: acking
        // only on rendered output would stall the peer whenever the
        // worker drops frames (key-wait/backpressure), since those
        // outputs never arrive. decode() only enqueues, so this never
        // blocks msgLoop.
        this.selectPresentationSource("webcodecs:" + codec);
        this._usedCodecs.add(codec);
        // The decoded message is consumed here; transfer its shared frame buffer once.
        this._webcodecs.pushFrames(codec, framed.frames, true);
      } else {
        // Frame arrived in a codec the probe rejected, not yet probed,
        // or dead this session (VP9 never reaches here: OGV above).
        // Drop + ack (ack-on-receipt) + refresh; no OGV equivalent.
        this.selectPresentationSource("");
        this._warnUnsupportedCodec(codec);
        this._requestRefresh();
      }
      this.sendVideoReceived();
      return;
    }
  }

  _webCodecsActiveFor(codec: string): boolean {
    return !!this._webcodecs && !!this._probedDecoding?.[codec] && !this._deadCodecs.has(codec);
  }

  _warnUnsupportedCodec(codec: string) {
    if (this._warnedCodecs.has(codec)) return;
    this._warnedCodecs.add(codec);
    console.warn(
      "[DeskForge] dropping " + codec + " frames: codec not available via WebCodecs probe"
    );
  }

  handlePeerInfo(pi: message.PeerInfo) {
    this._peerInfo = pi;
    // A delivered application session establishes the cycle and restores the
    // full budget for a later transport loss.
    this.context.established = true;
    this.hooks.established?.();
    if (pi.displays.length == 0) {
      this.msgbox("error", "Remote Error", "No Display");
      return;
    }
    // PeerInfo establishes the session. Do not cover live controls with a
    // fixed-duration success modal; the session screen owns the viewport.
    this.context.sink.emit({ name: "peer_info", payload: pi });
    const display = pi.displays[pi.current_display];
    if (display && this._setDecoderDisplay(pi.current_display, display.width, display.height)) {
      this._refreshDecodingCapabilities();
    }
    const p = this.shouldAutoLogin();
    if (p) this.inputOsPassword(p);
    const username = this.getOption("info")?.username;
    if (username && !pi.username) pi.username = username;
    this.setOption("info", pi);
    if (this.getRemember()) {
      if (this.context.password?.length) {
        const p = this.context.password.toString();
        if (p != this.getOption("password")) {
          this.setOption("password", p);
          console.log("remember password of " + this.context.id);
        }
      }
    } else {
      this.setOption("password", undefined);
    }
  }

  shouldAutoLogin(): string {
    const l = this.getOption("lock-after-session-end");
    const a = !!this.getOption("auto-login");
    const p = this.getOption("os-password");
    if (p && l && a) {
      return p;
    }
    return "";
  }

  handleMisc(misc: message.Misc): boolean {
    if (misc.audio_format) {
      this.context.sink.initAudio(
        misc.audio_format.channels,
        misc.audio_format.sample_rate
      );
    } else if (misc.chat_message) {
      this.context.sink.emit({ name: "chat_client_mode", payload: misc.chat_message.text });
    } else if (misc.permission_info) {
      const p = misc.permission_info;
      console.info("Change permission " + p.permission + " -> " + p.enabled);
      let name;
      switch (p.permission) {
        case message.PermissionInfo_Permission.Keyboard:
          name = "keyboard";
          break;
        case message.PermissionInfo_Permission.Clipboard:
          name = "clipboard";
          break;
        case message.PermissionInfo_Permission.Audio:
          name = "audio";
          break;
        default:
          return true;
      }
      this.context.sink.emit({ name: "permission", payload: { [name]: p.enabled } });
    } else if (misc.switch_display) {
      const { display, width, height } = misc.switch_display;
      this._setDecoderDisplay(display, width, height);
      this.loadVideoDecoder();
      this.context.sink.emit({ name: "switch_display", payload: misc.switch_display });
    } else if (misc.supported_encoding) {
      if (this._peerInfo) {
        this._peerInfo = { ...this._peerInfo, encoding: misc.supported_encoding };
      }
      this.context.sink.emit({ name: "supported_encoding", payload: misc.supported_encoding });
      if (this._updateSupportedDecoding() && this._loginSent) this._sendSupportedDecodingUpdate();
    } else if (misc.close_reason) {
      this.msgbox("error", "Connection Error", misc.close_reason);
      this.close();
      return false;
    }
    return true;
  }

  getRemember(): Boolean {
    return !this.context.guest && (this.context.options["remember"] || false);
  }

  setRemember(v: Boolean) {
    this.setOption("remember", v);
  }

  getOption(name: string): any {
    return this.context.options[name];
  }

  setOption(name: string, value: any) {
    if (name === "image-quality") this.context.imageQualityOverride = undefined;
    if (value == undefined) {
      delete this.context.options[name];
    } else {
      this.context.options[name] = value;
    }
    this.context.options["tm"] = new Date().getTime();
    if (!this.context.guest) setPeer(this.context.id, this.context.options);
  }

  inputKey(
    name: string,
    down: boolean,
    press: boolean,
    alt: Boolean,
    ctrl: Boolean,
    shift: Boolean,
    command: Boolean
  ) {
    const key_event = mapKey(name, isDesktop());
    if (!key_event) return;
    if (alt && (name == "VK_MENU" || name == "RAlt")) {
      alt = false;
    }
    if (ctrl && (name == "VK_CONTROL" || name == "RControl")) {
      ctrl = false;
    }
    if (shift && (name == "VK_SHIFT" || name == "RShift")) {
      shift = false;
    }
    if (command && (name == "Meta" || name == "RWin")) {
      command = false;
    }
    key_event.down = down;
    key_event.press = press;
    key_event.modifiers = this.getMod(alt, ctrl, shift, command);
    const ws = this._ws;
    if (ws) {
      ws.sendMessage({ key_event });
      this._quality.input(performance.now(), true);
      this.observeSendBuffered();
    }
  }

  ctrlAltDel() {
    const key_event = message.KeyEvent.fromPartial({ down: true });
    if (this._peerInfo?.platform == "Windows") {
      key_event.control_key = message.ControlKey.CtrlAltDel;
    } else {
      key_event.control_key = message.ControlKey.Delete;
      key_event.modifiers = this.getMod(true, true, false, false);
    }
    this._ws?.sendMessage({ key_event });
  }

  inputString(seq: string) {
    const key_event = message.KeyEvent.fromPartial({ seq });
    const ws = this._ws;
    if (ws) {
      ws.sendMessage({ key_event });
      this._quality.input(performance.now(), true);
      this.observeSendBuffered();
    }
  }

  switchDisplay(display: number) {
    const switch_display = message.SwitchDisplay.fromPartial({ display });
    const misc = message.Misc.fromPartial({ switch_display });
    this._ws?.sendMessage({ misc });
  }

  changeDisplayResolution(display: number, width: number, height: number) {
    const change_display_resolution = message.DisplayResolution.fromPartial({
      display, resolution: { width, height },
    });
    this._ws?.sendMessage({ misc: message.Misc.fromPartial({ change_display_resolution }) });
  }

  sendChat(text: string) {
    if (!text) return;
    const chat_message = message.ChatMessage.fromPartial({ text });
    const misc = message.Misc.fromPartial({ chat_message });
    this._ws?.sendMessage({ misc });
  }

  async inputOsPassword(seq: string) {
    const ws = this._ws;
    const attempt = this._attempt;
    if (!ws || !this.ownsAttempt(attempt, ws)) return;
    this.inputMouse();
    await sleep(50);
    if (!this.ownsAttempt(attempt, ws)) return;
    this.inputMouse(0, 3, 3);
    await sleep(50);
    if (!this.ownsAttempt(attempt, ws)) return;
    this.inputMouse(1 | (1 << 3));
    this.inputMouse(2 | (1 << 3));
    await sleep(1200);
    if (!this.ownsAttempt(attempt, ws)) return;
    const key_event = message.KeyEvent.fromPartial({ press: true, seq });
    ws.sendMessage({ key_event });
  }

  lockScreen() {
    const key_event = message.KeyEvent.fromPartial({
      down: true,
      control_key: message.ControlKey.LockScreen,
    });
    this._ws?.sendMessage({ key_event });
  }

  getMod(alt: Boolean, ctrl: Boolean, shift: Boolean, command: Boolean) {
    const mod: message.ControlKey[] = [];
    if (alt) mod.push(message.ControlKey.Alt);
    if (ctrl) mod.push(message.ControlKey.Control);
    if (shift) mod.push(message.ControlKey.Shift);
    if (command) mod.push(message.ControlKey.Meta);
    return mod;
  }

  inputMouse(
    mask: number = 0,
    x: number = 0,
    y: number = 0,
    alt: Boolean = false,
    ctrl: Boolean = false,
    shift: Boolean = false,
    command: Boolean = false
  ) {
    const mouse_event = message.MouseEvent.fromPartial({
      mask,
      x,
      y,
      modifiers: this.getMod(alt, ctrl, shift, command),
    });
    const ws = this._ws;
    if (ws) {
      ws.sendMessage({ mouse_event });
      // A move-only event (mask 0) is continuous motion, not discrete input.
      this._quality.input(performance.now(), mask !== 0);
      this.observeSendBuffered();
    }
  }

  private observeSendBuffered() {
    try {
      this._quality.sendBuffered(this._ws?.bufferedAmount?.());
    } catch {
      // A missing or throwing bufferedAmount must not affect input or sampling.
    }
  }

  toggleOption(name: string) {
    const v = !peerOptionFlag(this.context.options, name, name === "show-remote-cursor" && SHOW_REMOTE_CURSOR_DEFAULT);
    const option = message.OptionMessage.fromPartial({});
    const v2 = v
      ? message.OptionMessage_BoolOption.Yes
      : message.OptionMessage_BoolOption.No;
    switch (name) {
      case "show-remote-cursor":
        option.show_remote_cursor = v2;
        break;
      case "disable-audio":
        option.disable_audio = v2;
        break;
      case "disable-clipboard":
        option.disable_clipboard = v2;
        break;
      case "lock-after-session-end":
        option.lock_after_session_end = v2;
        break;
      case "privacy-mode":
        option.privacy_mode = v2;
        break;
      case "block-input":
        option.block_input = message.OptionMessage_BoolOption.Yes;
        break;
      case "unblock-input":
        option.block_input = message.OptionMessage_BoolOption.No;
        break;
      default:
        return;
    }
    if (name.indexOf("block-input") < 0) this.setOption(name, v);
    // Keep current advertisement attached so option updates cannot be
    // misread by the host as a decoding-ability reset.
    option.supported_decoding = message.SupportedDecoding.fromPartial(this._supportedDecoding);
    const misc = message.Misc.fromPartial({ option });
    this._ws?.sendMessage({ misc });
  }

  getImageQuality() {
    return this.context.imageQualityOverride ?? this.getOption("image-quality");
  }

  getImageQualityEnum(
    value: string,
    ignoreDefault: Boolean
  ): message.ImageQuality | undefined {
    switch (value) {
      case "low":
        return message.ImageQuality.Low;
      case "best":
        return message.ImageQuality.Best;
      case "balanced":
        return ignoreDefault ? undefined : message.ImageQuality.Balanced;
      default:
        return undefined;
    }
  }

  setImageQuality(value: string, persist = true) {
    const profile = qualityProfile(value);
    if (!profile) return;
    const image_quality = this.getImageQualityEnum(profile.quality, false);
    if (image_quality == undefined) return;
    if (persist) {
      this.setOption("image-quality", value);
    } else {
      // Live-only override: never mutates context.options or localStorage.
      this.context.imageQualityOverride = value;
    }
    const option = message.OptionMessage.fromPartial({
      image_quality,
      custom_fps: profile.fps,
      supported_decoding: message.SupportedDecoding.fromPartial(this._supportedDecoding),
    });
    const misc = message.Misc.fromPartial({ option });
    this._ws?.sendMessage({ misc });
  }

  setCodecPreference(value: string) {
    if (
      value !== "auto" &&
      (!this._availableCodecs().includes(value) ||
        !peerSupportsCodec(this._peerInfo?.encoding, value))
    ) {
      return;
    }
    this.setOption("codec-preference", value);
    if (this._updateSupportedDecoding() && this._loginSent) this._sendSupportedDecodingUpdate();
  }

  _availableCodecs(): string[] {
    return CODEC_PREFERENCE.filter((codec: string) => !!this._supportedDecoding["ability_" + codec]);
  }

  _updateSupportedDecoding() {
    const previous = this._supportedDecoding;
    this._supportedDecoding = buildSupportedDecoding(
      this._probedDecoding,
      this._deadCodecs,
      this.context.options?.["codec-preference"],
      this._codecRanking,
      this._peerInfo?.encoding
    );
    this.context.sink.emit({ name: "available_codecs", payload: this._availableCodecs() });
    return previous.prefer !== this._supportedDecoding.prefer || CODEC_PREFERENCE.some(
      (codec: string) => previous["ability_" + codec] !== this._supportedDecoding["ability_" + codec]
    );
  }

  _setDecoderDisplay(display: number, width: number, height: number) {
    if (this._display?.display === display && this._display.width === width && this._display.height === height) return false;
    this._display = { display, width, height };
    this._capabilitiesCurrent = false;
    return true;
  }

  loadVideoDecoder() {
    this._presentationSource = "";
    this._presentationRevision++;
    this.context.sink.resetFrames?.();
    this._quality.resetPresentation?.();
    this._videoDecoder?.close();
    this._videoDecoder = undefined;
    this._stopWebCodecs();
    // A display switch resets decoder state, not session-wide codec
    // failures or the last advertisement while fresh probes are pending.
    this._usedCodecs = new Set();
    this._warnedCodecs = new Set();
    if (!this._probedDecoding) this._updateSupportedDecoding();
    this._webcodecsFailureLogged = false;
    // Report the new decoder generation's path afresh.
    this._decodePathLogged = false;
    this._ogvAwaitingKey = false;
    const generation = ++this._decoderGeneration;
    loadVp9((decoder: any) => {
      // A display switch may have started a newer decoder load; the old
      // OGV loader callback must not overwrite its decoder.
      if (generation !== this._decoderGeneration) {
        decoder.close();
        return;
      }
      this._videoDecoder = decoder;
      if (this._ogvAwaitingKey) this._requestRefresh();
      console.log("vp9 loaded");
      console.log(decoder);
    });
    if (this._capabilitiesCurrent) {
      // The peer can repeat SwitchDisplay during a stream restart. A
      // confirmed identical display must not trigger codec renegotiation.
      this._installWebCodecs(generation, this._probedDecoding);
      const alive = CODEC_PREFERENCE.filter((codec: string) => this._webCodecsActiveFor(codec));
      this._logDecodePath(alive.length ? "webcodecs(" + alive.join("+") + ")+ogv-vp9" : "ogv-vp9");
      return;
    }
    // On a changed display, don't configure a fresh decoder with the old
    // display's level/size. Keep the last advertisement until the new probe
    // settles; the normal frame path acknowledges pending frames and asks
    // for a key frame (VP9 can use OGV in the meantime).
    this._refreshDecodingCapabilities();
  }

  _refreshDecodingCapabilities() {
    const generation = this._decoderGeneration;
    const revision = ++this._capabilityRevision;
    probeDecoding(this._display).then(({ configs, preference }: any) => {
      if (generation !== this._decoderGeneration || revision !== this._capabilityRevision || this._closed) return;
      const previousVp9 = this._webCodecsActiveFor("vp9");
      this._capabilitiesCurrent = true;
      this._probedDecoding = configs;
      this._codecRanking = preference;
      this._installWebCodecs(generation, configs);
      if (previousVp9 && !this._webCodecsActiveFor("vp9") && this._usedCodecs.has("vp9")) {
        this._ogvAwaitingKey = true;
        this._requestRefresh();
      }
      if (this._updateSupportedDecoding() && this._loginSent) this._sendSupportedDecodingUpdate();
      // Report available decode paths, never inferred hardware status.
      this._decodePathLogged = false;
      const alive = CODEC_PREFERENCE.filter((codec: string) => this._webCodecsActiveFor(codec));
      this._logDecodePath(alive.length ? "webcodecs(" + alive.join("+") + ")+ogv-vp9" : "ogv-vp9");
    });
  }

  _installWebCodecs(generation: number, configs: any) {
    const wanted = CODEC_PREFERENCE.filter((codec: string) => configs[codec] && !this._deadCodecs.has(codec));
    if (!wanted.length) {
      this._stopWebCodecs();
      return;
    }
    const codecs: any = {};
    for (const codec of wanted) codecs[codec] = configs[codec];
    try {
      if (this._webcodecs) {
        this._webcodecs.setConfigs(codecs);
        return;
      }
      const pipeline = new WebCodecsPipeline({
        onYuvFrame: (frame: YuvFrame, codec: string) => {
          if (generation === this._decoderGeneration && this._presentationSource === "webcodecs:" + codec) this.draw(frame);
        },
        onNativeFrame: (frame: NativeFrame, codec: string) =>
          generation !== this._decoderGeneration || this._presentationSource !== "webcodecs:" + codec ||
          (this.context.sink.drawNativeFrame?.(frame) ?? false),
        onDecoded: (count: number) => {
          if (generation === this._decoderGeneration) this._quality.decoded(count);
        },
        onDecodeTelemetry: (queueSize?: number, dropped?: number, coalesced?: number) => {
          if (generation !== this._decoderGeneration) return;
          if (typeof queueSize === "number") this._quality.decodeQueueSize(queueSize);
          if (typeof dropped === "number" && dropped > 0) this._quality.dropped(dropped);
          if (typeof coalesced === "number") this._quality.workerCoalesced(coalesced);
        },
        onMainCoalesced: (count: number) => {
          if (generation === this._decoderGeneration) this._quality.mainCoalesced(count);
        },
        onPresentationWait: (ms: number) => {
          if (generation === this._decoderGeneration) this._quality.rafWait(ms);
        },
        onPresentationPath: (path: string) => {
          if (generation === this._decoderGeneration) this._quality.presentationPath(path);
        },
        onFramePresented: (at: number) => {
          if (generation === this._decoderGeneration) this._quality.framePresented(at);
        },
        onNeedKey: (_codec: string) => {
          if (generation === this._decoderGeneration) this._requestRefresh();
        },
        onError: (codec: string, err: any) => {
          if (generation === this._decoderGeneration) this._onCodecDead(codec, err);
        },
      });
      this._webcodecs = pipeline;
      pipeline.start(codecs);
    } catch (e) {
      this._onCodecDead("unknown", e);
    }
  }

  _sendSupportedDecodingUpdate() {
    try {
      const option = message.OptionMessage.fromPartial({
        supported_decoding: message.SupportedDecoding.fromPartial(this._supportedDecoding),
      });
      const misc = message.Misc.fromPartial({ option });
      this._ws?.sendMessage({ misc });
    } catch {
      // socket going away; next login re-advertises
    }
  }

  _logDecodePath(path: string) {
    if (this._decodePathLogged) return;
    this._decodePathLogged = true;
    console.info("[DeskForge] video decode path: " + path);
    this.context.sink.onDecodePath?.(toDecodePath(path));
  }

  _stopWebCodecs() {
    try {
      this._webcodecs?.close();
    } catch {
      // worker already gone
    }
    this._webcodecs = undefined;
  }

  // Fallback matrix per codec (fatal decoder error):
  //   vp9  -> OGV software decode (key-resync if it had consumed frames)
  //   else -> codec dead for this session: drop its frames + refresh +
  //           re-advertise without it (no OGV equivalent exists)
  // 'unknown' (worker-level failure): WebCodecs is unavailable for this
  // connection, including codecs whose capability probes are still pending.
  //
  // Recovery path for non-VP9 codecs: this client can only mark the codec
  // dead, ask for a refresh and re-advertise supported_decoding
  // (Misc{option}). Whether the session actually recovers is host
  // behavior: it depends on the host honoring that re-advertisement and
  // switching to a codec this client still advertises (or VP9, which
  // always has the OGV fallback). The client cannot force that switch.
  _onCodecDead(codec: string, err: any) {
    const targets = codec === "unknown" ? CODEC_PREFERENCE : [codec];
    let newlyDead = false;
    for (const c of targets) {
      if (!this._deadCodecs.has(c)) newlyDead = true;
      this._deadCodecs.add(c);
    }
    // Per-codec death keeps the worker for surviving codecs (the
    // worker tears down only that decoder); worker-level failure ends it.
    if (codec === "unknown") {
      this._stopWebCodecs();
    }
    if (!this._webcodecsFailureLogged) {
      this._webcodecsFailureLogged = true;
      console.warn(
        "[DeskForge] WebCodecs " + targets.join("+") + " decode failed (" +
          String((err && err.message) || err) +
          "); vp9 falls back to OGV, other dead codecs are dropped with re-advertisement"
      );
    }
    if (!newlyDead) return;
    if (targets.some((c: string) => this._presentationSource === "webcodecs:" + c)) {
      this.selectPresentationSource("");
    }
    // VP9 resync only if WebCodecs VP9 actually consumed frames: a
    // failure before the first frame leaves OGV pristine, and a
    // refresh this early could hit the rendezvous socket.
    if (targets.includes("vp9") && this._usedCodecs.has("vp9")) {
      this._ogvAwaitingKey = true;
    }
    if (targets.some((c: string) => this._usedCodecs.has(c))) {
      this._requestRefresh();
    }
    if (this._updateSupportedDecoding() && this._loginSent) this._sendSupportedDecodingUpdate();
    // A codec leaving the WebCodecs set changes the effective path (VP9
    // death leaves OGV only, another codec leaves the rest alive):
    // re-report it so the display tracks the session instead of keeping
    // the path logged at start.
    this._decodePathLogged = false;
    const alive = CODEC_PREFERENCE.filter(
      (c: string) =>
        !!this._webcodecs && this._probedDecoding?.[c] && !this._deadCodecs.has(c)
    );
    this._logDecodePath(
      alive.length > 0 ? "webcodecs(" + alive.join("+") + ")+ogv-vp9" : "ogv-vp9"
    );
  }

  _requestRefresh() {
    const now = Date.now();
    if (now - this._lastRefreshMs < 1000) return;
    this._lastRefreshMs = now;
    try {
      this.refresh();
    } catch {
      // socket going away; the next key wait retries
    }
  }
}

// Server config is loaded from api-server in localStorage

function getDefaultUri(isRelay: Boolean = false): string {
  // Use custom-rendezvous-server, then rendezvous-server, then api-server host
  const host = localStorage.getItem("custom-rendezvous-server") 
    || localStorage.getItem("rendezvous-server") 
    || HOST;
  return getrUriFromRs(host, isRelay);
}
/*
function isHttps() {
  return window.location.protocol === "https:"
}

function domain(uri: string) {
    return uri.indexOf(":") > 0 ? uri.split(":")[0] : uri
}*/

// hbbr pairs relay legs by uuid and accepts [A-Za-z0-9_-]{1,128}. The web
// client can run on plain http (LAN), where crypto.randomUUID is unavailable;
// getRandomValues exists in every context.
function relayRequestUuid(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("");
}

function getrUriFromRs(
  uri: string,
  isRelay: Boolean = false,
  roffset: number = 0
): string {
  // Opt-in single-node gateway: use the same origin as the web client.
  if (window.deskforgeWsProxy) {
    return SCHEMA + location.host + "/ws/" + (isRelay ? "relay" : "id");
  }
  // Split host and optional port without the URL parser: a bare IPv6 literal
  // is not a valid URL authority. A bracketed literal keeps its brackets, and
  // several unbracketed colons mean an IPv6 address, never a host:port pair.
  let host = uri;
  let port = 0;
  let hasPort = false;
  const bracket = uri.indexOf("]");
  if (uri.startsWith("[") && bracket > 0) {
    host = uri.slice(0, bracket + 1);
    const tail = uri.slice(bracket + 1);
    if (tail.startsWith(":")) {
      hasPort = true;
      port = parseInt(tail.slice(1));
    }
  } else {
    const colon = uri.indexOf(":");
    if (colon > 0 && colon === uri.lastIndexOf(":")) {
      host = uri.slice(0, colon);
      hasPort = true;
      port = parseInt(uri.slice(colon + 1));
    } else if (colon >= 0 && colon !== uri.lastIndexOf(":")) {
      host = "[" + uri + "]";
    }
  }
  if (!hasPort) {
    uri = host + ":" + (PORT + (isRelay ? 3 : 2));
  } else {
    uri = host + ":" + (port + (isRelay ? roffset || 3 : 2));
  }
  return SCHEMA + uri;
}

