import { readFileSync } from 'node:fs'
import test from 'node:test'
import assert from 'node:assert/strict'
import vm from 'node:vm'

const src = path => readFileSync(new URL(path, import.meta.url), 'utf8')
const strip = path => src(path).replace(/^import .*$/gm, '').replace(/\bexport\s+/g, '')

const loadList = (path) => {
  const calls = []
  const context = {
    request: config => { calls.push(config); return Promise.resolve(config) },
  }
  const { list } = vm.runInNewContext(strip(path) + '\n;({ list })', context)
  return { list, calls }
}

test('optional list readers forward request options and keep the one-argument default', async () => {
  for (const [path, url] of [
    ['../src/api/peer.js', '/peer/list'],
    ['../src/api/my/peer.js', '/my/peer/list'],
    ['../src/api/user.js', '/user/list'],
  ]) {
    const { list, calls } = loadList(path)
    // VM-context objects have a different prototype; compare their plain data.
    assert.deepEqual(JSON.parse(JSON.stringify(await list({ page_size: 5 }))), { url, params: { page_size: 5 } })
    await list({ uuids: ['a'] }, { skipAuthRedirect: true, skipErrorMessage: true })
    assert.deepEqual(JSON.parse(JSON.stringify(calls[1])),
      { url, params: { uuids: ['a'] }, skipAuthRedirect: true, skipErrorMessage: true })
  }
})

test('background directory labels opt out of the auth redirect and error toast', async () => {
  const calls = []
  const context = {
    ref: value => ({ value }),
    fetchUsers: async (params, options) => { calls.push([params, options]); return { data: { list: [] } } },
  }
  const { loadAllUsers } = vm.runInNewContext(strip('../src/global.js') + '\n;({ loadAllUsers })', context)
  await loadAllUsers().getAllUsers()
  assert.deepEqual(JSON.parse(JSON.stringify(calls)),
    [[{ page_size: 9999 }, { skipAuthRedirect: true, skipErrorMessage: true }]])
})

test('peer enrichment on the login log opts out of the auth redirect and error toast', () => {
  assert.match(src('../src/views/login/log.js'),
    /fetchPeers\(\{ uuids \}, \{ skipAuthRedirect: true, skipErrorMessage: true \}\)/)
})
