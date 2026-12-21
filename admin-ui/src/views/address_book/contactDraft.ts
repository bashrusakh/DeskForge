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
