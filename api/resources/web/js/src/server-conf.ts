// Server-config fetch/merge used by the Vue shell. Newly discovered peers are
// merged in place; the shell does not reload the page.
import { base64ToDecimalString, getPeers, savePeers } from "./peers-store";

let fetching = false;

export function fetchServerConf(token: string, apiBase: string): void {
  if (fetching) {
    return;
  }
  fetching = true;
  fetch(apiBase + "/api/server-config", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      Authorization: "Bearer " + token,
    },
  })
    .then((res) => res.json())
    .then((res: any) => {
      fetching = false;
      if (res.code !== 0) return;
      if (!localStorage.getItem("custom-rendezvous-server") || !localStorage.getItem("key")) {
        localStorage.setItem("custom-rendezvous-server", res.data.id_server);
        localStorage.setItem("key", res.data.key);
      }
      if (!res.data.peers) return;
      const peers = getPeers();
      Object.keys(res.data.peers).forEach((k) => {
        if (!peers[k]) {
          peers[k] = res.data.peers[k];
        } else {
          peers[k].info = res.data.peers[k].info;
        }
        const peer = peers[k];
        if (peer.info && peer.info.hash && !peer.password) {
          peer.password = base64ToDecimalString(peer.info.hash);
          peer.remember = true;
        }
      });
      savePeers(peers);
    })
    .catch((_) => {
      fetching = false;
    });
}
