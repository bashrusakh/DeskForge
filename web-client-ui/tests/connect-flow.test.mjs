import test from 'node:test'
import assert from 'node:assert/strict'
import { parseConnectHash, resolveHashConnect } from '../src/session/connect-flow.ts'

test('parses the legacy #/? query prefix', () => {
  assert.deepEqual(parseConnectHash('#/?share_token=abc&id=123'), {
    id: '123',
    shareToken: 'abc',
  })
  assert.deepEqual(parseConnectHash('#/?id=9'), { id: '9', shareToken: '' })
  assert.deepEqual(parseConnectHash('#/?share_token=abc'), { id: '', shareToken: 'abc' })
  assert.deepEqual(parseConnectHash(''), { id: '', shareToken: '' })
  assert.deepEqual(parseConnectHash('#/'), { id: '', shareToken: '' })
})

test('parses the bare #/<id> route used by admin UI links', () => {
  assert.deepEqual(parseConnectHash('#/987654321'), { id: '987654321', shareToken: '' })
  // A trailing query is tolerated; unknown keys do not hide the route id.
  assert.deepEqual(parseConnectHash('#/987654321?key=abc'), {
    id: '987654321',
    shareToken: '',
  })
  // Explicit query keys keep their precedence over the route segment.
  assert.deepEqual(parseConnectHash('#/987654321?id=1&share_token=t'), {
    id: '1',
    shareToken: 't',
  })
  assert.deepEqual(parseConnectHash('#/987654321?share_token=t'), {
    id: '987654321',
    shareToken: 't',
  })
})

test('keeps base64 padding in the share token', () => {
  assert.equal(parseConnectHash('#/?share_token=ab%3D%3D').shareToken, 'ab%3D%3D')
  assert.equal(parseConnectHash('#/?share_token=ab==').shareToken, 'ab==')
})

function harness({ exchange, remoteId = '', peers = {} }) {
  const state = { remoteId, peers }
  const stripped = []
  return {
    state,
    stripped,
    deps: {
      exchange,
      readRemoteId: () => state.remoteId,
      writeRemoteId: (id) => {
        state.remoteId = id
      },
      stripHash: () => stripped.push(true),
    },
  }
}

function sharedPeer(id) {
  return {
    idServer: 'rd.example.test',
    key: 'key',
    peer: { info: { id }, tmppwd: '1,2,3' },
  }
}

test('prefills the remote id without a share token', async () => {
  const { state, stripped, deps } = harness({ exchange: async () => null })
  const result = await resolveHashConnect('#/?id=123', deps)
  assert.deepEqual(result, { kind: 'none', id: '123' })
  assert.equal(state.remoteId, '123')
  assert.equal(stripped.length, 0)
})

test('prefills the remote id from the bare route without a share token', async () => {
  const { state, stripped, deps } = harness({ exchange: async () => null })
  const result = await resolveHashConnect('#/987654321', deps)
  assert.deepEqual(result, { kind: 'none', id: '987654321' })
  assert.equal(state.remoteId, '987654321')
  assert.equal(stripped.length, 0)
})

test('auto-connects only after a successful share exchange', async () => {
  const { state, stripped, deps } = harness({
    exchange: async () => {
      state.remoteId = '987654321'
      state.peers['987654321'] = { info: { id: '987654321' }, tmppwd: '1,2,3' }
      return sharedPeer('987654321')
    },
  })
  const result = await resolveHashConnect('#/?share_token=token&id=1', deps)
  assert.deepEqual(result, { kind: 'guest', remoteId: '987654321', id: '1' })
  assert.equal(stripped.length, 1)
})

test('a rejected or failed exchange does not auto-connect', async () => {
  // exchangeShareToken now returns null on API errors instead of returning
  // silently.
  const rejected = harness({ exchange: async () => null })
  assert.deepEqual(await resolveHashConnect('#/?share_token=bad', rejected.deps), {
    kind: 'failed',
    id: '',
  })
  assert.equal(rejected.stripped.length, 0)

  const thrown = harness({
    exchange: async () => {
      throw new Error('offline')
    },
  })
  assert.deepEqual(await resolveHashConnect('#/?share_token=x&id=5', thrown.deps), {
    kind: 'failed',
    id: '5',
  })
  assert.equal(thrown.state.remoteId, '5')
  assert.equal(thrown.stripped.length, 0)
})

test('a pre-existing peer record does not mask a failed exchange', async () => {
  // The regression: hasPeer(id) used to be the success signal, so an expired
  // token for an already-known id auto-connected the user anyway.
  const { state, stripped, deps } = harness({
    exchange: async () => null,
    remoteId: '123456',
    peers: { '123456': { info: { id: '123456' }, tmppwd: '1,2,3' } },
  })
  assert.deepEqual(await resolveHashConnect('#/?share_token=expired&id=123456', deps), {
    kind: 'failed',
    id: '123456',
  })
  assert.equal(state.remoteId, '123456')
  assert.equal(stripped.length, 0)
})

test('falls back to the stored remote id when the result carries no peer id', async () => {
  const { state, stripped, deps } = harness({
    exchange: async () => {
      state.remoteId = '555'
      return { idServer: 'x', key: 'k', peer: {} }
    },
  })
  assert.deepEqual(await resolveHashConnect('#/?share_token=t', deps), {
    kind: 'guest',
    remoteId: '555',
    id: '',
  })
  assert.equal(stripped.length, 1)
})
