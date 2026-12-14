import test from 'node:test'
import assert from 'node:assert/strict'
import { createPeerForm } from '../src/views/peer/peerForm.mjs'

test('first edit loads alias; a new form never inherits previous metadata', () => {
  const form = createPeerForm({ row_id: 42, id: '123', alias: 'Office', hostname: 'host', user_id: 9 })
  assert.equal(form.alias, 'Office')
  assert.equal(form.row_id, 42)
  assert.equal('user_id' in form, false)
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
