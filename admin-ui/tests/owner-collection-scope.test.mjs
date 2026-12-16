import test from 'node:test'
import assert from 'node:assert/strict'
import { createLatestListLoader } from '../src/utils/serverSort.mjs'
import { loadOwnerCollections, changeCollectionOwner } from '../src/views/tag/ownerCollectionScope.mjs'
import { createCollectionForm } from '../src/views/address_book/collectionForm.mjs'

const response = id => ({ code: 0, data: { list: [{ id }], total: 1 } })
const directory = () => {
  const query = { page: 1, page_size: 10 }
  const state = { list: [], total: 0, loading: false, error: false }
  const load = createLatestListLoader(query, state, async params => response(params.user_id))
  return { query, state, load }
}

test('collection edit starts with the existing owner; create clears it', () => {
  assert.deepEqual(createCollectionForm('admin', { id: 8, name: 'office', user_id: 7 }), { id: 8, name: 'office', user_id: 7 })
  assert.deepEqual(createCollectionForm('admin'), { id: 0, name: '', user_id: null })
  assert.deepEqual(createCollectionForm('my', { id: 8, name: 'office', user_id: 7 }), { id: 8, name: 'office' })
})

test('filter and editor collection scopes remain independent', async () => {
  const filter = { collection_id: 9 }
  const form = { collection_id: 18 }
  const a = directory(), b = directory()
  await changeCollectionOwner(filter, a.query, a.load, 1, null)
  assert.equal(filter.collection_id, null)
  assert.equal(form.collection_id, 18)
  await loadOwnerCollections(b.query, b.load, 2)
  assert.equal(form.collection_id, 18)
  assert.deepEqual(a.state.list, [{ id: 1 }])
  assert.deepEqual(b.state.list, [{ id: 2 }])
  filter.collection_id = 9
  await changeCollectionOwner(form, b.query, b.load, 3, 0)
  assert.equal(form.collection_id, 0)
  assert.equal(filter.collection_id, 9)
  assert.deepEqual(b.state.list, [{ id: 3 }])
  assert.deepEqual(a.state.list, [{ id: 1 }])
})

test('clearing owner invalidates in-flight collection results', async () => {
  const query = { page: 1, page_size: 10 }
  const state = { list: [], total: 0, loading: false, error: false }
  let resolve
  const load = createLatestListLoader(query, state, () => new Promise(r => { resolve = r }))
  const pending = loadOwnerCollections(query, load, 7)
  loadOwnerCollections(query, load, null)
  resolve(response(7))
  await pending
  assert.deepEqual(state, { list: [], total: 0, loading: false, error: false, refreshing: false })
  assert.equal(query.user_id, null)
})
