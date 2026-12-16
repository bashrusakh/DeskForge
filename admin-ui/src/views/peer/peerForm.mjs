// Each open starts from the same complete set of editable fields.
export function createPeerForm(row = {}) {
  const form = {
    row_id: 0,
    group_id: null,
    cpu: '',
    hostname: '',
    id: '',
    memory: '',
    os: '',
    username: '',
    uuid: '',
    version: '',
    alias: '',
    // Read-only projection fields, displayed but never edited.
    match_state: 0,
    guid: null,
    quarantine_reason: '',
    last_hbbs_seen: 0,
    last_online_time: 0,
    last_sysinfo_at: 0,
    presence: 'unknown',
  }
  for (const key of Object.keys(form)) {
    if (row[key] != null) form[key] = row[key]
  }
  return form
}
