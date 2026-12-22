import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { createContactDraft, contactDraftFromPeer, contactCredentialScope, clearContactCredentials } from '../src/views/address_book/contactDraft.ts'
import { createLatestListLoader } from '../src/utils/serverSort.ts'
import { ownerId, collectionId, reloadScopedOptions, directoryIssue } from '../src/views/address_book/contactDirectoryScope.ts'

test('owner and collection parsing distinguishes no scope from default collection', () => {
  for (const invalid of [null, undefined, '', '2abc', '1.2', ['1'], 0, -1, Infinity]) assert.equal(ownerId(invalid), null)
  assert.equal(ownerId('17'), 17)
  assert.equal(collectionId(0), 0)
  assert.equal(collectionId('0'), 0)
  assert.equal(collectionId(null), null)
})
test('clearing scope invalidates pending options and late failures', async () => {
  const state = { list: [], total: 0, loading: false, error: false }
  const query = { page: 1, page_size: 10, user_id: 1 }
  const pending = []
  const load = createLatestListLoader(query, state, params => new Promise((resolve, reject) => pending.push({ params, resolve, reject })))
  const first = reloadScopedOptions(load, true)
  assert.equal(state.loading, true)
  reloadScopedOptions(load, false)
  assert.deepEqual(state, { list: [], total: 0, loading: false, error: false, refreshing: false })
  pending[0].resolve({ code: 0, data: { list: [{ id: 8 }], total: 1 } })
  await first
  assert.deepEqual(state.list, [])
  const old = reloadScopedOptions(load, true)
  query.user_id = 2
  const fresh = reloadScopedOptions(load, true)
  pending[2].resolve({ code: 0, data: { list: [{ id: 9 }], total: 1 } })
  await fresh
  pending[1].reject(new Error('late'))
  await old
  assert.deepEqual(state.list, [{ id: 9 }])
  assert.equal(state.error, false)
})
test('deep-link owner loads scoped collections; filter changes do not clear edit tags', () => {
  const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
  const view = src('views/address_book/index.vue')
  const repo = src('views/address_book/index.ts')
  assert.match(view, /applyRouteOwner\(route.query\?\.user_id\)/)
  assert.match(view, /return changeQueryUser\(listQuery.user_id\)/)
  const filter = repo.slice(repo.indexOf('const changeQueryUser'), repo.indexOf('const changeUserForUpdate'))
  assert.match(filter, /collectionListQuery.user_id = ownerId\(val\)/)
  assert.doesNotMatch(filter, /tagListRes|formData/)
  assert.match(repo, /collectionId\(tagListQuery.collection_id\) !== null/)
  assert.match(repo, /loadFormTags.reset\(\)/)
  for (const path of ['views/address_book/index.vue','views/my/address_book/index.vue','views/peer/createABForm.vue','views/my/peer/index.vue']) {
    assert.match(src(path), /<directory-feedback :state="collectionListResForUpdate" @retry="getCollectionListForUpdate"/)
    assert.match(src(path), /<directory-feedback :state="tagListRes" @retry="getTagList"/)
  }
})

test('submit feedback distinguishes pending, failed and ready options', () => {
  assert.equal(directoryIssue({ loading: true }, {}), 'TableLoading')
  assert.equal(directoryIssue({ loading: true }, { error: true }), 'FailedToLoad')
  assert.equal(directoryIssue({ loading: false, error: false }), null)
})

test('real repository isolates filter/form scope and retry retains edited tags', async () => {
  const calls = []
  const pending = []
  const makeOptions = kind => {
    const listQuery = { page: 1, page_size: 10, user_id: null, collection_id: null }
    const listRes = { list: [], total: 0, loading: false, error: false }
    const getList = createLatestListLoader(listQuery, listRes, query => new Promise((resolve, reject) => {
      pending.push({ kind, query, resolve, reject })
    }))
    return { listQuery, listRes, getList }
  }
  const src = readFileSync(new URL('../src/views/address_book/index.ts', import.meta.url), 'utf8')
  const script = new Bun.Transpiler({ loader: 'ts' }).transformSync(src.replace(/^import .*$/gm, '').replace(/^export /gm, ''))
  const ok = async () => ({ code: 0, data: { list: [], total: 0 } })
  const context = {
    reactive: x => x, ref: value => ({ value }),
    computed: fn => ({ get value() { return fn() } }), watch: () => {},
    createLatestListLoader, createContactDraft, contactDraftFromPeer, contactCredentialScope, clearContactCredentials,
    ownerId, collectionId, reloadScopedOptions, directoryIssue,
    useCollectionRepositories: () => makeOptions('collections'),
    useTagRepositories: () => makeOptions('tags'),
    admin_list: ok, admin_create: ok, admin_remove: ok, admin_update: ok,
    my_list: ok, my_create: ok, my_remove: ok, my_update: ok,
    ElMessage: { warning: key => calls.push(key), success: () => {} },
    T: key => key, simpleData: ok,
  }
  vm.createContext(context)
  vm.runInContext(script + "\n globalThis.repo = useRepositories('admin');", context)
  const repo = context.repo
  const settle = (entry, rows = []) => entry.resolve({ code: 0, data: { list: rows, total: rows.length } })
  repo.changeQueryUser(17)
  assert.equal(pending[0].query.user_id, 17)
  repo.toAdd()
  repo.formData.id = 'device-1'
  const first = repo.changeUserForUpdate(23)
  assert.equal(pending[1].query.user_id, 23)
  assert.equal(pending[2].query.user_id, 23)
  assert.equal(pending[2].query.collection_id, 0)
  await repo.submit()
  assert.equal(calls.at(-1), 'TableLoading')
  settle(pending[0], [{ id: 8 }])
  settle(pending[1], [{ id: 9 }])
  pending[2].reject(Error('offline'))
  await first
  assert.equal(repo.tagListRes.error, true)
  repo.formData.tags = ['existing']
  const retry = repo.getTagList()
  assert.equal(pending[3].query.user_id, 23)
  assert.equal(pending[3].query.collection_id, 0)
  settle(pending[3], [{ name: 'existing' }])
  await retry
  assert.deepEqual(repo.formData.tags, ['existing'])
  assert.equal(repo.tagListRes.error, false)
  const filter = repo.changeQueryUser(null)
  await filter
  assert.deepEqual(repo.formData.tags, ['existing'])
  assert.equal(repo.tagListQuery.user_id, 23)
  assert.equal(repo.collectionListRes.list.length, 0)
})
