import test from 'node:test'
import assert from 'node:assert/strict'
import { applyServerSort, sortableColumn, createLatestListLoader } from '../src/utils/serverSort.mjs'

test('sort changes preserve filters and delegate page reset to the existing query handler', () => {
  const query = { page: 4, page_size: 20, username: 'test', sort_by: 'username', sort_order: 'asc' }
  let reloads = 0
  const reload = () => { reloads++; query.page = 1 }
  const fields = ['username', 'nickname']
  assert.equal(applyServerSort(query, { prop: 'nickname', order: 'descending' }, fields, reload, 'username'), true)
  assert.deepEqual(query, { page: 1, page_size: 20, username: 'test', sort_by: 'nickname', sort_order: 'desc' })
  assert.equal(applyServerSort(query, { prop: 'nickname', order: 'descending' }, fields, reload), false)
  assert.equal(applyServerSort(query, { prop: 'password', order: 'ascending' }, fields, reload), false)
  assert.equal(reloads, 1)
  assert.equal(applyServerSort(query, { order: null }, fields, reload, 'username'), true)
  assert.equal(query.sort_by, 'username')
})

test('only allowlisted columns request server sorting', () => {
  assert.equal(sortableColumn({ prop: 'hostname' }, ['hostname']).sortable, 'custom')
  assert.equal(sortableColumn({ prop: 'version' }, ['hostname']).sortable, undefined)
})

test('a late response cannot overwrite a more recent sort', async () => {
  const query = { page: 1, sort_by: 'name', sort_order: 'asc' }
  const state = { list: [], total: 0 }
  const requests = []
  const load = createLatestListLoader(query, state, params => new Promise(resolve => requests.push({ params, resolve })))
  const first = load()
  query.sort_order = 'desc'
  const second = load()
  assert.equal(requests[0].params.sort_order, 'asc')
  requests[1].resolve({ code: 0, data: { total: 2, list: [{ name: 'Z' }] } })
  await second
  requests[0].resolve({ code: 0, data: { total: 2, list: [{ name: 'A' }] } })
  await first
  assert.deepEqual(state.list, [{ name: 'Z' }])
  assert.equal(state.loading, false)
})

test('failed current requests do not display stale rows as newly sorted data', async () => {
  const state = { list: [{ id: 1 }], total: 0 }
  const load = createLatestListLoader({}, state, async () => { throw new Error('offline') })
  await load()
  // The rows were never an accepted snapshot for this query.
  assert.deepEqual(state.list, [])
  assert.equal(state.error, true)
  assert.equal(state.loading, false)
})

test('an omitted user list beyond the last page is a legitimate empty result', async () => {
  const state = { list: [{ id: 1 }], total: 3 }
  const load = createLatestListLoader({ page: 2, page_size: 10 }, state, async () => ({ code: 0, data: { total: 1 } }))
  await load()
  assert.equal(state.error, false)
  assert.deepEqual(state.list, [])
  assert.equal(state.total, 1)
})

test('late asynchronous row enrichment cannot replace newer sorted rows', async () => {
  const state = { list: [], total: 0 }
  const query = { sort_order: 'asc' }
  let release
  let started
  const startedPromise = new Promise(resolve => { started = resolve })
  const load = createLatestListLoader(query, state,
    async params => ({ code: 0, data: { total: 1, list: [{ name: params.sort_order }] } }),
    async rows => {
      if (rows[0].name === 'asc') {
        started()
        await new Promise(resolve => { release = resolve })
      }
      return rows
    })
  const first = load()
  await startedPromise
  query.sort_order = 'desc'
  await load()
  release()
  await first
  assert.deepEqual(state.list, [{ name: 'desc' }])
  assert.equal(state.loading, false)
})

test('chronological reset restores descending order without clearing filters', () => {
  const query = { page: 4, sort_by: 'expired_at', sort_order: 'asc', user_id: 17 }
  applyServerSort(query, { order: null }, ['created_at', 'expired_at'], () => { query.page = 1 }, 'created_at', 'desc')
  assert.deepEqual(query, { page: 1, sort_by: 'created_at', sort_order: 'desc', user_id: 17 })
})

