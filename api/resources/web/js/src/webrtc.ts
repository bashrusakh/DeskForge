// RustDesk 1.5.5 / hbb_common 4aa4ed26: webrtc:// + standard Base64 UTF-8 JSON.
const PREFIX = "webrtc://";
type EndpointType = "offer" | "answer";

export function encodeWebRtcEndpoint(
  description: RTCSessionDescriptionInit,
  icePolicy: RTCIceTransportPolicy,
): string {
  const { type, sdp } = description;
  if ((type !== "offer" && type !== "answer") || !sdp) {
    throw new Error("Invalid WebRTC description");
  }
  const json = JSON.stringify({ type, sdp, ...(icePolicy === "all" ? { ice_policy: "all" } : {}) });
  let binary = "";
  for (const byte of new TextEncoder().encode(json)) binary += String.fromCharCode(byte);
  return PREFIX + btoa(binary);
}

export function decodeWebRtcEndpoint(endpoint: string, expectedType: EndpointType): {
  description: RTCSessionDescriptionInit;
  declaresAllIce: boolean;
} {
  if (!endpoint.startsWith(PREFIX)) throw new Error("Invalid WebRTC endpoint prefix");
  const encoded = endpoint.slice(PREFIX.length);
  const binary = atob(encoded);
  if (btoa(binary) !== encoded) throw new Error("Invalid WebRTC endpoint Base64");
  const bytes = Uint8Array.from(binary, char => char.charCodeAt(0));
  const value: unknown = JSON.parse(new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes));
  if (!value || typeof value !== "object" || !("type" in value) || value.type !== expectedType ||
      !("sdp" in value) || typeof value.sdp !== "string" || !value.sdp) {
    throw new Error("Invalid WebRTC description");
  }
  return {
    description: { type: expectedType, sdp: value.sdp },
    // A peer declaration describes its offer; it does not authorize local ICE policy.
    declaresAllIce: "ice_policy" in value && value.ice_policy === "all",
  };
}

export function createWebRtcOfferer(configuration: RTCConfiguration = {}): {
  peer: RTCPeerConnection;
  channel: RTCDataChannel;
} {
  const peer = new RTCPeerConnection(configuration);
  try {
    const channel = peer.createDataChannel("bootstrap", { ordered: true });
    channel.binaryType = "arraybuffer";
    return { peer, channel };
  } catch (error) {
    peer.close();
    throw error;
  }
}
