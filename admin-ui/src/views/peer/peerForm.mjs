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
  }
  for (const key of Object.keys(form)) {
    if (row[key] != null) form[key] = row[key]
  }
  return form
}
