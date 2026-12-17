export function createContactDraft() {
  return {
    row_id: 0, alias: '', forceAlwaysRelay: false, hash: '', hostname: '',
    id: '', loginName: '', online: false, password: '', platform: '',
    rdpPort: '', rdpUsername: '', sameServer: false, tags: [], user_id: null,
    user_ids: [], username: '', collection_id: null,
  }
}

export function contactDraftFromPeer(peer) {
  const os = String(peer.os ?? '').toLowerCase()
  const platform = os.includes('windows') ? 'Windows'
    : os.includes('android') ? 'Android'
    : os.includes('linux') ? 'Linux'
    : os.includes('mac') ? 'Mac OS' : ''
  return {
    ...createContactDraft(),
    id: peer.id ?? '',
    username: peer.username ?? '',
    hostname: peer.hostname ?? '',
    platform,
  }
}

// Identity of the credential, independent of editable contact metadata.
export function contactCredentialScope(contact) {
  return JSON.stringify([contact.id ?? '', contact.user_id ?? null, contact.collection_id ?? null])
}

export function clearContactCredentials(contact) {
  contact.hash = ''
  contact.password = ''
}
