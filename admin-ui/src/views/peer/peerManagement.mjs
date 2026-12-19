// All Devices management helpers. They keep the API contract's nullable and
// per-row values explicit so the view never renders an absent value as a
// positive state.

// HBBS registration status marker: 0 enabled, 1 disabled. The marker is
// nullable and only meaningful together with hbbs_status_at.
export const PEER_STATUS_ENABLED = 0
export const PEER_STATUS_DISABLED = 1

// peerHbbsStatus classifies the registration status projection. An absent
// marker or a zero confirmation instant is unknown, never enabled.
export function peerHbbsStatus(row) {
  const confirmedAt = row?.hbbs_status_at
  if (!Number.isSafeInteger(confirmedAt) || confirmedAt <= 0) return 'unknown'
  if (row?.hbbs_status === PEER_STATUS_ENABLED) return 'enabled'
  if (row?.hbbs_status === PEER_STATUS_DISABLED) return 'disabled'
  return 'unknown'
}

export function peerHbbsStatusKey(state) {
  if (state === 'enabled') return 'PeerStatusEnabled'
  if (state === 'disabled') return 'PeerStatusDisabled'
  return 'DashboardUnknown'
}

// Unknown uses its own neutral style and must never look like enabled.
export function peerHbbsStatusTagType(state) {
  if (state === 'enabled') return 'success'
  if (state === 'disabled') return 'danger'
  return 'info'
}

// A status command is redundant only for the already-confirmed state; an
// unknown state keeps both directions available.
export function peerStatusActionDisabled(row, status) {
  const state = peerHbbsStatus(row)
  return (status === PEER_STATUS_ENABLED && state === 'enabled') ||
    (status === PEER_STATUS_DISABLED && state === 'disabled')
}

// Status, delete and assignment commands are defined only for a matched HBBS
// registration (the API rejects the others).
export function peerIsMatched(row) {
  return row?.match_state === 1
}

// peerAssignPayload sends only the fields the operator changed. An explicit 0
// (clear) is a real change and is included; unchanged fields keep their value.
export function peerAssignPayload(row, userId, groupId) {
  const payload = { row_id: row?.row_id }
  if (Number(userId) !== (Number(row?.user_id) || 0)) payload.user_id = Number(userId)
  if (Number(groupId) !== (Number(row?.group_id) || 0)) payload.group_id = Number(groupId)
  return payload
}

export function peerAssignmentStateKey(state) {
  if (state === 0) return 'PeerAssignmentNone'
  if (state === 1) return 'PeerAssignmentUnverified'
  if (state === 2) return 'PeerAssignmentVerified'
  return 'DashboardUnknown'
}

export function peerAssignmentStateTagType(state) {
  if (state === 2) return 'success'
  if (state === 1) return 'warning'
  return 'info'
}

// summarizeDeleteOutcomes keeps every per-row outcome: a batch response is not
// a generic success. complete is true only when every requested row was
// confirmed deleted.
export function summarizeDeleteOutcomes(outcomes) {
  const rows = Array.isArray(outcomes) ? outcomes.filter(item => item && typeof item === 'object') : []
  const count = result => rows.filter(item => item.result === result).length
  const deleted = count('deleted')
  return {
    rows,
    total: rows.length,
    deleted,
    unknown: count('unknown'),
    notFound: count('not_found'),
    complete: rows.length > 0 && deleted === rows.length,
  }
}

export function deleteOutcomeLine(outcome) {
  const id = outcome?.id || `#${outcome?.row_id ?? '?'}`
  const reason = outcome?.reason ? ` (${outcome.reason})` : ''
  return `${id}: ${outcome?.result || 'unknown'}${reason}`
}

export function deleteOutcomeMessageKey(outcome) {
  if (outcome?.result === 'not_found') return 'PeerDeleteNotFound'
  if (outcome?.result !== 'deleted') return 'PeerDeleteUnknown'
  if (outcome?.reason === 'already_gone') return 'PeerDeleteAlreadyGone'
  if (outcome?.reason === 'already_absent') return 'PeerDeleteAlreadyAbsent'
  return 'PeerDeleteDone'
}

// summarizeImportResults counts the API's per-row import results. A row is a
// success only when it is "updated"; not_found (unknown id), invalid and error
// stay visible failures.
export function summarizeImportResults(results) {
  const rows = Array.isArray(results) ? results.filter(item => item && typeof item === 'object') : []
  const count = result => rows.filter(item => item.result === result).length
  const updated = count('updated')
  return {
    rows,
    total: rows.length,
    updated,
    notFound: count('not_found'),
    invalid: count('invalid'),
    error: count('error'),
    failed: rows.length - updated,
    failures: rows.filter(item => item.result !== 'updated'),
  }
}
