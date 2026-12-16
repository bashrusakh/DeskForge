import test from 'node:test'
import assert from 'node:assert/strict'
import {
  deleteOutcomeLine, deleteOutcomeMessageKey, peerAssignmentStateKey, peerAssignmentStateTagType,
  peerAssignPayload, peerHbbsStatus, peerHbbsStatusKey, peerHbbsStatusTagType, peerIsMatched,
  peerStatusActionDisabled, summarizeDeleteOutcomes, summarizeImportResults,
} from '../src/views/peer/peerManagement.mjs'

test('registration status is unknown until HBBS confirms a marker', () => {
  assert.equal(peerHbbsStatus({ hbbs_status: null, hbbs_status_at: 0 }), 'unknown')
  assert.equal(peerHbbsStatus({ hbbs_status: 0, hbbs_status_at: 0 }), 'unknown')
  assert.equal(peerHbbsStatus({ hbbs_status: 1, hbbs_status_at: 0 }), 'unknown')
  assert.equal(peerHbbsStatus({ hbbs_status: null, hbbs_status_at: 10 }), 'unknown')
  assert.equal(peerHbbsStatus({ hbbs_status: 7, hbbs_status_at: 10 }), 'unknown')
  assert.equal(peerHbbsStatus({ hbbs_status: 0, hbbs_status_at: 10 }), 'enabled')
  assert.equal(peerHbbsStatus({ hbbs_status: 1, hbbs_status_at: 10 }), 'disabled')
  assert.equal(peerHbbsStatus(undefined), 'unknown')
})

test('unknown status has its own style and never renders as enabled', () => {
  assert.equal(peerHbbsStatusTagType('enabled'), 'success')
  assert.notEqual(peerHbbsStatusTagType('unknown'), 'success')
  assert.notEqual(peerHbbsStatusTagType('unknown'), peerHbbsStatusTagType('enabled'))
  assert.notEqual(peerHbbsStatusTagType('disabled'), peerHbbsStatusTagType('enabled'))
  assert.equal(peerHbbsStatusKey('enabled'), 'PeerStatusEnabled')
  assert.equal(peerHbbsStatusKey('disabled'), 'PeerStatusDisabled')
  assert.equal(peerHbbsStatusKey('unknown'), 'DashboardUnknown')
})

test('status actions stay available for unknown and disable only the current state', () => {
  assert.equal(peerStatusActionDisabled({ hbbs_status: 0, hbbs_status_at: 1 }, 0), true)
  assert.equal(peerStatusActionDisabled({ hbbs_status: 0, hbbs_status_at: 1 }, 1), false)
  assert.equal(peerStatusActionDisabled({ hbbs_status: 1, hbbs_status_at: 1 }, 1), true)
  assert.equal(peerStatusActionDisabled({ hbbs_status: 1, hbbs_status_at: 1 }, 0), false)
  assert.equal(peerStatusActionDisabled({ hbbs_status: 0, hbbs_status_at: 0 }, 0), false)
  assert.equal(peerStatusActionDisabled({ hbbs_status: 1, hbbs_status_at: 0 }, 1), false)
})

test('registration-bound actions are offered only for matched rows', () => {
  assert.equal(peerIsMatched({ match_state: 1 }), true)
  for (const matchState of [0, 2, 3, undefined]) {
    assert.equal(peerIsMatched({ match_state: matchState }), false, String(matchState))
  }
})

test('assign payload sends only changed fields, including explicit clears', () => {
  const row = { row_id: 9, user_id: 5, group_id: 3 }
  assert.deepEqual(peerAssignPayload(row, 5, 3), { row_id: 9 })
  assert.deepEqual(peerAssignPayload(row, 6, 3), { row_id: 9, user_id: 6 })
  assert.deepEqual(peerAssignPayload(row, 5, 4), { row_id: 9, group_id: 4 })
  assert.deepEqual(peerAssignPayload(row, 0, 0), { row_id: 9, user_id: 0, group_id: 0 })
  assert.deepEqual(peerAssignPayload(row, 7, 8), { row_id: 9, user_id: 7, group_id: 8 })
  assert.deepEqual(peerAssignPayload({ row_id: 2 }, 0, 0), { row_id: 2 })
})

test('assignment state is a read-only classification', () => {
  assert.equal(peerAssignmentStateKey(0), 'PeerAssignmentNone')
  assert.equal(peerAssignmentStateKey(1), 'PeerAssignmentUnverified')
  assert.equal(peerAssignmentStateKey(2), 'PeerAssignmentVerified')
  assert.equal(peerAssignmentStateKey(9), 'DashboardUnknown')
  assert.notEqual(peerAssignmentStateTagType(1), peerAssignmentStateTagType(2))
})

test('batch delete keeps every per-row outcome instead of a generic success', () => {
  const summary = summarizeDeleteOutcomes([
    { row_id: 1, id: 'a', result: 'deleted' },
    { row_id: 2, id: 'b', result: 'unknown', reason: 'command_unconfirmed' },
    { row_id: 3, result: 'not_found' },
  ])
  assert.equal(summary.total, 3)
  assert.equal(summary.deleted, 1)
  assert.equal(summary.unknown, 1)
  assert.equal(summary.notFound, 1)
  assert.equal(summary.complete, false)
  assert.equal(deleteOutcomeLine({ row_id: 2, id: 'b', result: 'unknown', reason: 'command_unconfirmed' }), 'b: unknown (command_unconfirmed)')
  assert.equal(deleteOutcomeLine({ row_id: 3, result: 'not_found' }), '#3: not_found')
  assert.equal(deleteOutcomeLine({ row_id: 4, id: 'd', result: 'deleted' }), 'd: deleted')
  assert.equal(summarizeDeleteOutcomes([{ row_id: 1, result: 'deleted' }]).complete, true)
  assert.equal(summarizeDeleteOutcomes([]).complete, false)
  assert.equal(summarizeDeleteOutcomes(undefined).total, 0)
})

test('single delete outcome selects the reported result', () => {
  assert.equal(deleteOutcomeMessageKey({ result: 'deleted' }), 'PeerDeleteDone')
  assert.equal(deleteOutcomeMessageKey({ result: 'deleted', reason: 'already_gone' }), 'PeerDeleteAlreadyGone')
  assert.equal(deleteOutcomeMessageKey({ result: 'deleted', reason: 'already_absent' }), 'PeerDeleteAlreadyAbsent')
  assert.equal(deleteOutcomeMessageKey({ result: 'unknown' }), 'PeerDeleteUnknown')
  assert.equal(deleteOutcomeMessageKey({ result: 'not_found' }), 'PeerDeleteNotFound')
})

test('CSV import results keep unknown ids and invalid rows as failures', () => {
  const summary = summarizeImportResults([
    { index: 0, id: '123', result: 'updated' },
    { index: 1, id: '456', result: 'not_found', reason: 'registration_not_found' },
    { index: 2, id: 'bad id', result: 'invalid', reason: 'invalid_id' },
    { index: 3, id: '789', result: 'error', reason: 'mutation_failed' },
  ])
  assert.equal(summary.total, 4)
  assert.equal(summary.updated, 1)
  assert.equal(summary.notFound, 1)
  assert.equal(summary.invalid, 1)
  assert.equal(summary.error, 1)
  assert.equal(summary.failed, 3)
  assert.deepEqual(summary.failures.map(row => row.id), ['456', 'bad id', '789'])
  assert.equal(summarizeImportResults(undefined).total, 0)
})
