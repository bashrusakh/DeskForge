"""Exercise the browser WebRTC wire contract with two real local peers.

With --matrix, also runs the automated acceptance rows and writes the pass/fail
matrix artifact described in docs/WEBRTC-ACCEPTANCE.md.
"""
import functools
import http.server
import json
import os
import re
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
from datetime import datetime, timezone
from pathlib import Path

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



MATRIX = """async (scenario) => {
  const assert = (ok, message) => {if (!ok) throw Error(message)};
  const same = (actual, expected) => JSON.stringify(actual) === JSON.stringify(expected);
  const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
  const gathered = pc => pc.iceGatheringState === 'complete' ? Promise.resolve() :
    new Promise(resolve => pc.addEventListener('icegatheringstatechange', () => {
      if (pc.iceGatheringState === 'complete') resolve();
    }));
  const opened = dc => dc.readyState === 'open' ? Promise.resolve() :
    new Promise((resolve, reject) => {
      dc.addEventListener('open', resolve, {once: true});
      dc.addEventListener('close', () => reject(Error('data channel closed')), {once: true});
    });
  // A real loopback offer/answer pair: browser ICE, DTLS and SCTP, no STUN.
  const pair = async () => {
    const {createWebRtcOfferer} = await import('/webrtc.js');
    const {peer, channel} = createWebRtcOfferer({iceServers: []});
    const answerer = new RTCPeerConnection({iceServers: []});
    const incoming = new Promise(resolve => answerer.addEventListener('datachannel',
      event => resolve(event.channel), {once: true}));
    try {
      await peer.setLocalDescription(await peer.createOffer());
      await gathered(peer);
      await answerer.setRemoteDescription(peer.localDescription);
      await answerer.setLocalDescription(await answerer.createAnswer());
      await gathered(answerer);
      await peer.setRemoteDescription(answerer.localDescription);
      const remote = await incoming;
      remote.binaryType = 'arraybuffer';
      await Promise.all([opened(channel), opened(remote)]);
      return {peer, answerer, channel, remote};
    } catch (error) {
      peer.close();
      answerer.close();
      throw error;
    }
  };
  if (scenario === 'wire-envelope') {
    const {encodeWebRtcEndpoint, decodeWebRtcEndpoint} = await import('/webrtc.js');
    const {decodeCandidate, encodeCandidate} = await import('/webrtc-select.js');
    const offer = {type: 'offer',
      sdp: 'v=0\\r\\ns=DeskForge\\r\\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\\r\\n'};
    for (const policy of ['all', 'relay']) {
      const decoded = decodeWebRtcEndpoint(encodeWebRtcEndpoint(offer, policy), 'offer');
      assert(decoded.description.sdp === offer.sdp, 'the SDP crosses the envelope byte for byte');
      assert(decoded.declaresAllIce === (policy === 'all'), 'only an all-ICE offer declares all ICE');
    }
    const candidate = new RTCIceCandidate({
      candidate: 'candidate:1 1 udp 2122260223 192.0.2.1 50000 typ host', sdpMid: '0',
      sdpMLineIndex: 0, usernameFragment: 'ufrag'});
    const round = decodeCandidate(encodeCandidate(candidate));
    assert(round.candidate === candidate.candidate && round.sdpMid === '0' &&
      round.sdpMLineIndex === 0 && round.usernameFragment === 'ufrag',
      'ICE candidate fields round-trip');
    for (const endpoint of ['http://example.test', 'webrtc://', 'webrtc://' + btoa('not json'),
      'webrtc://' + btoa(JSON.stringify({type: 'answer', sdp: 'v=0'}))]) {
      let rejected = false;
      try { decodeWebRtcEndpoint(endpoint, 'offer') } catch { rejected = true }
      assert(rejected, 'malformed endpoint accepted: ' + endpoint.slice(0, 32));
    }
    return 'PASS: envelope, ICE policy declaration, candidate round-trip and malformed rejection';
  }
  if (scenario === 'diagnostics-direct') {
    const {peer, answerer, channel} = await pair();
    try {
      const {waitForVerifiedDirect} = await import('/webrtc-select.js');
      const {formatTransportRoute} = await import('/transport-route.js');
      const route = await waitForVerifiedDirect(peer, 15000);
      assert(route.transport === 'direct', 'a verified pair must report direct');
      assert(route.local !== 'unknown' && route.remote !== 'unknown',
        'a direct route names both sides');
      const report = await peer.getStats();
      const stats = new Map();
      report.forEach((stat, id) => stats.set(id, stat));
      const transport = [...stats.values()].find(stat =>
        stat.type === 'transport' && stat.selectedCandidatePairId);
      const selected = transport && stats.get(transport.selectedCandidatePairId);
      const local = selected && stats.get(selected.localCandidateId);
      const remote = selected && stats.get(selected.remoteCandidateId);
      assert(local && remote, 'the selected candidate pair is present in getStats()');
      assert(local.candidateType === route.local && remote.candidateType === route.remote,
        'the reported route matches the browser selected pair');
      return 'PASS: ' + formatTransportRoute(route) + ' matches getStats()';
    } finally { channel.close(); peer.close(); answerer.close(); }
  }
  if (scenario === 'diagnostics-classification') {
    const {formatTransportRoute, iceCandidateType, routeFromSelectedPair} =
      await import('/transport-route.js');
    assert(same(routeFromSelectedPair('relay', 'srflx'),
      {transport: 'relay', local: 'relay', remote: 'srflx'}), 'a relayed side is decisive');
    assert(routeFromSelectedPair('srflx', 'unknown') === undefined, 'an unknown side is never direct');
    assert(routeFromSelectedPair('unknown', 'unknown') === undefined, 'unknown pairs prove nothing');
    assert(same(routeFromSelectedPair('prflx', 'host'),
      {transport: 'direct', local: 'prflx', remote: 'host'}), 'a direct route names both sides');
    assert(formatTransportRoute({transport: 'relay'}) === 'relay', 'the WSS relay leg stays bare');
    assert(formatTransportRoute({transport: 'relay', local: 'relay', remote: 'host'}) ===
      'relay (local relay, remote host)', 'a relayed ICE pair is reported with its types');
    assert(iceCandidateType('srflx') === 'srflx' && iceCandidateType('') === 'unknown' &&
      iceCandidateType('tcp') === 'unknown', 'candidate types are exact, not guessed');
    return 'PASS: relay decisive, unknown never direct';
  }
  if (scenario === 'relay-policy-bounded') {
    const {createWebRtcOfferer} = await import('/webrtc.js');
    const {waitForVerifiedDirect} = await import('/webrtc-select.js');
    const {peer, channel} = createWebRtcOfferer({iceServers: [], iceTransportPolicy: 'relay'});
    try {
      const start = performance.now();
      let error;
      try { await waitForVerifiedDirect(peer, 1200) } catch (caught) { error = caught }
      const elapsedMs = Math.round(performance.now() - start);
      assert(error, 'relay-only ICE without a relay server must not verify direct');
      assert(elapsedMs < 5000, 'the direct attempt stays bounded: ' + elapsedMs + ' ms');
      assert(peer.connectionState !== 'connected', 'relay-only ICE has no usable candidates');
      return 'PASS: never direct (' + error.message + ', ' + elapsedMs + ' ms)';
    } finally { channel.close(); peer.close(); }
  }
  if (scenario === 'reconnect-budget') {
    const {MAX_RECONNECT_ATTEMPTS, RECONNECT_BASE_DELAY_MS, ReconnectBudget, reconnectDelay} =
      await import('/reconnect-budget.js');
    assert(MAX_RECONNECT_ATTEMPTS === 3 && RECONNECT_BASE_DELAY_MS === 1000,
      'the reconnect budget is bounded');
    assert(same([1, 2, 3, 4].map(reconnectDelay), [1000, 2000, 4000, 8000]),
      'exponential backoff');
    const realSet = globalThis.setTimeout, realClear = globalThis.clearTimeout;
    const timers = new Map();
    let nextId = 0;
    try {
      globalThis.setTimeout = (fn, ms) => { const id = ++nextId; timers.set(id, {fn, ms}); return id };
      globalThis.clearTimeout = id => { timers.delete(id) };
      const budget = new ReconnectBudget();
      assert(budget.schedule(() => {}), 'the first retry is scheduled');
      assert([...timers.values()][0]?.ms === 1000, 'the first delay is 1 s');
      budget.cancel();
      assert(timers.size === 0 && !budget.pending, 'cancel clears the pending retry');
      assert(budget.schedule(() => {}) && [...timers.values()][0]?.ms === 2000,
        'the second delay is 2 s');
      assert(budget.schedule(() => {}) && [...timers.values()][0]?.ms === 4000,
        'the third delay is 4 s');
      assert(!budget.schedule(() => {}), 'the budget is exhausted after three attempts');
      budget.reset();
      assert(budget.schedule(() => {}), 'reset starts a new cycle');
      budget.block();
      assert(!budget.schedule(() => {}), 'a terminal failure never retries');
      return 'PASS: 3 attempts, 1/2/4 s backoff, cancel/reset/block';
    } finally {
      globalThis.setTimeout = realSet;
      globalThis.clearTimeout = realClear;
    }
  }
  if (scenario === 'stun-derivation') {
    const {iceServersFor} = await import('/webrtc-select.js');
    assert(same(iceServersFor('wss://desk.example.test', false),
      [{urls: 'stun:desk.example.test:21116'}]),
      'without a port the STUN port is the rendezvous default');
    assert(same(iceServersFor('wss://desk.example.test:21119', false),
      [{urls: 'stun:desk.example.test:21117'}]), 'an explicit port derives the STUN port');
    assert(same(iceServersFor('wss://desk.example.test', true), []),
      'the same-origin WS gateway without STUN opt-in configures no STUN');
    assert(same(iceServersFor('wss://desk.example.test', true, null), []),
      'a missing gateway STUN target configures no STUN');
    assert(same(iceServersFor('wss://desk.example.test:21119', true,
      {host: 'origin.example.test', port: 21116}),
      [{urls: 'stun:origin.example.test:21116'}]),
      'an enabled gateway STUN target uses the configured origin host and HBBS port');
    assert(same(iceServersFor('wss://desk.example.test', true,
      {host: '[2001:db8::1]', port: 21116}),
      [{urls: 'stun:[2001:db8::1]:21116'}]), 'gateway IPv6 hosts are bracketed');
    assert(same(iceServersFor('wss://desk.example.test', true,
      {host: '', port: 21116}), []), 'a missing gateway STUN host configures no STUN');
    assert(same(iceServersFor('wss://desk.example.test', true,
      {host: 'origin.example.test', port: 70000}), []), 'an invalid gateway STUN port configures no STUN');
    assert(iceServersFor('not a url', false).length === 0, 'an invalid endpoint yields no ICE servers');
    assert(iceServersFor('http://desk.example.test', false).length === 0,
      'a non-WebSocket endpoint yields no ICE servers');
    return 'PASS: STUN derives from the rendezvous endpoint or enabled gateway config, never from public servers';
  }
  if (scenario === 'malformed-framing') {
    const {WebRtcStream} = await import('/webrtc-stream.js');
    const rejected = async (label, frames, max = 1000000) => {
      const {peer, answerer, channel, remote} = await pair();
      const errors = [], messages = [];
      try {
        new WebRtcStream(answerer, remote, max,
          bytes => messages.push(bytes), error => errors.push(error));
        for (const frame of frames) channel.send(Uint8Array.from(frame));
        for (let i = 0; i < 200 && errors.length === 0; i++) await wait(10);
        assert(errors.length === 1, label + ': expected one failure, got ' + errors.length);
        assert(messages.length === 0, label + ': malformed data was delivered');
        assert(answerer.signalingState === 'closed', label + ': the failed transport is closed');
        return errors[0].message;
      } finally { channel.close(); peer.close(); answerer.close(); }
    };
    const invalidHeader = await rejected('invalid header', [[2, 1, 2, 3]]);
    const dangling = await rejected('continuation without payload', [[1]]);
    const oversized = await rejected('oversized message', [[0, ...new Array(17).fill(7)]], 16);
    return 'PASS: ' + [invalidHeader, dangling, oversized].join('; ');
  }
  throw Error('unknown matrix scenario ' + scenario);
}"""

