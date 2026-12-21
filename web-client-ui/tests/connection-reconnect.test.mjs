import test from 'node:test'
import assert from 'node:assert/strict'
import {
  FakePeer, FakeWebSocket, fixture, flush, punchResponse, removeConnectionBundle,
  rendezvousStart, trackTimers, waitFor,
} from './connection-test-fixtures.mjs'
import * as message from '../../api/resources/web/js/src/message.ts'
import { MAX_RECONNECT_ATTEMPTS, reconnectDelay } from '../../api/resources/web/js/src/reconnect-budget.ts'

test.after(removeConnectionBundle)

// An application session established over a verified direct WebRTC path.
async function establishedDirectSession(t) {
  const f = await fixture(t)
  const { c, events, done } = await rendezvousStart(t, f, punchResponse(f))
  const peer = FakePeer.instances[0]
  peer.connect()
  await waitFor(() => peer.channel.listening > 0, 'direct session channel')
  peer.channel.deliver(f.firstMessage)
  await waitFor(() => events.some(event => event.name === 'connection_ready'), 'connection_ready')
  // PeerInfo is what makes the session established for reconnect purposes.
  peer.channel.deliver(message.Message.encode(message.Message.fromPartial({
    login_response: { peer_info: { displays: [{ x: 0, y: 0, width: 640, height: 480 }], current_display: 0 } },
  })).finish())
  await waitFor(() => events.some(event => event.name === 'peer_info'), 'peer_info')
  return { f, c, events, done, peer }
}

const dialogs = events => events.filter(event => Array.isArray(event))
const readyEvents = events => events.filter(event => event.name === 'connection_ready')

test('a punch-only direct session reports its actual ICE route', async t => {
  const { c, events, done } = await establishedDirectSession(t)
  assert.deepEqual(readyEvents(events), [{
    name: 'connection_ready',
    payload: { secure: true, direct: true, route: { transport: 'direct', local: 'host', remote: 'srflx' } },
  }])
  c.close()
  await done
})

test('a transport loss after an established session retries with backoff, bounded, then reports once', async t => {
  const pending = trackTimers(t)
  const { c, events, done, peer } = await establishedDirectSession(t)
  peer.close()
  await flush()
  assert.deepEqual(dialogs(events), [], 'no dialog while retrying')
  assert.equal(pending.size > 0, true, 'a retry is scheduled')

  const socketsBeforeRetries = FakeWebSocket.instances.length
  for (let attempt = 1; attempt <= MAX_RECONNECT_ATTEMPTS; attempt++) {
    t.mock.timers.tick(reconnectDelay(attempt))
    await flush()
    assert.equal(FakeWebSocket.instances.length, socketsBeforeRetries + attempt,
      'retry ' + attempt + ' is a fresh connection attempt')
    const retry = FakeWebSocket.instances.at(-1)
    retry.onclose?.({ type: 'close' })
    await flush()
    if (attempt < MAX_RECONNECT_ATTEMPTS) assert.deepEqual(dialogs(events), [], 'still retrying')
  }

  const reported = dialogs(events)
  assert.equal(reported.length, 1, 'one error dialog after exhaustion')
  assert.equal(reported[0][1], 'Connection Error')
  assert.equal(reported[0][2], 'Reset by the peer')
  assert.equal(pending.size, 0, 'no timer survives exhaustion')
  t.mock.timers.tick(100_000)
  await flush()
  assert.equal(FakeWebSocket.instances.length, socketsBeforeRetries + MAX_RECONNECT_ATTEMPTS,
    'no attempt after the budget is exhausted')
  await done
})

test('close() during the backoff cancels the pending retry', async t => {
  const pending = trackTimers(t)
  const { c, events, done, peer } = await establishedDirectSession(t)
  peer.close()
  await flush()
  assert.equal(pending.size > 0, true, 'a retry is scheduled')
  c.close()
  await flush()
  assert.equal(pending.size, 0, 'close clears the retry timer')
  const sockets = FakeWebSocket.instances.length
  t.mock.timers.tick(100_000)
  await flush()
  assert.equal(FakeWebSocket.instances.length, sockets, 'no attempt after close()')
  assert.deepEqual(dialogs(events), [])
  await done
})

test('an identity failure during a retry stops immediately', async t => {
  const pending = trackTimers(t)
  const { f, events, done, peer } = await establishedDirectSession(t)
  peer.close()
  await flush()
  t.mock.timers.tick(reconnectDelay(1))
  await flush()
  const retryRaw = FakeWebSocket.instances.at(-1)
  retryRaw.open()
  await flush()
  retryRaw.deliverRendezvous(punchResponse(f))
  await flush()
  const retryPeer = FakePeer.instances.at(-1)
  assert.notEqual(retryPeer, peer, 'the retry owns a new peer')
  retryPeer.connect()
  await waitFor(() => retryPeer.channel.listening > 0, 'retry session channel')
  retryPeer.channel.deliver(await f.peerIdentity({ id: 'other' }))
  await waitFor(() => dialogs(events).length > 0, 'terminal error')

  const reported = dialogs(events)
  assert.equal(reported.length, 1)
  assert.match(reported[0][2], /identity/i)
  assert.equal(readyEvents(events).length, 1, 'the failed retry never reported a session')
  assert.equal(pending.size, 0, 'no retry survives a terminal failure')
  const sockets = FakeWebSocket.instances.length
  t.mock.timers.tick(100_000)
  await flush()
  assert.equal(FakeWebSocket.instances.length, sockets, 'no attempt after identity failure')
  await done
})

test('a reconnect after a secure session refuses a non-secure relay leg', async t => {
  const pending = trackTimers(t)
  const { events, done, peer } = await establishedDirectSession(t)
  peer.close()
  await flush()
  t.mock.timers.tick(reconnectDelay(1))
  await flush()
  const retryRaw = FakeWebSocket.instances.at(-1)
  retryRaw.open()
  await flush()
  // No WebRTC answer, and a relay key that fails verification: the legacy
  // path would fall back to a non-secure session, which a reconnect must
  // never do after the first session authenticated.
  retryRaw.deliverRendezvous({
    relay_response: { uuid: 'relay', relay_server: 'relay.test', version: '1.5.5', pk: Uint8Array.of(1, 2, 3) },
  })
  await flush()
  const relayRaw = FakeWebSocket.instances.at(-1)
  relayRaw.open()
  await flush()
  await waitFor(() => dialogs(events).length > 0, 'identity refusal')

  const reported = dialogs(events)
  assert.equal(reported.length, 1)
  assert.match(reported[0][2], /not authenticated/i)
  assert.equal(readyEvents(events).length, 1, 'no downgraded session was reported')
  assert.equal(pending.size, 0)
  const sockets = FakeWebSocket.instances.length
  t.mock.timers.tick(100_000)
  await flush()
  assert.equal(FakeWebSocket.instances.length, sockets, 'no attempt after the refusal')
  await done
})
