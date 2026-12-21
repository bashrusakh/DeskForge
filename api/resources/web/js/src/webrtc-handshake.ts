import { genBoxKeyPair, genSecretKey, seal, verify } from "./crypto";
import { Message, PublicKey } from "./message";
import { IdPk } from "./rendezvous";

export class WebRtcIdentityError extends Error {}
// The DTLS transport is not available yet or at all; this says nothing about
// the peer's identity, so callers must treat it as a network failure.
export class WebRtcTransportError extends Error {}

// RustDesk 1.5.5 signs the peer identity and the SHA-256 SDP fingerprint.
// Verify the fingerprint of the actual SCTP/DTLS peer certificate, rather
// than trusting signaling data or a caller-provided SDP fingerprint.
export async function createWebRtcKeyReply(
  peer: RTCPeerConnection,
  peerId: string,
  serverKey: Uint8Array | string,
  signedPeerKey: Uint8Array,
  firstMessage: Uint8Array,
): Promise<Uint8Array> {
  try {
    const dtls = peer.sctp?.transport;
    if (dtls?.state !== "connected") throw new WebRtcTransportError("WebRTC DTLS is not connected");
    const certificate = dtls.getRemoteCertificates()[0];
    if (!certificate?.byteLength) throw new WebRtcIdentityError("WebRTC peer certificate unavailable");

    const trusted = IdPk.decode(await verify(signedPeerKey, serverKey));
    if (!peerId || trusted.id !== peerId || trusted.pk.length !== 32) {
      throw new WebRtcIdentityError("Invalid rendezvous device identity");
    }
    const signedId = Message.decode(firstMessage).signed_id;
    if (!signedId?.id.length) throw new WebRtcIdentityError("Missing WebRTC signed identity");
    const identity = IdPk.decode(await verify(signedId.id, trusted.pk));
    if (identity.id !== peerId || identity.pk.length !== 32) {
      throw new WebRtcIdentityError("Invalid WebRTC device identity");
    }
    const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", certificate));
    const fingerprint = "sha-256 " + Array.from(digest, b => b.toString(16).padStart(2, "0")).join(":");
    if (identity.dtls_fingerprint.toLowerCase() !== fingerprint) {
      throw new WebRtcIdentityError("WebRTC DTLS fingerprint does not match signed identity");
    }
    if (peer.sctp?.transport !== dtls || dtls.state !== "connected") {
      throw new WebRtcIdentityError("WebRTC DTLS transport changed during identity verification");
    }

    // The native host expects the original box-encrypted key reply (version
    // 0). DTLS encrypts this stream; never install a separate SecretBox key.
    const [privateKey, asymmetric_value] = genBoxKeyPair();
    const secretKey = genSecretKey();
    try {
      return Message.encode(Message.fromPartial({
        public_key: PublicKey.fromPartial({
          asymmetric_value,
          symmetric_value: seal(secretKey, identity.pk, privateKey),
          kx_version: 0,
        }),
      })).finish();
    } finally {
      privateKey.fill(0);
      secretKey.fill(0);
    }
  } catch (error) {
    if (error instanceof WebRtcIdentityError || error instanceof WebRtcTransportError) throw error;
    throw new WebRtcIdentityError("WebRTC identity verification or key exchange failed");
  }
}
