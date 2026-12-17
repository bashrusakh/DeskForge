"""Exercise the browser WebRTC wire contract with two real local peers."""
import functools
import http.server
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading

from playwright.sync_api import sync_playwright


EXCHANGE = """async () => {
  const {createWebRtcOfferer, encodeWebRtcEndpoint, decodeWebRtcEndpoint} = await import('/webrtc.js');
  const {peer, channel} = createWebRtcOfferer({iceServers: []});
  const answerer = new RTCPeerConnection({iceServers: []});
  const assert = (ok, message) => {if (!ok) throw Error(message)};
  const gathered = pc => pc.iceGatheringState === 'complete' ? Promise.resolve() :
    new Promise(resolve => pc.addEventListener('icegatheringstatechange', () => {
      if (pc.iceGatheringState === 'complete') resolve();
    }));
  const opened = dc => dc.readyState === 'open' ? Promise.resolve() :
    new Promise(resolve => dc.addEventListener('open', resolve, {once:true}));
  const received = dc => new Promise(resolve => dc.addEventListener('message',
    e => resolve(Array.from(new Uint8Array(e.data))), {once:true}));
  const exchange = async () => {
    const incoming = new Promise(resolve => answerer.addEventListener('datachannel', e => {
      e.channel.binaryType = 'arraybuffer';
      resolve(e.channel);
    }, {once:true}));
    await peer.setLocalDescription(await peer.createOffer());
    await gathered(peer);
    const offer = decodeWebRtcEndpoint(
      encodeWebRtcEndpoint(peer.localDescription, peer.getConfiguration().iceTransportPolicy), 'offer');
    assert(offer.declaresAllIce && offer.description.sdp === peer.localDescription.sdp, 'offer envelope');
    await answerer.setRemoteDescription(offer.description);
    await answerer.setLocalDescription(await answerer.createAnswer());
    await gathered(answerer);
    await peer.setRemoteDescription(decodeWebRtcEndpoint(
      encodeWebRtcEndpoint(answerer.localDescription, answerer.getConfiguration().iceTransportPolicy),
      'answer').description);
    const remote = await incoming;
    await Promise.all([opened(channel), opened(remote)]);
    for (const dc of [channel, remote]) {
      assert(dc.label === 'bootstrap' && dc.ordered && !dc.negotiated &&
        dc.maxRetransmits === null && dc.maxPacketLifeTime === null &&
        dc.binaryType === 'arraybuffer', 'channel contract');
    }
    const a = received(remote);
    channel.send(Uint8Array.of(0,255,42));
    assert(JSON.stringify(await a) === '[0,255,42]', 'forward data');
    const b = received(channel);
    remote.send(Uint8Array.of(7,8,9));
    assert(JSON.stringify(await b) === '[7,8,9]', 'reverse data');
    return 'PASS: offer/answer, ordered reliable bootstrap and bidirectional binary data';
  };
  let timer;
  try {
    return await Promise.race([exchange(),
      new Promise((_, reject) => {timer = setTimeout(() => reject(Error('WebRTC timeout')), 15000)})]);
  } finally {
    clearTimeout(timer);
    peer.close();
    answerer.close();
  }
}"""


if __name__ == "__main__":
    root = Path(__file__).resolve().parents[1]
    with tempfile.TemporaryDirectory() as output:
        subprocess.run([
            str(root / "web-client-ui/node_modules/.bin/tsc"),
            "--strict", "--target", "ES2020", "--module", "ESNext", "--outDir", output,
            str(root / "api/resources/web/js/src/webrtc.ts"),
        ], check=True, cwd=root)
        Path(output, "index.html").write_text("<!doctype html><title>WebRTC test</title>")
        handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=output)
        with http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
            threading.Thread(target=server.serve_forever, daemon=True).start()
            try:
                with sync_playwright() as p:
                    channel = os.getenv("DESKFORGE_TEST_BROWSER_CHANNEL") or (
                        "chrome" if shutil.which("google-chrome") else None
                    )
                    browser = p.chromium.launch(channel=channel)
                    try:
                        page = browser.new_page()
                        page.goto(f"http://127.0.0.1:{server.server_port}/", timeout=15000)
                        print(page.evaluate(EXCHANGE), flush=True)
                    finally:
                        browser.close()
            finally:
                server.shutdown()
