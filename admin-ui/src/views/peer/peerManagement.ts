// All Devices management helpers. They keep the API contract's nullable and
// per-row values explicit so the view never renders an absent value as a
// positive state.

// The projection fields these helpers read from a peer row. The API rows are
// untyped dynamic objects, so every field is optional and nullable here.
export interface PeerManagementRow {
  row_id?: number
  id?: string
  user_id?: number | null
  group_id?: number | null
  assignment_state?: number | null
  match_state?: number | null
  hbbs_status?: number | null
  hbbs_status_at?: number | null
}

export type PeerHbbsStatus = 'enabled' | 'disabled' | 'unknown'

// HBBS registration status marker: 0 enabled, 1 disabled. The marker is
// nullable and only meaningful together with hbbs_status_at.
export const PEER_STATUS_ENABLED = 0
export const PEER_STATUS_DISABLED = 1

// peerHbbsStatus classifies the registration status projection. An absent
// marker or a zero confirmation instant is unknown, never enabled.
export function peerHbbsStatus (row: PeerManagementRow | null | undefined): PeerHbbsStatus {
  const confirmedAt = row?.hbbs_status_at
  if (typeof confirmedAt !== 'number' || !Number.isSafeInteger(confirmedAt) || confirmedAt <= 0) return 'unknown'
  if (row?.hbbs_status === PEER_STATUS_ENABLED) return 'enabled'
  if (row?.hbbs_status === PEER_STATUS_DISABLED) return 'disabled'
  return 'unknown'
}

export function peerHbbsStatusKey (state: unknown): string {
  if (state === 'enabled') return 'PeerStatusEnabled'
  if (state === 'disabled') return 'PeerStatusDisabled'
  return 'DashboardUnknown'
}

// Unknown uses its own neutral style and must never look like enabled.
export function peerHbbsStatusTagType (state: unknown): string {
  if (state === 'enabled') return 'success'
  if (state === 'disabled') return 'danger'
  return 'info'
}

// A status command is redundant only for the already-confirmed state; an
// unknown state keeps both directions available.
export function peerStatusActionDisabled (row: PeerManagementRow | null | undefined, status: number): boolean {
  const state = peerHbbsStatus(row)
  return (status === PEER_STATUS_ENABLED && state === 'enabled') ||
    (status === PEER_STATUS_DISABLED && state === 'disabled')
}

// Status, delete and assignment commands are defined only for a matched HBBS
// registration (the API rejects the others).
export function peerIsMatched (row: PeerManagementRow | null | undefined): boolean {
  return row?.match_state === 1
}

export interface PeerAssignPayload {
  row_id?: number
  user_id?: number
  group_id?: number
}

// peerAssignPayload sends only the fields the operator changed, plus the
// owner when that is the only way to resolve an unverified assignment.
// assignment_state is authoritative stored state: an omitted user_id
// preserves it, so an unverified owner stays unverified unless the owner is
// named (non-zero verifies even the current owner, 0 unassigns). A group-only
// save must not verify or clear the owner as a side effect; verifyOwner is the
// dialog's explicit intent to do both in one request.
//
// An unchanged save names the owner only to verify one that exists: naming 0
// would clear the state instead, and an ownerless unverified row is
// fail-closed. A clear therefore requires an actual owner change (an explicit
// 0 selected for a row that has an owner), never state 1 plus unchanged
// fields.
export function peerAssignPayload (
  row: PeerManagementRow | null | undefined,
  userId: unknown,
  groupId: unknown,
  verifyOwner = false,
): PeerAssignPayload {
  const payload: PeerAssignPayload = { row_id: row?.row_id }
  const owner = Number(userId) || 0
  const group = Number(groupId) || 0
  const ownerChanged = owner !== (Number(row?.user_id) || 0)
  const groupChanged = group !== (Number(row?.group_id) || 0)
  const hasOwner = Number(row?.user_id) > 0
  if (ownerChanged || (verifyOwner && owner > 0) ||
      (row?.assignment_state === 1 && !groupChanged && hasOwner)) {
    payload.user_id = owner
  }
  if (groupChanged) payload.group_id = group
  return payload
}

// PEER_ASSIGN_KEEP is the bulk dialog's "no change" selection: the row keeps
// its stored value instead of receiving an explicit 0 (clear) or a new id.
export const PEER_ASSIGN_KEEP = -1

export interface PeerBulkAssignEntry<T extends PeerManagementRow = PeerManagementRow> {
  row: T
  payload: PeerAssignPayload
  unchanged: boolean
}

