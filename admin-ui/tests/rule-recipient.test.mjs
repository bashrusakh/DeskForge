import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const source = readFileSync(new URL('../src/views/address_book/rule.ts', import.meta.url), 'utf8')
const begin = source.indexOf('  const submitting = ref(false)')
const end = source.indexOf('  const changeGId = ', begin)

test('grant waits for the current recipient list and rejects stale picker results', async () => {
  assert.ok(begin >= 0 && end > begin)
  const requests = []
  const grants = []
  const context = {
    ref: value => ({ value }),
    TYPE_U: 1, TYPE_G: 2,
    api_type: 'my',
    apis: { my: {
      groupUsers: () => new Promise(resolve => requests.push(resolve)),
      create: async payload => { grants.push(payload); return { code: 0 } },
    } },
    formData: { id: 0, collection_id: 7, user_id: 1, type: 1, rule: 1, u_id: 2 },
    formVisible: { value: true },
    ElMessage: { success() {}, warning() {} },
    T: value => value,
    getList() {},
  }
  vm.createContext(context)
  const script = new Bun.Transpiler({ loader: 'ts' }).transformSync(source.slice(begin, end))
  vm.runInContext(script + '\n globalThis.api = { submit, getGroupUsers, recipientsError, recipientsLoading };', context)
  const api = context.api
  const older = api.getGroupUsers()
  const current = api.getGroupUsers()
  await api.submit()
  assert.equal(grants.length, 0)
  requests[1]({ code: 0, data: { groups: [], users: [{ id: 3 }] } })
  await current
  requests[0]({ code: 0, data: { groups: [], users: [{ id: 2 }] } })
  await older
  await api.submit()
  assert.equal(grants.length, 0, 'older response cannot authorize obsolete recipient')
  context.formData.u_id = 3
  const refresh = api.getGroupUsers()
  await api.submit()
  assert.equal(grants.length, 0, 'grant blocked while refreshing')
  requests[2]({ code: 101, data: { groups: [], users: [{ id: 3 }] } })
  await refresh
  assert.equal(api.recipientsError.value, true)
  await api.submit()
  assert.equal(grants.length, 0)
  const retry = api.getGroupUsers()
  requests[3]({ code: 0, data: { groups: [], users: [{ id: 3 }] } })
  await retry
  await api.submit()
  assert.equal(grants.length, 1)
  assert.equal(grants[0].to_id, 3)
})