test('failed list refresh is recoverable and late failure cannot clear successful retry', async () => {
  const state = { list: [{ id: 1 }], total: 1 }
  const requests = []
  const load = createLatestListLoader({ page: 1, page_size: 10 }, state,
    () => new Promise(resolve => requests.push(resolve)))
  const failed = load()
  requests[0]({ code: 500, data: null })
  await failed
  assert.equal(state.error, true)
  assert.deepEqual(state.list, [])
  const older = load()
  const retry = load()
  requests[2]({ code: 0, data: { total: 1, list: [{ id: 2 }] } })
  await retry
  requests[1]({ code: 500, data: null })
  await older
  assert.equal(state.error, false)
  assert.equal(state.loading, false)
  assert.deepEqual(state.list, [{ id: 2 }])
})

test('same-query refresh keeps the accepted rows and count until a new result settles', async () => {
  const state = { list: [], total: 0 }
  const query = { page: 1, page_size: 10, user_id: 7, sort_by: 'name', sort_order: 'asc' }
  const pending = []
  const load = createLatestListLoader(query, state, () => new Promise(resolve => pending.push(resolve)))
  const first = load()
  pending[0]({ code: 0, data: { list: [{ id: 1 }], total: 12 } })
  await first
  const rows = state.list
  const refresh = load()
  assert.equal(state.loading, true)
  assert.equal(state.refreshing, true)
  assert.equal(state.list, rows)
  assert.equal(state.total, 12)
  pending[1]({ code: 0, data: { list: [{ id: 2 }], total: 10 } })
  await refresh
  assert.deepEqual(state.list, [{ id: 2 }])
  assert.equal(state.total, 10)
  assert.equal(state.refreshing, false)
  assert.equal(state.loading, false)
})

test('changed query and scope never retain prior rows; reset and late requests cannot restore them', async () => {
  const state = { list: [], total: 0 }
  const query = { page: 1, page_size: 10, user_id: 7, sort_order: 'asc' }
  const pending = []
  const load = createLatestListLoader(query, state, () => new Promise(resolve => pending.push(resolve)))
  const ok = id => ({ code: 0, data: { list: [{ id }], total: 1 } })
  const first = load()
  pending[0](ok(7))
  await first
  const refresh = load()
  assert.equal(state.refreshing, true)
  query.user_id = 8
  const changed = load()
  assert.deepEqual(state.list, [])
  assert.equal(state.refreshing, false)
  pending[1](ok(70))
  await refresh
  assert.deepEqual(state.list, [])
  assert.equal(state.loading, true)
  pending[2](ok(8))
  await changed
  assert.deepEqual(state.list, [{ id: 8 }])
  const retry = load()
  assert.equal(state.refreshing, true)
  load.reset()
  pending[3](ok(80))
  await retry
  assert.deepEqual(state.list, [])
  assert.equal(state.loading, false)
  assert.equal(state.refreshing, false)
})

test('an unsuccessful same-query refresh keeps the accepted snapshot, and retry recovers', async () => {
  const state = { list: [], total: 0 }
  let response = { code: 0, data: { list: [{ id: 1 }], total: 1 } }
  const load = createLatestListLoader({}, state, async () => response)
  await load()
  response = { code: 500, data: null }
  const failed = load()
  assert.equal(state.refreshing, true)
  assert.deepEqual(state.list, [{ id: 1 }])
  await failed
  assert.equal(state.error, true)
  // The failure marks the snapshot stale; it neither clears the last usable
  // rows nor rewrites the count as a fabricated zero.
  assert.deepEqual(state.list, [{ id: 1 }])
  assert.equal(state.total, 1)
  // The retry keeps them visible while it reloads.
  response = { code: 0, data: { list: [{ id: 2 }], total: 2 } }
  const retry = load()
  assert.equal(state.refreshing, true)
  assert.deepEqual(state.list, [{ id: 1 }])
  await retry
  assert.equal(state.error, false)
  assert.deepEqual(state.list, [{ id: 2 }])
  assert.equal(state.total, 2)
  response = { code: 0, data: { list: [], total: 0 } }
  await load()
  assert.equal(state.error, false)
  const refreshEmpty = load()
  assert.equal(state.refreshing, true, 'an accepted empty result is still a snapshot')
  await refreshEmpty
  assert.equal(state.refreshing, false)
})

test('a failed changed-query load never restores rows from the previous query', async () => {
  const state = { list: [], total: 0 }
  const query = { page: 1 }
  let response = { code: 0, data: { list: [{ id: 1 }], total: 5 } }
  const load = createLatestListLoader(query, state, async () => response)
  await load()
  query.page = 2
  response = { code: 500, data: null }
  await load()
  assert.equal(state.error, true)
  assert.deepEqual(state.list, [])
  assert.equal(state.loading, false)
})
