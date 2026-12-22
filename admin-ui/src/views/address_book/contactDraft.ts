export interface ContactDraft {
  row_id: number
  alias: string
  forceAlwaysRelay: boolean
  hash: string
  hostname: string
  id: string
  loginName: string
  online: boolean
  password: string
  platform: string
  rdpPort: string
  rdpUsername: string
  sameServer: boolean
  tags: string[]
  user_id: number | null
  user_ids: number[]
  username: string
  collection_id: number | null
}

export function createContactDraft (): ContactDraft {
  return {
    row_id: 0, alias: '', forceAlwaysRelay: false, hash: '', hostname: '',
    id: '', loginName: '', online: false, password: '', platform: '',
    rdpPort: '', rdpUsername: '', sameServer: false, tags: [], user_id: null,
    user_ids: [], username: '', collection_id: null,
  }
}

const text = (value: unknown): string => typeof value === 'string' ? value : ''
const flag = (value: unknown): boolean => value === true
const count = (value: unknown): number =>
  typeof value === 'number' && Number.isFinite(value) ? value : 0
const optionalId = (value: unknown): number | null =>
  typeof value === 'number' && Number.isFinite(value) ? value : null
const textList = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : []
const idList = (value: unknown): number[] =>
  Array.isArray(value) ? value.filter((item): item is number => typeof item === 'number') : []

// Hydrate the editable draft from one address-book row. The response view is
// typed field by field so a missing or malformed value falls back to the draft
// default instead of entering the form as an unknown; stored credentials are
// never part of a row view and stay empty for the user to re-enter.
export function contactDraftFromRow (row: Record<string, unknown>): ContactDraft {
  return {
    row_id: count(row.row_id),
    alias: text(row.alias),
    forceAlwaysRelay: flag(row.forceAlwaysRelay),
    hash: '',
    hostname: text(row.hostname),
    id: text(row.id),
    loginName: text(row.loginName),
    online: flag(row.online),
    password: '',
    platform: text(row.platform),
    rdpPort: text(row.rdpPort),
    rdpUsername: text(row.rdpUsername),
    sameServer: flag(row.sameServer),
    tags: textList(row.tags),
    user_id: optionalId(row.user_id),
    user_ids: idList(row.user_ids),
    username: text(row.username),
    collection_id: optionalId(row.collection_id),
  }
}

export interface PeerIdentity {
  os?: unknown
  id?: unknown
  username?: unknown
  hostname?: unknown
  [key: string]: unknown
}

export function contactDraftFromPeer (peer: PeerIdentity): ContactDraft {
  const os = String(peer.os ?? '').toLowerCase()
  const platform = os.includes('windows') ? 'Windows'
    : os.includes('android') ? 'Android'
    : os.includes('linux') ? 'Linux'
    : os.includes('mac') ? 'Mac OS' : ''
  return {
    ...createContactDraft(),
    id: (peer.id ?? '') as string,
    username: (peer.username ?? '') as string,
    hostname: (peer.hostname ?? '') as string,
    platform,
  }
}

// Identity of the credential, independent of editable contact metadata.
export function contactCredentialScope (contact: Partial<ContactDraft>): string {
  return JSON.stringify([contact.id ?? '', contact.user_id ?? null, contact.collection_id ?? null])
}

export function clearContactCredentials (contact: ContactDraft): void {
  contact.hash = ''
  contact.password = ''
}
