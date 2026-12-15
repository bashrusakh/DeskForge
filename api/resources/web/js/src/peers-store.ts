// Peer records persisted by the Dart page under localStorage "peers".
//
// Shape is the Dart bridge's: each peer is a Connection option map
// ({tm, info, password, remember, ...}). Passwords are stored as the
// decimal string of the password bytes ("12,34,...", i.e.
// Uint8Array.prototype.toString()), never as base64.

export interface PeerInfoLike {
  hash?: string;
  [key: string]: any;
}

export interface PeerEntry {
  tm?: number;
  info?: PeerInfoLike;
  password?: string;
  remember?: boolean;
  [key: string]: any;
}

export type PeerStore = Record<string, PeerEntry>;

const PEERS_KEY = "peers";

export function getPeers(): PeerStore {
  try {
    return JSON.parse(localStorage.getItem(PEERS_KEY) as string) || {};
  } catch (e) {
    return {};
  }
}

export function savePeers(peers: PeerStore): void {
  try {
    localStorage.setItem(PEERS_KEY, JSON.stringify(peers));
  } catch (e) {
    // Private mode / quota: persistence is best effort, the in-memory peer
    // map stays usable. Mirrors the guarded read above.
  }
}

export function setPeer(id: string, peer: PeerEntry): void {
  const peers = getPeers();
  peers[id] = peer;
  savePeers(peers);
}

export function setPeerOption(id: string, name: string, value: any): void {
  const peers = getPeers();
  if (!peers[id]) peers[id] = {};
  peers[id][name] = value;
  savePeers(peers);
}

export function removePeer(id: string): void {
  const peers = getPeers();
  delete peers[id];
  savePeers(peers);
}

// Decode a base64 password hash into the decimal byte string stored in peer
// records, matching the old stringToUint8Array(...).toString() flow.
export function base64ToDecimalString(hash: string): string {
  const binary = window.atob(hash);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes.toString();
}