MATRIX_ROWS = [
    ("AUTO-01", "C1",
     "Signaling envelope and ICE candidate wire contract; malformed endpoints rejected",
     lambda page: page.evaluate(MATRIX, "wire-envelope")),
    ("AUTO-02", "B/C2",
     "Ordered reliable bootstrap channel, signed identity bound to the DTLS certificate, "
     "framing, backpressure and reassembly",
     lambda page: page.evaluate(EXCHANGE)),
    ("AUTO-03", "B",
     "Authenticated WebRTC session handshake and messages over real DTLS",
     lambda page: f"handshake {page.evaluate(EXCHANGE, 'session'):.1f} ms"),
    ("AUTO-04", "C3",
     "A verified direct pair wins the relay race; the losing relay is cancelled without "
     "post-cancel writes",
     lambda page: page.evaluate(SELECT, "direct")),
    ("AUTO-05", "C3",
     "An unverified direct attempt is held for the preference window; relay wins and the "
     "losing peer closes",
     lambda page: page.evaluate(SELECT, "fallback")),
    ("AUTO-06", "C4",
     "The reported route is the browser's actual selected ICE pair",
     lambda page: page.evaluate(MATRIX, "diagnostics-direct")),
    ("AUTO-07", "C4",
     "Route classification: a relayed side is decisive, unknown is never direct",
     lambda page: page.evaluate(MATRIX, "diagnostics-classification")),
    ("AUTO-08", "C3",
     "Relay-only ICE is never reported direct and the attempt stays bounded",
     lambda page: page.evaluate(MATRIX, "relay-policy-bounded")),
    ("AUTO-09", "C4",
     "Reconnect budget: 3 attempts, 1/2/4 s backoff, cancel/reset/block",
     lambda page: page.evaluate(MATRIX, "reconnect-budget")),
    ("AUTO-10", "B",
     "Malformed fragments and oversized messages fail closed",
     lambda page: page.evaluate(MATRIX, "malformed-framing")),
    ("AUTO-11", "D",
     "STUN servers derive from the rendezvous endpoint or enabled gateway config only, "
     "never from public defaults",
     lambda page: page.evaluate(MATRIX, "stun-derivation")),
]

