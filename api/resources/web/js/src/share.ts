// Share-token exchange used by the web client's share-link bootstrap.
import { PeerEntry, base64ToDecimalString, getPeers, savePeers } from "./peers-store";

// Peer credentials produced by a successful share-token exchange. The same
// values are persisted to localStorage before this is returned.
export interface SharedPeer {
  idServer: string;
  key: string;
  peer: PeerEntry;
}

// Exchange a share token for peer credentials and persist them exactly like
// the old inline ljw.js flow: server/key/remote-id plus the peer record, with
// tmppwd converted from base64 to the decimal-string password form.
// Returns null on any failure (network error, non-JSON response or API
// error code) instead of silently pretending the exchange happened; a
// successful result is always fully written first.
export async function exchangeShareToken(
  token: string,
  apiBase: string
): Promise<SharedPeer | null> {
  let data: any;
  try {
    const res = await fetch(apiBase + "/api/shared-peer", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ share_token: token }),
    });
    data = await res.json();
  } catch (e) {
    console.warn("[DeskForge] share token exchange failed", e);
    return null;
  }
  if (!data || data.code !== 0 || !data.data || !data.data.peer || !data.data.peer.info) {
    console.warn("[DeskForge] share token rejected", data);
    return null;
  }
  const idServer: string = data.data.id_server;
  const key: string = data.data.key;
  const peer: PeerEntry = data.data.peer;
  localStorage.setItem("custom-rendezvous-server", idServer);
  localStorage.setItem("key", key);
  localStorage.setItem("remote-id", peer.info!.id);
  peer.tmppwd = base64ToDecimalString(peer.tmppwd);
  const peers = getPeers();
  peers[peer.info!.id] = peer;
  savePeers(peers);
  return { idServer, key, peer };
}
