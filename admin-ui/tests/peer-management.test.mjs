import test from 'node:test'
import assert from 'node:assert/strict'
import {
  PEER_ASSIGN_KEEP, deleteOutcomeLine, deleteOutcomeMessageKey, peerAssignmentStateKey, peerAssignmentStateTagType,
  peerAssignPayload, peerBulkAssignPlan, peerGroupLabel, peerHbbsStatus, peerHbbsStatusKey, peerHbbsStatusTagType,
  peerIsMatched, peerOwnerLabel, peerStatusActionDisabled, summarizeAssignOutcomes, summarizeDeleteOutcomes,
  summarizeImportResults,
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

test('unverified assignments resolve only when the save names the owner', () => {
  const row = { row_id: 9, user_id: 5, group_id: 3, assignment_state: 1 }
  // Same owner and group: naming the owner is the only way out of unverified.
  assert.deepEqual(peerAssignPayload(row, 5, 3), { row_id: 9, user_id: 5 })
  // A group-only save must not verify or clear the owner as a side effect.
  assert.deepEqual(peerAssignPayload(row, 5, 4), { row_id: 9, group_id: 4 })
  // A changed owner is always named.
  assert.deepEqual(peerAssignPayload(row, 6, 3), { row_id: 9, user_id: 6 })
  // An explicit 0 clears the owner and the state of a row that had one.
  assert.deepEqual(peerAssignPayload(row, 0, 3), { row_id: 9, user_id: 0 })
  // An ownerless unverified row is fail-closed: an unchanged save, or a verify
  // request with no owner to name, must never clear its state.
  const ownerless = { ...row, user_id: 0 }
  assert.deepEqual(peerAssignPayload(ownerless, 0, 3), { row_id: 9 })
  assert.deepEqual(peerAssignPayload(ownerless, 0, 3, true), { row_id: 9 })
  assert.deepEqual(peerAssignPayload(ownerless, 0, 4), { row_id: 9, group_id: 4 })
  // Selecting an owner for it verifies the assignment.
  assert.deepEqual(peerAssignPayload(ownerless, 6, 3), { row_id: 9, user_id: 6 })
  // Verified rows stay change-only.
  assert.deepEqual(peerAssignPayload({ ...row, assignment_state: 2 }, 5, 3), { row_id: 9 })
  // The explicit verify control sends the owner together with the new group.
  assert.deepEqual(peerAssignPayload(row, 5, 4, true), { row_id: 9, user_id: 5, group_id: 4 })
})

test('bulk assignment plan resolves tri-state selections with single-dialog semantics', () => {
  const rows = [
    { row_id: 1, id: 'a', user_id: 5, group_id: 3, assignment_state: 1 },
    { row_id: 2, id: 'b', user_id: 6, group_id: 4, assignment_state: 2 },
  ]
  // Nothing selected: the unverified row is resolved by naming its owner,
  // while the verified row has no changes.
  const keep = peerBulkAssignPlan(rows, { userId: PEER_ASSIGN_KEEP, groupId: PEER_ASSIGN_KEEP })
  assert.deepEqual(keep.map(item => item.payload), [{ row_id: 1, user_id: 5 }, { row_id: 2 }])
  assert.deepEqual(keep.map(item => item.unchanged), [false, true])
  // A group-only change never verifies or clears the owner.
  assert.deepEqual(peerBulkAssignPlan(rows, { userId: PEER_ASSIGN_KEEP, groupId: 9 }).map(item => item.payload),
    [{ row_id: 1, group_id: 9 }, { row_id: 2, group_id: 9 }])
  // Explicit verify names the unverified row's own owner together with the group.
  assert.deepEqual(peerBulkAssignPlan(rows, { userId: PEER_ASSIGN_KEEP, groupId: 9, verifyOwner: true }).map(item => item.payload),
    [{ row_id: 1, user_id: 5, group_id: 9 }, { row_id: 2, group_id: 9 }])
  // An explicit owner is named for every row, even one that already has it.
  assert.deepEqual(peerBulkAssignPlan(rows, { userId: 7, groupId: PEER_ASSIGN_KEEP }).map(item => item.payload),
    [{ row_id: 1, user_id: 7 }, { row_id: 2, user_id: 7 }])
  const sameOwner = peerBulkAssignPlan(rows, { userId: 6, groupId: 4 })
  assert.deepEqual(sameOwner.map(item => item.payload), [{ row_id: 1, user_id: 6, group_id: 4 }, { row_id: 2 }])
  assert.equal(sameOwner[1].unchanged, true)
  // Explicit 0 clears both.
  assert.deepEqual(peerBulkAssignPlan(rows, { userId: 0, groupId: 0 }).map(item => item.payload),
    [{ row_id: 1, user_id: 0, group_id: 0 }, { row_id: 2, user_id: 0, group_id: 0 }])
  assert.deepEqual(peerBulkAssignPlan(undefined), [])
  // Omitted selections mean "keep": a call without userId must never resolve
  // to 0 and clear every owner.
  assert.deepEqual(peerBulkAssignPlan(rows).map(item => item.payload), keep.map(item => item.payload))
  assert.deepEqual(peerBulkAssignPlan([{ row_id: 3, user_id: 5, group_id: 3 }], { groupId: 9 }).map(item => item.payload),
    [{ row_id: 3, group_id: 9 }])
  // An ownerless unverified row is never cleared by an unchanged save or by
  // the verify option (there is no owner to name).
  const ownerless = [{ row_id: 3, user_id: 0, group_id: 4, assignment_state: 1 }]
  assert.deepEqual(peerBulkAssignPlan(ownerless).map(item => item.payload), [{ row_id: 3 }])
  assert.equal(peerBulkAssignPlan(ownerless)[0].unchanged, true)
  assert.deepEqual(peerBulkAssignPlan(ownerless, { verifyOwner: true }).map(item => item.payload), [{ row_id: 3 }])
  assert.deepEqual(peerBulkAssignPlan(ownerless, { groupId: 9 }).map(item => item.payload),
    [{ row_id: 3, group_id: 9 }])
})

test('bulk assignment summary never folds failures or unverified rows into success', () => {
  const summary = summarizeAssignOutcomes([
    { row: { row_id: 1 }, result: 'assigned' },
    { row: { row_id: 2 }, result: 'unverified', owner: 0 },
    { row: { row_id: 3 }, result: 'cleared' },
    { row: { row_id: 4 }, result: 'unchanged' },
    { row: { row_id: 5 }, result: 'failed', reason: 'Item not found' },
  ])
  assert.equal(summary.total, 5)
  assert.equal(summary.assigned, 1)
  assert.equal(summary.cleared, 1)
  assert.equal(summary.unverified, 1)
  assert.equal(summary.unchanged, 1)
  assert.equal(summary.failed, 1)
  assert.equal(summarizeAssignOutcomes(undefined).failed, 0)
  assert.equal(summarizeAssignOutcomes([{ result: 'failed' }]).assigned, 0)
  assert.equal(summarizeAssignOutcomes([{ result: 'unverified' }]).unverified, 1)
})

test('assignment state is a read-only classification', () => {
  assert.equal(peerAssignmentStateKey(0), 'PeerAssignmentNone')
  assert.equal(peerAssignmentStateKey(1), 'PeerAssignmentUnverified')
  assert.equal(peerAssignmentStateKey(2), 'PeerAssignmentVerified')
  assert.equal(peerAssignmentStateKey(9), 'DashboardUnknown')
  assert.notEqual(peerAssignmentStateTagType(1), peerAssignmentStateTagType(2))
})

test('owner and group cells resolve names and keep unknown ids visible', () => {
  const users = [{ id: 1, username: 'alice' }, { id: 2, username: 'bob' }]
  const groups = [{ id: 3, name: 'Office' }]
  assert.equal(peerOwnerLabel(1, users), 'alice')
  assert.equal(peerOwnerLabel('2', users), 'bob')
  assert.equal(peerOwnerLabel(3, users), '#3')
  assert.equal(peerOwnerLabel(1, []), '#1')
  for (const empty of [0, null, undefined, '']) assert.equal(peerOwnerLabel(empty, users), null, String(empty))
  assert.equal(peerGroupLabel(3, groups), 'Office')
  assert.equal(peerGroupLabel(4, groups), '#4')
  assert.equal(peerGroupLabel(3, undefined), '#3')
  for (const empty of [0, null, undefined]) assert.equal(peerGroupLabel(empty, groups), null, String(empty))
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
