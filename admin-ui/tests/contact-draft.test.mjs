import test from 'node:test'
import assert from 'node:assert/strict'
import { createContactDraft, contactDraftFromPeer } from '../src/views/address_book/contactDraft.mjs'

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
