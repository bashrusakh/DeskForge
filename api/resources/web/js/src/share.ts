// Share exchange returns session-scoped credentials, never persisted peer options.
import { nativeClient } from "@deskforge/api-client/runtime/api-client";
import type { PeerEntry } from "./peers-store";

export type ShareCredential =
  | { kind: "password"; value: string }
  | { kind: "hash"; value: Uint8Array };

export interface SharedPeer {
  idServer: string;
  key: string;
  peer: PeerEntry & { info: { id: string; [key: string]: any } };
  credential: ShareCredential;
}

// Separate wire fields are deliberately exclusive. Legacy tmppwd remains
// Base64 of the salted hash; new device_password is the exact password string.
export async function exchangeShareToken(
  token: string,
  apiBase: string
): Promise<SharedPeer | null> {
  try {
    const { data: envelope, response } = await nativeClient({
      baseUrl: apiBase + "/api",
      fetch: globalThis.fetch.bind(globalThis),
    }).POST("/shared-peer", { body: { share_token: token } });
    if (!response.ok) return null;
    const data: any = envelope?.data;
    const wire = data?.peer;
    if (envelope?.code !== 0 || typeof data?.id_server !== "string" ||
        typeof data?.key !== "string" || typeof wire?.info?.id !== "string" ||
        !wire.info.id) return null;
    let credential: ShareCredential;
    if (typeof wire.device_password === "string" && wire.device_password.length &&
        (wire.tmppwd === "" || wire.tmppwd === undefined)) {
      credential = { kind: "password", value: wire.device_password };
    } else if (wire.device_password === undefined && typeof wire.tmppwd === "string") {
      const bytes = Uint8Array.from(atob(wire.tmppwd), c => c.charCodeAt(0));
      if (bytes.length !== 32) return null;
      credential = { kind: "hash", value: bytes };
    } else {
      return null;
    }
    const peer = { info: wire.info, tm: wire.tm, "view-style": wire["view-style"] };
    return { idServer: data.id_server, key: data.key, peer, credential };
  } catch {
    return null;
  }
}
