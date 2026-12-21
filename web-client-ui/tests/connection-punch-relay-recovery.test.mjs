import test from 'node:test'
import assert from 'node:assert/strict'
import {
  FakePeer, FakeWebSocket, answer, directStats, fixture, flush, punchResponse,
  removeConnectionBundle, rendezvousStart, trackTimers, waitFor,
} from './connection-test-fixtures.mjs'
import * as rendezvous from '../../api/resources/web/js/src/rendezvous.ts'

test.after(removeConnectionBundle)

// hbbr pairs the two relay legs by uuid and accepts this alphabet.
const RELAY_UUID = /^[A-Za-z0-9_-]{1,128}$/

// A punch-only answer that also names the target's relay server.
const punchWithRelay = f => ({
  punch_hole_response: { webrtc_sdp_answer: answer, pk: f.signedPeerKey, relay_server: 'relay.test' },
})

// The RelayResponse hbbs forwards to the controller's request socket for a
// controller-initiated request: the target's reply has no id/uuid/pk, so hbbs
// forwards it unsigned and only replaces the relay server.
const relayGrant = { relay_response: { relay_server: 'relay.test', version: '1.5.5' } }

// Start a punch-only connect whose direct attempt fails with a network-kind
// error: the selected ICE pair is relayed.
async function punchDirectFailure(t, response) {
  const f = await fixture(t)
  const started = await rendezvousStart(t, f, response ?? punchWithRelay(f))
  const peer = FakePeer.instances[0]
  peer.stats = directStats({ local: 'relay', remote: 'relay' })
  peer.connect()
  return { f, peer, ...started }
}

// The fresh rendezvous socket opened for the relay request.
async function relayRequestSocket() {
  await waitFor(() => FakeWebSocket.instances.length === 2, 'relay request socket')
  return FakeWebSocket.instances[1]
}

test('a failed punch-only direct attempt recovers through one relay request', async t => {
  // The web client can run on plain http, where randomUUID is unavailable.
  const originalRandomUuid = globalThis.crypto.randomUUID
  globalThis.crypto.randomUUID = () => { throw new Error('randomUUID is unavailable') }
  t.after(() => { globalThis.crypto.randomUUID = originalRandomUuid })
  const { f, c, events, done, raw } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  assert.equal(requestRaw.uri, raw.uri, 'the request reuses the hbbs URI')
  requestRaw.open()
  await flush()
  const request = rendezvous.RendezvousMessage.decode(requestRaw.sent[0]).request_relay
  assert.ok(request, 'RequestRelay sent')
  assert.equal(request.id, 'peer')
  assert.match(request.uuid, RELAY_UUID)
  assert.equal(request.secure, true)
  assert.equal(request.relay_server, 'relay.test')
  requestRaw.deliverRendezvous(relayGrant)
  await waitFor(() => FakeWebSocket.instances.length === 3, 'relay socket')
  assert.equal(requestRaw.closed, true, 'request socket closed after the grant')
  const relayRaw = FakeWebSocket.instances[2]
  relayRaw.open()
  await flush()
  const relayRequest = rendezvous.RendezvousMessage.decode(relayRaw.sent[0]).request_relay
  assert.equal(relayRequest.uuid, request.uuid, 'the relay leg pairs with the requested uuid')
  relayRaw.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  assert.deepEqual(events.find(event => event.name === 'connection_ready'),
    { name: 'connection_ready', payload: { secure: true, direct: false, route: { transport: 'relay' } } })
  c.close()
  await done
})

test('a refused relay request keeps the existing error dialog and opens no relay socket', async t => {
  const { c, events, done } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  requestRaw.open()
  await flush()
  requestRaw.deliverRendezvous({
    relay_response: { refuse_reason: 'Connection not permitted', relay_server: 'relay.test' },
  })
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /not permitted/i)
  assert.equal(FakeWebSocket.instances.length, 2, 'no relay socket after a refusal')
  assert.equal(requestRaw.closed, true, 'request socket closed')
  await done
})

