// Server-config fetch/merge used by the Dart page (ljw.js) and, later, the
// Vue shell. The caller decides whether newly discovered peers reload the
// page: the Dart page keeps its historical location.reload(), the Vue shell
// can merge in place.
import { base64ToDecimalString, getPeers, savePeers } from "./peers-store";

export interface ServerConfOptions {
  reloadOnNewPeers: boolean;
}

let fetching = false;

export function fetchServerConf(token: string, apiBase: string, options: ServerConfOptions): void {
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
      let needUpdate = false;
      Object.keys(res.data.peers).forEach((k) => {
        if (!peers[k]) {
          peers[k] = res.data.peers[k];
          needUpdate = true;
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
      if (needUpdate && options.reloadOnNewPeers) {
        window.location.reload();
      }
    })
    .catch((_) => {
      fetching = false;
    });
}
