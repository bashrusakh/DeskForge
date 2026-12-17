import test from 'node:test'
import assert from 'node:assert/strict'
import {
  createWebRtcOfferer,
  decodeWebRtcEndpoint,
  encodeWebRtcEndpoint,
} from '../../api/resources/web/js/src/webrtc.ts'

const wrap = json => 'webrtc://' + Buffer.from(json, 'utf8').toString('base64')
const offer = { type: 'offer', sdp: 'v=0\r\ns=RustDesk\r\n' }
const answer = { type: 'answer', sdp: 'v=0\r\ns=Ответ\r\n' }

test('matches the upstream standard Base64 JSON envelope and preserves SDP bytes', () => {
  const nativeOffer = wrap('{"ice_policy":"all","sdp":"v=0\\r\\ns=RustDesk\\r\\n","type":"offer"}')
  assert.deepEqual(decodeWebRtcEndpoint(nativeOffer, 'offer'), {
    description: offer, declaresAllIce: true,
  })
  for (const description of [offer, answer]) {
    for (const policy of ['all', 'relay']) {
      const encoded = encodeWebRtcEndpoint(description, policy)
      const json = JSON.parse(Buffer.from(encoded.slice(9), 'base64').toString('utf8'))
      assert.deepEqual(json, { ...description, ...(policy === 'all' ? { ice_policy: 'all' } : {}) })
      assert.deepEqual(decodeWebRtcEndpoint(encoded, description.type), {
        description, declaresAllIce: policy === 'all',
      })
    }
  }
})

test('only the exact upstream all declaration is recognized', () => {
  for (const ice_policy of [undefined, 'relay', 'ALL', true, null]) {
    assert.deepEqual(decodeWebRtcEndpoint(wrap(JSON.stringify({ ...offer, ice_policy, extra: 1 })), 'offer'), {
      description: offer, declaresAllIce: false,
    })
  }
})

test('rejects malformed or wrong-direction endpoints before applying SDP', () => {
  const valid = wrap(JSON.stringify(offer))
  for (const endpoint of [
    valid.slice(9), 'webrtc://!', valid + '\n', 'webrtc:///w==', wrap('{'),
    wrap('null'), wrap('{}'), wrap('{"type":"offer","sdp":42}'),
    wrap('{"type":"offer","sdp":""}'), wrap(JSON.stringify(answer)),
  ]) assert.throws(() => decodeWebRtcEndpoint(endpoint, 'offer'), endpoint)
  assert.throws(() => decodeWebRtcEndpoint(valid, 'answer'))
  assert.throws(() => encodeWebRtcEndpoint({ type: 'rollback', sdp: 'v=0' }, 'all'))
  assert.throws(() => encodeWebRtcEndpoint({ type: 'offer' }, 'all'))
})

test('creates only the native ordered reliable bootstrap channel and closes failed peers', t => {
  const peers = []
  class Peer {
    constructor(configuration) { this.configuration = configuration; peers.push(this) }
    createDataChannel(label, options) {
      if (this.configuration.fail) throw new Error('channel failed')
      this.label = label
      this.options = options
      return {}
    }
    close() { this.closed = true }
  }
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'RTCPeerConnection')
  Object.defineProperty(globalThis, 'RTCPeerConnection', { configurable: true, value: Peer })
  t.after(() => previous ? Object.defineProperty(globalThis, 'RTCPeerConnection', previous) : delete globalThis.RTCPeerConnection)
  const configuration = { iceServers: [], iceTransportPolicy: 'relay' }
  const { peer, channel } = createWebRtcOfferer(configuration)
  assert.equal(peer.configuration, configuration)
  assert.equal(peer.label, 'bootstrap')
  assert.deepEqual(peer.options, { ordered: true })
  assert.equal(channel.binaryType, 'arraybuffer')
  assert.throws(() => createWebRtcOfferer({ fail: true }), /channel failed/)
  assert.equal(peers[1].closed, true)
})
