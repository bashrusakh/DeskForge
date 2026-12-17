import test from 'node:test'
import assert from 'node:assert/strict'
import { createPeerForm, peerUpdatePayload } from '../src/views/peer/peerForm.mjs'

test('first edit loads alias; a new form never inherits previous metadata', () => {
  const form = createPeerForm({ row_id: 42, id: '123', alias: 'Office', hostname: 'host', user_id: 9, group_id: 3 })
  assert.equal(form.alias, 'Office')
  assert.equal(form.row_id, 42)
  assert.equal('user_id' in form, false)
  // The device group is assigned through the audited Assign dialog, not this form.
  assert.equal('group_id' in form, false)
  form.alias = 'unsaved'
  Object.assign(form, createPeerForm())
  assert.equal(form.alias, '')
  assert.equal(form.row_id, 0)
  assert.equal(form.id, '')
  assert.equal(form.hostname, '')
  Object.assign(form, createPeerForm({ row_id: 43, id: '456' }))
  assert.equal(form.alias, '')
  assert.equal(form.row_id, 43)
})

test('administrator note is sent only when changed; an empty value clears it', () => {
  const form = createPeerForm({ row_id: 1, note: 'rack 4' })
  assert.equal(form.note, 'rack 4')
  // Unchanged: omitted so the API keeps the stored value.
  assert.equal('note' in peerUpdatePayload(form, 'rack 4'), false)
  // An explicit empty string is a clear, not an omission.
  form.note = ''
  assert.equal(peerUpdatePayload(form, 'rack 4').note, '')
  // A new value replaces the stored one.
  form.note = 'new note'
  assert.equal(peerUpdatePayload(form, 'rack 4').note, 'new note')
  // A device without a note stays omitted while untouched.
  assert.equal('note' in peerUpdatePayload(createPeerForm({ row_id: 2 }), ''), false)
  // The rest of the update payload is unchanged.
  assert.equal(peerUpdatePayload(form, 'rack 4').row_id, 1)
})

test('projection fields are copied for display; ownership is never part of the form', () => {
  const row = {
    row_id: 7, id: 'abc', uuid: 'u-1', match_state: 2, guid: 'g-1', quarantine_reason: 'duplicate-guid',
    last_hbbs_seen: 10, last_online_time: 11, last_sysinfo_at: 12, presence: 'unknown', user_id: 9,
  }
  const form = createPeerForm(row)
  for (const key of ['match_state', 'guid', 'quarantine_reason', 'last_hbbs_seen', 'last_online_time', 'last_sysinfo_at', 'presence']) {
    assert.equal(form[key], row[key], key)
  }
  assert.equal('user_id' in form, false)
})