// peerBulkAssignPlan resolves one bulk selection into a per-row payload using
// the same rules as the single Assign dialog. Both selections default to "keep"
// so an omitted value can never resolve to 0 and clear the stored field.
// verifyOwner names an unverified row's current owner only when the owner is
// left unchanged and the row has one; an explicit owner is named anyway, and a
// group-only save never changes the stored assignment state.
export function peerBulkAssignPlan<T extends PeerManagementRow> (rows: readonly T[] | null | undefined, {
  userId = PEER_ASSIGN_KEEP, groupId = PEER_ASSIGN_KEEP, verifyOwner = false,
}: { userId?: number; groupId?: number; verifyOwner?: boolean } = {}): PeerBulkAssignEntry<T>[] {
  const list: readonly T[] = Array.isArray(rows) ? rows as readonly T[] : []
  return list.map(row => {
    const owner = userId === PEER_ASSIGN_KEEP ? row?.user_id ?? 0 : userId
    const group = groupId === PEER_ASSIGN_KEEP ? row?.group_id ?? 0 : groupId
    const verify = verifyOwner && userId === PEER_ASSIGN_KEEP &&
      row?.assignment_state === 1 && Number(row?.user_id) > 0
    const payload = peerAssignPayload(row, owner, group, verify)
    return { row, payload, unchanged: Object.keys(payload).length === 1 }
  })
}

export interface PeerOutcome {
  result?: string
  reason?: string
  id?: string
  row_id?: number
}

export interface AssignSummary {
  rows: PeerOutcome[]
  total: number
  assigned: number
  cleared: number
  unverified: number
  unchanged: number
  failed: number
}

// summarizeAssignOutcomes counts per-row bulk assignment results. A failed or
// still-unverified row is never folded into success; a clear keeps its own
// count instead of being reported as an assignment.
export function summarizeAssignOutcomes (outcomes: unknown): AssignSummary {
  const rows = (Array.isArray(outcomes) ? outcomes : [])
    .filter((item): item is PeerOutcome => !!item && typeof item === 'object')
  const count = (result: string) => rows.filter(item => item.result === result).length
  return {
    rows,
    total: rows.length,
    assigned: count('assigned'),
    cleared: count('cleared'),
    unverified: count('unverified'),
    unchanged: count('unchanged'),
    failed: count('failed'),
  }
}

export function peerAssignmentStateKey (state: unknown): string {
  if (state === 0) return 'PeerAssignmentNone'
  if (state === 1) return 'PeerAssignmentUnverified'
  if (state === 2) return 'PeerAssignmentVerified'
  return 'DashboardUnknown'
}

export function peerAssignmentStateTagType (state: unknown): string {
  if (state === 2) return 'success'
  if (state === 1) return 'warning'
  return 'info'
}

export interface NamedEntity {
  id: number
  username?: string
  name?: string
}

// Owner and device-group cells resolve a stored id to its display name. An
// unknown id stays visible as #id instead of disappearing; 0 is no assignment
// and returns null so the view renders its own empty convention.
export function peerOwnerLabel (userId: unknown, users: readonly NamedEntity[] | null | undefined): string | null {
  const id = Number(userId) || 0
  if (!id) return null
  return users?.find(user => user.id === id)?.username || `#${id}`
}

export function peerGroupLabel (groupId: unknown, groups: readonly NamedEntity[] | null | undefined): string | null {
  const id = Number(groupId) || 0
  if (!id) return null
  return groups?.find(group => group.id === id)?.name || `#${id}`
}

export interface DeleteSummary {
  rows: PeerOutcome[]
  total: number
  deleted: number
  unknown: number
  notFound: number
  complete: boolean
}

// summarizeDeleteOutcomes keeps every per-row outcome: a batch response is not
// a generic success. complete is true only when every requested row was
// confirmed deleted.
export function summarizeDeleteOutcomes (outcomes: unknown): DeleteSummary {
  const rows = (Array.isArray(outcomes) ? outcomes : [])
    .filter((item): item is PeerOutcome => !!item && typeof item === 'object')
  const count = (result: string) => rows.filter(item => item.result === result).length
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

export function deleteOutcomeLine (outcome: PeerOutcome | null | undefined): string {
  const id = outcome?.id || `#${outcome?.row_id ?? '?'}`
  const reason = outcome?.reason ? ` (${outcome.reason})` : ''
  return `${id}: ${outcome?.result || 'unknown'}${reason}`
}

export function deleteOutcomeMessageKey (outcome: PeerOutcome | null | undefined): string {
  if (outcome?.result === 'not_found') return 'PeerDeleteNotFound'
  if (outcome?.result !== 'deleted') return 'PeerDeleteUnknown'
  if (outcome?.reason === 'already_gone') return 'PeerDeleteAlreadyGone'
  if (outcome?.reason === 'already_absent') return 'PeerDeleteAlreadyAbsent'
  return 'PeerDeleteDone'
}

export interface ImportSummary {
  rows: PeerOutcome[]
  total: number
  updated: number
  notFound: number
  invalid: number
  error: number
  failed: number
  failures: PeerOutcome[]
}

// summarizeImportResults counts the API's per-row import results. A row is a
// success only when it is "updated"; not_found (unknown id), invalid and error
// stay visible failures.
export function summarizeImportResults (results: unknown): ImportSummary {
  const rows = (Array.isArray(results) ? results : [])
    .filter((item): item is PeerOutcome => !!item && typeof item === 'object')
  const count = (result: string) => rows.filter(item => item.result === result).length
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