test('a relay recovery whose key exchange cannot authenticate is an identity failure, never a session', async t => {
  const { c, events, done } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  requestRaw.open()
  await flush()
  requestRaw.deliverRendezvous(relayGrant)
  await waitFor(() => FakeWebSocket.instances.length === 3, 'relay socket')
  const relayRaw = FakeWebSocket.instances[2]
  relayRaw.open()
  await flush()
  // The relay's key exchange is unauthenticated: its SignedId does not verify,
  // so the legacy handshake would fall back to a non-secure session.
  relayRaw.deliverMessage({ signed_id: { id: Uint8Array.of(1, 2, 3) } })
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  assert.equal(events.some(event => event.name === 'connection_ready'), false, 'never a session')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /not authenticated/i)
  assert.equal(relayRaw.closed, true, 'unauthenticated relay leg closed')
  await done
})

test('an identity failure of the direct attempt never requests a relay', async t => {
  const f = await fixture(t)
  const { c, events, done } = await rendezvousStart(t, f, punchWithRelay(f))
  const peer = FakePeer.instances[0]
  peer.connect()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(await f.peerIdentity({ id: 'other' }))
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.match(error[2], /identity/i)
  assert.equal(FakeWebSocket.instances.length, 1, 'no relay request for an identity failure')
  await done
})

test('close() during the relay request closes its socket and leaves no timer', async t => {
  const pending = trackTimers(t)
  const { c, done } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  requestRaw.open()
  await flush()
  assert.ok(pending.size > 0, 'the relay request is waiting with a timer')
  c.close()
  await flush()
  assert.equal(requestRaw.closed, true, 'request socket closed')
  assert.equal(pending.size, 0, 'no timer survives close()')
  await done
})

test('a silent relay request is bounded and reports the existing error', async t => {
  const pending = trackTimers(t)
  const { c, events, done } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  requestRaw.open()
  await flush()
  assert.equal(requestRaw.sent.length, 1, 'the request is sent before waiting')
  assert.equal(requestRaw.closed, false, 'the wait, not the open, is what times out')
  t.mock.timers.tick(15_000)
  await flush()
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /relay request/i)
  assert.equal(requestRaw.closed, true, 'request socket closed')
  assert.equal(FakeWebSocket.instances.length, 2, 'no relay socket after a timeout')
  assert.equal(pending.size, 0, 'no timer survives the timeout')
  await done
})

test('a relay request whose socket never opens is bounded by the same deadline', async t => {
  const pending = trackTimers(t)
  const { c, events, done } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  // Never open the request socket: the request's one deadline ends the open.
  t.mock.timers.tick(15_000)
  await flush()
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /relay request/i)
  assert.equal(requestRaw.closed, true, 'request socket closed')
  assert.equal(FakeWebSocket.instances.length, 2, 'no relay socket')
  assert.equal(pending.size, 0, 'no timer survives')
  await done
})

test('the relay request deadline is not extended by unrelated messages', async t => {
  const pending = trackTimers(t, ['setTimeout', 'Date'])
  const { c, events, done } = await punchDirectFailure(t)
  const requestRaw = await relayRequestSocket()
  requestRaw.open()
  await flush()
  // A message that is not the answer makes the loop read again ...
  requestRaw.deliverRendezvous({})
  await flush()
  // ... but the deadline was fixed when the request started: a later message
  // finds the remaining time exhausted instead of getting a fresh 15 s.
  t.mock.timers.setTime(Date.now() + 20_000)
  requestRaw.deliverRendezvous({})
  await flush()
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  const error = events.find(event => Array.isArray(event))
  assert.equal(error[1], 'Connection Error')
  assert.match(error[2], /relay request timed out/i)
  assert.equal(requestRaw.closed, true, 'request socket closed')
  assert.equal(FakeWebSocket.instances.length, 2, 'no relay socket')
  assert.equal(pending.size, 0, 'no timer survives')
  await done
})

test('a punch-only answer without a relay server never requests one', async t => {
  const f = await fixture(t)
  const { c, events, done, raw } = await rendezvousStart(t, f, punchResponse(f))
  const peer = FakePeer.instances[0]
  peer.stats = directStats({ local: 'relay', remote: 'relay' })
  peer.connect()
  await waitFor(() => events.some(event => Array.isArray(event)), 'error dialog')
  assert.equal(FakeWebSocket.instances.length, 1, 'no relay request socket')
  assert.equal(raw.closed, true, 'rendezvous signaling socket closed')
  await done
})
