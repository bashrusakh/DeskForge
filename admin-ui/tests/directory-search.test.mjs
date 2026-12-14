import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { loadDirectoryRows } from '../src/utils/directoryRows.mjs'

test('group selector loads all pages in stable order', async () => {
  const calls = []
  const result = await loadDirectoryRows(async query => {
    calls.push(query)
    return { code: 0, data: { total: 3, list: query.page === 1 ? [{ id: 2 }, { id: 5 }] : [{ id: 8 }] } }
  }, 2)
  assert.deepEqual(result.map(x => x.id), [2, 5, 8])
  assert.deepEqual(calls, [1,2].map(page => ({ page, page_size: 2, sort_by: 'name', sort_order: 'asc' })))
})

test('incomplete or changing directories fail explicitly', async () => {
  await assert.rejects(loadDirectoryRows(async () => ({ code: 0, data: { total: 2, list: [{ id: 1 }] } }), 2))
  await assert.rejects(loadDirectoryRows(async () => ({ code: 0, data: { total: 2, list: [{ id: 1 }] } }), 1))
  assert.deepEqual(await loadDirectoryRows(async () => ({ code: 0, data: { total: 0 } })), [])
})

test('device and group filters are sent through the paginated list query', () => {
  const src = path => readFileSync(new URL('../src/views/' + path, import.meta.url), 'utf8')
  const peer = src('peer/index.vue')
  assert.match(peer, /v-model="listQuery.group_id" filterable clearable :value-on-clear="null"/)
  assert.match(peer, /<el-option :value="0" :label="T\('UngroupedDevices'\)"/)
  assert.match(peer, /v-model="listQuery.alias"/)
  assert.match(peer, /group_id: null,/)
  for (const path of ['group/index.vue','group/deviceGroupList.vue']) {
    assert.match(src(path), /v-model="listQuery.name"/)
    assert.match(src(path), /@submit.prevent="handlerQuery"/)
  }
})

test('unavailable group directory does not trap an active filter', () => {
  const peer = readFileSync(new URL('../src/views/peer/index.vue', import.meta.url), 'utf8')
  const filter = peer.match(/<el-select v-model="listQuery.group_id"[\s\S]*?<\/el-select>/)?.[0]
  assert.ok(filter)
  assert.doesNotMatch(filter, /:disabled=/)
  assert.match(filter, /:value-on-clear="null"/)
  assert.match(filter, /:label="'#' \+ listQuery.group_id"/)
  assert.match(peer, /groupListRes.error = true\s+groupListRes.list = \[\]/)
})

test('invalid page size and changing total are rejected', async () => {
  await assert.rejects(loadDirectoryRows(() => { throw Error('must not fetch') }, 0), /page size/)
  await assert.rejects(loadDirectoryRows(async ({ page }) => ({ code: 0, data: { total: page === 1 ? 2 : 3, list: [{ id: page }] } }), 1), /Invalid directory/)
})

test('user email filters and group lookup failures are wired to the visible page', () => {
  const page = readFileSync(new URL('../src/views/user/index.vue', import.meta.url), 'utf8')
  const repo = readFileSync(new URL('../src/views/user/composables/index.js', import.meta.url), 'utf8')
  assert.match(page, /v-model="listQuery.email"/)
  assert.match(page, /<el-form inline label-position="top" @submit.prevent="handlerQuery">/)
  assert.match(repo, /email: '',/)
  assert.match(repo, /listRes.groups = await loadDirectoryRows\(groups\)/)
  assert.match(page, /v-else-if="listRes.groupsError" role="alert"/)
  assert.match(page, /\?\.name \?\? '#' \+ row.group_id/)
})