SUITE_ROWS = [
    ("AUTO-12", "B/C", "web-client-ui WebRTC transport suites", [
        "tests/webrtc.test.mjs",
        "tests/webrtc-connect.test.mjs",
        "tests/webrtc-stream.test.mjs",
        "tests/webrtc-session.test.mjs",
        "tests/webrtc-handshake.test.mjs",
    ]),
    ("AUTO-13", "C3/C4", "web-client-ui connection selection, lifecycle and reconnect suites", [
        "tests/connection-fallback.test.mjs",
        "tests/connection-lifecycle.test.mjs",
        "tests/connection-reconnect.test.mjs",
        "tests/connection-punch-relay-recovery.test.mjs",
        "tests/reconnect-budget.test.mjs",
        "tests/reconnect.test.mjs",
    ]),
]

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


def acceptance_dir() -> Path:
    """Directory for the acceptance matrix artifact."""
    configured = os.environ.get("DESKFORGE_WEBRTC_ACCEPTANCE_DIR")
    if configured:
        return Path(configured)
    return Path(os.environ.get("RUNNER_TEMP", tempfile.gettempdir())) / "deskforge-webrtc-acceptance"


def evidence(value: object) -> str:
    """One compact evidence string for a matrix row."""
    if isinstance(value, str):
        return " ".join(value.split())
    return json.dumps(value, sort_keys=True)


