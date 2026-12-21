export interface PeerForm {
  row_id: number
  group_id: number | null
  cpu: string
  hostname: string
  id: string
  memory: string
  os: string
  username: string
  uuid: string
  version: string
  alias: string
}

// Each open starts from the same complete set of editable fields.
export function createPeerForm (row: Record<string, unknown> = {}): PeerForm {
  const form: PeerForm = {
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
  for (const key of Object.keys(form) as (keyof PeerForm)[]) {
    const value = row[key]
    if (value != null) Object.assign(form, { [key]: value })
  }
  return form
}
