"""Exercise the browser WebRTC wire contract with two real local peers."""
import functools
import http.server
import json
import os
from pathlib import Path
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading

from playwright.sync_api import sync_playwright


EXCHANGE = """async (mode) => {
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
    if (mode === 'session') {
      const {checkBrowserSession} = await import('/webrtc-handshake-fixtures.mjs');
      const fingerprint = answerer.localDescription.sdp.split(/\\r?\\n/)
        .find(line => line.startsWith('a=fingerprint:'))?.slice('a=fingerprint:'.length);
      assert(fingerprint, 'native SDP fingerprint missing');
      return await checkBrowserSession(peer, channel, remote, fingerprint);
    }
    if (mode) {
      // The base has no framing implementation. Compare identical wire messages
      // against an explicitly unpaced DataChannel reference, not historical code.
      const {WebRtcStream} = await import('/webrtc-stream.js');
      const count = 8, size = 480001, total = count * size;
      const inputs = Array.from({length: count}, (_, n) =>
        Uint8Array.from({length: size}, (_, i) => (i+n)%251));
      let delivered = 0, peakBuffered = 0, resolveDelivery, rejectDelivery;
      const delivery = new Promise((resolve,reject) => {
        resolveDelivery = resolve; rejectDelivery = reject;
      });
      const receiver = new WebRtcStream(answerer, remote, total, bytes => {
        const input = inputs[delivered++];
        assert(input && bytes.length === input.length &&
          bytes.every((byte,i) => byte === input[i]), 'benchmark payload/order');
        if (delivered === count) resolveDelivery();
      }, rejectDelivery);
      const send = channel.send.bind(channel);
      channel.send = bytes => {send(bytes); peakBuffered = Math.max(peakBuffered, channel.bufferedAmount)};
      const stats = async () => {
        const report = await peer.getStats();
        const dc = [...report.values()].find(s => s.type === 'data-channel' && s.dataChannelIdentifier === channel.id);
        const transport = [...report.values()].find(s => s.type === 'transport' && s.selectedCandidatePairId);
        const pair = transport && report.get(transport.selectedCandidatePairId);
        return {channelBytes:dc?.bytesSent ?? null, messages:dc?.messagesSent ?? null,
          pairId:pair?.id, iceBytes:pair?.bytesSent ?? null, icePackets:pair?.packetsSent ?? null};
      };
      const before = await stats();
      const sender = mode === 'bounded' ?
        new WebRtcStream(peer, channel, total, () => {}, rejectDelivery) : null;
      const start = performance.now();
      if (sender) {
        await Promise.all([delivery, ...inputs.map(bytes => sender.send(bytes))]);
      } else {
        const limit = Math.min(60000, Math.floor(peer.sctp.maxMessageSize)-1);
        for (const bytes of inputs) for (let offset=0; offset<bytes.length;) {
          const end = Math.min(bytes.length, offset+limit);
          const fragment = new Uint8Array(end-offset+1);
          fragment[0] = end === bytes.length ? 0 : 1;
          fragment.set(bytes.subarray(offset,end),1);
          channel.send(fragment);
          offset = end;
        }
        await delivery;
      }
      const elapsedMs = performance.now()-start;
      // Stats may be cached; read after transfer, outside elapsed time.
      await new Promise(resolve => setTimeout(resolve, 100));
      const after = await stats();
      const delta = key => before[key] === null || after[key] === null ? null : after[key]-before[key];
      const frames = count * Math.ceil(size/Math.min(60000, Math.floor(peer.sctp.maxMessageSize)-1));
      assert(delivered === count, 'complete benchmark workload');
      assert(!sender || peakBuffered <= 256*1024, 'bounded native send queue');
      const channelBytes = delta('channelBytes'), messages = delta('messages');
      assert(channelBytes === null || channelBytes === total+frames, 'benchmark channel byte count');
      assert(messages === null || messages === frames, 'benchmark channel frame count');
      const result = {mode, payloadBytes:total, elapsedMs, mibPerSecond:total/1048576/(elapsedMs/1000),
        peakBuffered, channelBytes, messages,
        iceBytes:before.pairId === after.pairId ? delta('iceBytes') : null,
        icePackets:before.pairId === after.pairId ? delta('icePackets') : null};
      sender?.close();
      receiver.close();
      return result;
    }
    const {checkBrowserHandshake} = await import('/webrtc-handshake-fixtures.mjs');
    const fp = answerer.localDescription.sdp.split(/\\r?\\n/)
      .find(line => line.startsWith('a=fingerprint:'))?.slice('a=fingerprint:'.length);
    assert(fp, 'native SDP fingerprint missing');
    await checkBrowserHandshake(peer, fp);
    console.log('PASS: signed device identity bound to actual DTLS certificate');
    const a = received(remote);
    channel.send(Uint8Array.of(0,255,42));
    assert(JSON.stringify(await a) === '[0,255,42]', 'forward data');
    const b = received(channel);
    remote.send(Uint8Array.of(7,8,9));
    assert(JSON.stringify(await b) === '[7,8,9]', 'reverse data');
    const {WebRtcStream} = await import('/webrtc-stream.js');
    const data = Uint8Array.from({length: 480001}, (_, i) => i % 251);
    const incomingMessages = [];
    let completeReceive, failReceive;
    const inbound = new Promise((resolve, reject) => {completeReceive = resolve; failReceive = reject});
    const stream = new WebRtcStream(peer, channel, 1000000, bytes => {
      incomingMessages.push(Array.from(bytes));
      if (incomingMessages.length === 2) completeReceive();
    }, failReceive);
    const frames = [];
    const outbound = new Promise(resolve => remote.addEventListener('message', e => {
      frames.push(new Uint8Array(e.data));
      if (frames.filter(frame => frame[0] === 0).length === 2) resolve();
    }));
    let settled = false;
    const first = stream.send(data).then(() => {settled = true});
    const second = stream.send(Uint8Array.of(255,254));
    await Promise.resolve();
    assert(!settled && channel.bufferedAmount <= 256*1024, 'native buffer backpressure');
    await Promise.all([first, second, outbound]);
    let offset = 0;
    for (const frame of frames.slice(0,-1)) {
      assert(frame.length <= 60001, 'fragment size');
      assert(frame[0] === (offset+frame.length-1 === data.length ? 0 : 1), 'fragment marker');
      assert(frame.subarray(1).every((byte,i) => byte === data[offset+i]), 'fragment payload');
      offset += frame.length-1;
    }
    assert(offset === data.length && JSON.stringify(Array.from(frames.at(-1))) === '[0,255,254]', 'serialized messages');
    remote.send(Uint8Array.of(1,10,11));
    remote.send(Uint8Array.of(0,12,13));
    remote.send(Uint8Array.of(0));
    await inbound;
    assert(JSON.stringify(incomingMessages) === '[[10,11,12,13],[]]', 'native wire reassembly');
    stream.close();
    return 'PASS: offer/answer, ordered reliable bootstrap, framing and native backpressure';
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


SELECT = """async (scenario) => {
  const {PREFER_DIRECT_WINDOW_MS, raceDirectRelay, waitForVerifiedDirect} = await import('/webrtc-select.js');
  const {createWebRtcOfferer} = await import('/webrtc.js');
  const assert = (ok, message) => {if (!ok) throw Error(message)};
  const gathered = pc => pc.iceGatheringState === 'complete' ? Promise.resolve() :
    new Promise(resolve => pc.addEventListener('icegatheringstatechange', () => {
      if (pc.iceGatheringState === 'complete') resolve();
    }));
  const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
  // A relay leg that is ready immediately and keeps "writing" until cancelled:
  // any write dated after cancel() is a leak the trial reports.
  const relayAttempt = () => {
    const relay = {cancelledAt: 0, sends: [], promise: Promise.resolve('relay'),
      cancel() { relay.cancelledAt = performance.now() }};
    const pump = (async () => {
      while (!relay.cancelledAt) {
        await wait(1);
        if (!relay.cancelledAt) relay.sends.push(performance.now());
      }
    })();
    return {relay, pump};
  };
  if (scenario === 'direct') {
    // Real local offer/answer pair and real ICE verification; only the relay
    // leg is fake. Direct must win inside the preference window.
    const {peer} = createWebRtcOfferer({iceServers: []});
    const answerer = new RTCPeerConnection({iceServers: []});
    const incoming = new Promise(resolve => answerer.addEventListener('datachannel',
      e => resolve(e.channel), {once: true}));
    try {
      await peer.setLocalDescription(await peer.createOffer());
      await gathered(peer);
      await answerer.setRemoteDescription(peer.localDescription);
      await answerer.setLocalDescription(await answerer.createAnswer());
      await gathered(answerer);
      await peer.setRemoteDescription(answerer.localDescription);
      void incoming;
      const {relay, pump} = relayAttempt();
      const direct = {promise: waitForVerifiedDirect(peer, 15000), cancel() { peer.close() }};
      const start = performance.now();
      const result = await raceDirectRelay(direct, relay);
      const elapsedMs = performance.now() - start;
      assert(result.winner === 'direct', 'direct did not win: ' + result.winner);
      await wait(20);
      const postCancelSends = relay.sends.filter(at => at > relay.cancelledAt).length;
      assert(postCancelSends === 0, 'relay wrote after cancel');
      await pump;
      return {scenario, elapsedMs, postCancelSends};
    } finally {
      peer.close();
      answerer.close();
    }
  }
  // No answer is ever applied, so direct stays unverified: the relay result is
  // held for the production preference window and then must win, closing the
  // direct peer. The direct deadline only has to outlast that window.
  const peer = new RTCPeerConnection({iceServers: []});
  try {
    const {relay, pump} = relayAttempt();
    const direct = {promise: waitForVerifiedDirect(peer, 15000), cancel() { peer.close() }};
    const start = performance.now();
    const result = await raceDirectRelay(direct, relay);
    const elapsedMs = performance.now() - start;
    assert(result.winner === 'relay', 'relay did not win: ' + result.winner);
    assert(elapsedMs >= PREFER_DIRECT_WINDOW_MS, 'relay was not held for the preference window');
    assert(peer.connectionState === 'closed', 'losing direct peer must be closed');
    relay.cancel();
    await pump;
    return {scenario, elapsedMs, postCancelSends: 0};
  } finally {
    peer.close();
  }
}"""



def benchmark(browser, page):
    """Measure paired runs with browser-native counters and Linux RSS samples."""
    print(f"WebRTC benchmark runner: {os.uname().machine}, CPUs: {os.cpu_count()}", flush=True)
    cdp = browser.new_browser_cdp_session()

    def cpu():
        return {p["id"]: p["cpuTime"] for p in cdp.send("SystemInfo.getProcessInfo")["processInfo"]}

    def rss(pids):
        try:
            return sum(int(next(line for line in Path(f"/proc/{pid}/status").read_text().splitlines()
                                if line.startswith("VmRSS:")).split()[1]) for pid in pids)
        except (OSError, StopIteration):
            return None

    results = []
    for trial in range(10):
        modes = ("unpaced", "bounded") if trial % 2 == 0 else ("bounded", "unpaced")
        for mode in modes:
            initial = cpu()
            samples = [rss(initial)]
            stop = threading.Event()

            def sample():
                while not stop.wait(.01):
                    samples.append(rss(initial))

            sampler = threading.Thread(target=sample)
            sampler.start()
            try:
                result = page.evaluate(EXCHANGE, mode)
            finally:
                stop.set()
                sampler.join()
            final = cpu()
            samples.append(rss(initial))
            result["trial"] = trial + 1
            same_processes = initial.keys() == final.keys()
            result["browserCpuMs"] = (sum(final[pid] - initial[pid] for pid in initial) * 1000
                                       if same_processes else None)
            result["peakBrowserRssKiB"] = (max(samples) if same_processes and None not in samples else None)
            result["peakRssGrowthKiB"] = (max(samples)-samples[0] if result["peakBrowserRssKiB"] is not None else None)
            results.append(result)
            print("WEBRTC_METRIC " + json.dumps(result, sort_keys=True), flush=True)
    for mode in ("unpaced", "bounded"):
        group = [r for r in results if r["mode"] == mode]
        metrics = {}
        for key in ("elapsedMs", "mibPerSecond", "peakBuffered", "channelBytes", "messages",
                    "iceBytes", "icePackets", "browserCpuMs", "peakBrowserRssKiB", "peakRssGrowthKiB"):
            values = [r[key] for r in group if r[key] is not None]
            metrics[key] = {"n": len(values), "median": statistics.median(values),
                            "min": min(values), "max": max(values)} if values else None
        print("WEBRTC_METRIC_SUMMARY " + json.dumps({"mode": mode, "metrics": metrics}, sort_keys=True), flush=True)
    cdp.detach()


def selection(page):
    """Measure transport selection: direct wins vs bounded relay fallback."""
    print("WebRTC transport-selection benchmark runner", flush=True)
    results = []
    for trial in range(10):
        for scenario in ("direct", "fallback"):
            result = page.evaluate(SELECT, scenario)
            result["trial"] = trial + 1
            results.append(result)
            print("WEBRTC_SELECT_METRIC " + json.dumps(result, sort_keys=True), flush=True)
    for scenario in ("direct", "fallback"):
        group = [r for r in results if r["scenario"] == scenario]
        metrics = {}
        for key in ("elapsedMs", "postCancelSends"):
            values = [r[key] for r in group if r.get(key) is not None]
            metrics[key] = {"n": len(values), "median": statistics.median(values),
                            "min": min(values), "max": max(values)} if values else None
        print("WEBRTC_SELECT_METRIC_SUMMARY " + json.dumps({
            "scenario": scenario, "metrics": metrics,
            # The selection path is new, so there is no pre-change baseline to compare.
            "baseline": "not applicable: transport selection does not exist before this change",
            "limitations": (
                "loopback selection microbenchmark, not end-to-end session latency "
                "or NAT/network conditions; the fallback figure includes the "
                "deliberate 2.5 s direct-preference hold before a relay-first "
                "session; figures depend on the browser, OS and machine load; no "
                "base-vs-candidate relay timing exists because the selection path "
                "is new"
            ),
        }, sort_keys=True), flush=True)


if __name__ == "__main__":
    root = Path(__file__).resolve().parents[1]
    bun = shutil.which("bun") or "bun"
    with tempfile.TemporaryDirectory() as output:
        subprocess.run([
            bun, str(root / "web-client-ui/node_modules/typescript/bin/tsc"),
            "--strict", "--target", "ES2020", "--module", "ESNext", "--outDir", output,
            str(root / "api/resources/web/js/src/webrtc.ts"),
            str(root / "api/resources/web/js/src/webrtc-stream.ts"),
        ], check=True, cwd=root)
        subprocess.run([
            bun, str(root / "web-client-ui/node_modules/typescript/bin/tsc"),
            "--strict", "--target", "ES2020", "--module", "ESNext",
            "--moduleResolution", "bundler", "--skipLibCheck", "--noEmit",
            str(root / "api/resources/web/js/src/webrtc-handshake.ts"),
            str(root / "api/resources/web/js/src/webrtc-connect.ts"),
        ], check=True, cwd=root)
        subprocess.run([
            bun, "-e",
            "import {rolldown} from 'rolldown'; "
            "const build = await rolldown({input: 'tests/webrtc-handshake-fixtures.mjs', platform: 'browser'}); "
            "try { await build.write({file: process.argv[1], format: 'esm'}); } finally { await build.close(); }",
            str(Path(output, "webrtc-handshake-fixtures.mjs")),
        ], check=True, cwd=root / "web-client-ui")
        subprocess.run([
            bun, "-e",
            "import {rolldown} from 'rolldown'; "
            "const build = await rolldown({input: process.argv[2], platform: 'browser'}); "
            "try { await build.write({file: process.argv[1], format: 'esm'}); } finally { await build.close(); }",
            str(Path(output, "webrtc-select.js")),
            str(root / "api/resources/web/js/src/webrtc-connect.ts"),
        ], check=True, cwd=root / "web-client-ui")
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
                    print(f"WebRTC benchmark browser: {browser.version}", flush=True)
                    try:
                        page = browser.new_page()
                        page.on("console", lambda message: print(message.text, flush=True))
                        page.goto(f"http://127.0.0.1:{server.server_port}/", timeout=15000)
                        print(page.evaluate(EXCHANGE), flush=True)
                        print("PASS: authenticated WebRTC session, handshake ms:",
                              page.evaluate(EXCHANGE, "session"), flush=True)
                        if "--benchmark" in sys.argv[1:]:
                            benchmark(browser, page)
                            selection(page)
                            samples = [page.evaluate(EXCHANGE, "session") for _ in range(10)]
                            print("WEBRTC_SESSION_HANDSHAKE_MS " + json.dumps({
                                "samples": samples, "median": statistics.median(samples),
                                "min": min(samples), "max": max(samples),
                            }), flush=True)
                    finally:
                        browser.close()
            finally:
                server.shutdown()
