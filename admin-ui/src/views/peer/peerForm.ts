export interface PeerForm {
  row_id: number
  cpu: string
  hostname: string
  id: string
  memory: string
  os: string
  username: string
  uuid: string
  version: string
  alias: string
  // Administrator-owned metadata; see peerUpdatePayload for how it is sent.
  note: string
  // Read-only projection fields, displayed but never edited.
  match_state: number
  guid: string | null
  quarantine_reason: string
  last_hbbs_seen: number
  last_online_time: number
  last_sysinfo_at: number
  presence: string
}

// Each open starts from the same complete set of editable fields. Identity,
// owner and device group are not editable here: the group changes only through
// the audited Assign dialog.
export function createPeerForm (row: Record<string, unknown> = {}): PeerForm {
  const form: PeerForm = {
    row_id: 0,
    cpu: '',
    hostname: '',
    id: '',
    memory: '',
    os: '',
    username: '',
    uuid: '',
    version: '',
    alias: '',
    note: '',
    match_state: 0,
    guid: null,
    quarantine_reason: '',
    last_hbbs_seen: 0,
    last_online_time: 0,
    last_sysinfo_at: 0,
    presence: 'unknown',
  }
  for (const key of Object.keys(form) as (keyof PeerForm)[]) {
    const value = row[key]
    if (value != null) Object.assign(form, { [key]: value })
  }
  return form
}

// The update endpoint distinguishes an omitted note (keep) from an explicit
// empty string (clear). Send note only when the administrator changed it: an
// untouched field must never overwrite a concurrent update, while clearing the
// textarea sends the explicit empty string.
export function peerUpdatePayload (form: PeerForm, originalNote = ''): Partial<PeerForm> {
  const payload: Partial<PeerForm> = { ...form }
  if ((payload.note ?? '') === (originalNote ?? '')) delete payload.note
  return payload
}