def run_suite(root: Path, files: list[str]) -> tuple[str, str]:
    """Runs one focused web-client-ui suite and classifies its result."""
    bun = shutil.which("bun")
    package = root / "web-client-ui"
    if not bun:
        return "BLOCKED", "bun is not installed"
    if not (package / "node_modules").is_dir():
        return "BLOCKED", "web-client-ui dependencies are not installed"
    try:
        result = subprocess.run(
            [bun, "test", "--isolate", "--timeout", "120000", *files],
            cwd=package, capture_output=True, text=True, timeout=300, check=False)
    except subprocess.TimeoutExpired:
        return "FAIL", "the suite exceeded 300 s"
    lines = [line.strip() for line in (result.stdout + result.stderr).splitlines()
             if line.strip()]
    summary = [line for line in lines
               if re.fullmatch(r"\d+ (pass|fail)", line) or line.startswith("Ran ")]
    detail = f"exit {result.returncode}" + (": " + "; ".join(summary) if summary else "")
    if result.returncode != 0:
        detail += "; " + " ".join(lines[-5:])
    return ("PASS" if result.returncode == 0 else "FAIL"), detail[:600]


def matrix(page, root: Path, browser_version: str) -> bool:
    """Runs the automated acceptance rows and writes the pass/fail matrix artifact."""
    print("WebRTC acceptance matrix runner", flush=True)
    rows: list[dict[str, str]] = []
    for row_id, stage, requirement, run in MATRIX_ROWS:
        try:
            status, detail = "PASS", evidence(run(page))
        except Exception as error:  # a failed row is recorded, not raised
            status = "FAIL"
            detail = " ".join(str(error).split())[:500] or error.__class__.__name__
        rows.append({"id": row_id, "stage": stage, "requirement": requirement,
                     "method": "browser", "status": status, "evidence": detail})
        print("WEBRTC_ACCEPTANCE_ROW " + json.dumps(rows[-1], sort_keys=True), flush=True)
    for row_id, stage, requirement, files in SUITE_ROWS:
        status, detail = run_suite(root, files)
        rows.append({"id": row_id, "stage": stage, "requirement": requirement,
                     "method": "web-client-ui suite", "status": status, "evidence": detail})
        print("WEBRTC_ACCEPTANCE_ROW " + json.dumps(rows[-1], sort_keys=True), flush=True)
    output = acceptance_dir()
    output.mkdir(parents=True, exist_ok=True)
    commit = subprocess.run(["git", "-C", str(root), "rev-parse", "HEAD"],
                            capture_output=True, text=True, check=False).stdout.strip()
    summary = {status: sum(row["status"] == status for row in rows)
               for status in ("PASS", "FAIL", "BLOCKED")}
    generated = datetime.now(timezone.utc).isoformat(timespec="seconds")
    document = {"kind": "deskforge-webrtc-acceptance", "commit": commit,
                "browser": browser_version, "generatedAt": generated,
                "summary": summary, "rows": rows}
    (output / "acceptance-matrix.json").write_text(
        json.dumps(document, indent=2, sort_keys=True) + "\n")
    header = ["# WebRTC acceptance matrix", "",
              f"- Commit: `{commit}`",
              f"- Browser: {browser_version}",
              f"- Generated: {generated}",
              f"- Result: {summary['PASS']} pass, {summary['FAIL']} fail, "
              f"{summary['BLOCKED']} blocked", "",
              "| ID | Stage | Requirement | Method | Result | Evidence |",
              "| --- | --- | --- | --- | --- | --- |"]
    body = ["| " + " | ".join(cell.replace("|", "\\|") for cell in
                              (row["id"], row["stage"], row["requirement"], row["method"],
                               row["status"], row["evidence"])) + " |"
            for row in rows]
    (output / "acceptance-matrix.md").write_text("\n".join(header + body) + "\n")
    print("WEBRTC_ACCEPTANCE_ARTIFACT " + str(output), flush=True)
    print("WEBRTC_ACCEPTANCE_SUMMARY " + json.dumps(summary, sort_keys=True), flush=True)
    # A missing suite dependency only blocks local runs; CI must be complete.
    return summary["FAIL"] == 0 and (summary["BLOCKED"] == 0 or not os.environ.get("CI"))

if __name__ == "__main__":
    root = Path(__file__).resolve().parents[1]
    bun = shutil.which("bun") or "bun"
    matrix_ok = True
    with tempfile.TemporaryDirectory() as output:
        subprocess.run([
            bun, str(root / "web-client-ui/node_modules/typescript/bin/tsc"),
            "--strict", "--target", "ES2020", "--module", "ESNext", "--outDir", output,
            str(root / "api/resources/web/js/src/webrtc.ts"),
            str(root / "api/resources/web/js/src/webrtc-stream.ts"),
            str(root / "api/resources/web/js/src/transport-route.ts"),
            str(root / "api/resources/web/js/src/reconnect-budget.ts"),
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
                        if "--matrix" in sys.argv[1:]:
                            matrix_ok = matrix(page, root, browser.version)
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
    if not matrix_ok:
        sys.exit(1)
