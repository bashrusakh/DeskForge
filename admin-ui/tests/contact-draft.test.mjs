import test from 'node:test'
import assert from 'node:assert/strict'
import { createContactDraft, contactDraftFromRow, contactDraftFromPeer, contactCredentialScope, clearContactCredentials } from '../src/views/address_book/contactDraft.ts'

test('add from peer never inherits previous draft or edit state', () => {
  const form = contactDraftFromPeer({ id: 'one', username: 'operator', hostname: 'host', os: 'Windows 11' })
  Object.assign(form, { row_id: 42, alias: 'old', tags: ['old'], collection_id: 8, user_id: 7, user_ids: [7], password: 'old', hash: 'old' })
  Object.assign(form, contactDraftFromPeer({ id: 'two', os: null }))
  assert.deepEqual(form, { ...createContactDraft(), id: 'two' })
  assert.equal(contactDraftFromPeer({ os: 'Android Linux' }).platform, 'Android')
  assert.equal(contactDraftFromPeer({ os: 'macOS' }).platform, 'Mac OS')
})

test('draft collections and tags are independent arrays', () => {
  const a = createContactDraft(), b = createContactDraft()
  a.tags.push('one')
  a.user_ids.push(1)
  assert.deepEqual(b.tags, [])
  assert.deepEqual(b.user_ids, [])
})

test('row hydration keeps typed metadata and never inherits stored credentials', () => {
  const draft = contactDraftFromRow({
    row_id: 3, id: 'peer', username: 'operator', hostname: 'host', alias: 'alias',
    platform: 'Linux', tags: ['one', 2], user_id: 7, collection_id: 0,
    online: true, forceAlwaysRelay: true, hash: 'stored', password: 'stored',
  })
  assert.deepEqual(draft, {
    ...createContactDraft(), row_id: 3, id: 'peer', username: 'operator',
    hostname: 'host', alias: 'alias', platform: 'Linux', tags: ['one'],
    user_id: 7, collection_id: 0, online: true, forceAlwaysRelay: true,
  })
  assert.equal(draft.hash, '')
  assert.equal(draft.password, '')
})

test('contact credentials are bound to device, owner and collection, not metadata', () => {
  const draft = { ...createContactDraft(), id: 'peer', user_id: 7, collection_id: 0, hash: 'hash', password: 'secret' }
  const original = contactCredentialScope(draft)
  assert.equal(contactCredentialScope({ ...draft, alias: 'renamed' }), original)
  for (const change of [{ id: 'other' }, { user_id: 8 }, { collection_id: 1 }]) {
    assert.notEqual(contactCredentialScope({ ...draft, ...change }), original)
  }
  clearContactCredentials(draft)
  assert.equal(draft.hash, '')
  assert.equal(draft.password, '')
  assert.equal(contactCredentialScope(draft), original)
})
