import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { sharePasswordRequired, confirmedShareToken } from '../src/views/address_book/components/shareValidation.ts'

test('password validation rejects empty input without changing password bytes', () => {
  for (const value of ['', undefined, null, 0]) assert.equal(sharePasswordRequired(value), true)
  for (const value of ['abc', ' abc ', ' ', '密码']) assert.equal(sharePasswordRequired(value), false)
})
test('only a successful envelope with a usable token creates a share link', () => {
  assert.equal(confirmedShareToken({ code: 0, data: { share_token: 'token' } }), 'token')
  for (const value of [null, {}, { code: 1, data: { share_token: 'token' } }, { code: 0, data: {} }, { code: 0, data: { share_token: ' ' } }]) assert.equal(confirmedShareToken(value), null)
})
test('share dialog provides title, pending close protection, inline validation and fresh state', () => {
  const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
  const page = src('views/my/address_book/index.vue')
  const form = src('views/address_book/components/shareByWebClient.vue')
  assert.match(page, /:title="T\('ShareByWebClient'\)"/)
  assert.match(page, /:loading="sharePending"/)
  assert.match(page, /<shareByWebClient v-if="shareToWebClientVisible"/)
  assert.match(form, /@submit.prevent="submitShare"/)
  assert.match(form, /passwordInput.value\?\.focus\(\)/)
  assert.match(form, /if \(loading.value \|\| link.value\) return/)
  assert.match(form, /if \(!mounted \|\| current !== generation\) return/)
  assert.match(form, /formData.password = ''\s+emits\('success'\)/)
  for (const [path, title] of [['index.vue','Contacts'],['collection.vue','Collections']]) {
    const source = src('views/address_book/' + path)
    assert.equal(source.match(new RegExp(':title="T\\(\'' + title + '\'\\)"','g'))?.length, 1)
  }
  for (const lang of ['en','ru','zh_CN']) {
    const locale = JSON.parse(src('utils/i18n/' + lang + '.json'))
    assert.ok(locale.Contacts.One)
    assert.ok(locale.Collections.One)
    assert.ok(locale.ShareCreationUnconfirmed.One)
  }
})

function shareFixture(request) {
  const events = []
  let changeId, unmount
  let passwordFocus = 0, linkFocus = 0
  const source = readFileSync(new URL('../src/views/address_book/components/shareByWebClient.vue', import.meta.url), 'utf8')
  const script = new Bun.Transpiler({ loader: 'ts' })
    .transformSync(source.match(/<script setup[^>]*>([\s\S]*?)<\/script>/)[1])
    .replace(/^\s*import .*$/gm, '')
  const context = {
    defineProps: () => ({ id: 'device-1' }),
    defineEmits: () => (...args) => events.push(args),
    ref: value => ({ value }), reactive: value => value,
    computed: fn => ({ get value() { return fn() } }),
    watch: (fn, cb) => { changeId = cb },
    onBeforeUnmount: cb => { unmount = cb },
    nextTick: () => Promise.resolve(),
    shareByWebClient: request, sharePasswordRequired, confirmedShareToken,
    getV2ShareUrl: token => '/webclient/#/?share_token=' + token,
    T: key => key, handleClipboard: () => {},
  }
  vm.createContext(context)
  vm.runInContext(script + '\n globalThis.api = { props, formData, link, loading, failed, passwordError, passwordInput, shareLinkInput, submitShare, cancel };', context)
  const api = context.api
  api.passwordInput.value = { focus() { passwordFocus++ } }
  api.shareLinkInput.value = { focus() { linkFocus++ } }
  return { api, events, changeId: id => { api.props.id = id; changeId() }, unmount: () => unmount(), passwordFocus: () => passwordFocus, linkFocus: () => linkFocus }
}
test('real share handler focuses required password, guards duplicate submit and focuses the resulting link', async () => {
  let resolve, requests = 0, payload
  const f = shareFixture(value => { requests++; payload = value; return new Promise(r => { resolve = r }) })
  await f.api.submitShare()
  assert.equal(requests, 0)
  assert.equal(f.api.passwordError.value, true)
  assert.equal(f.passwordFocus(), 1)
  f.api.formData.password = ' exact password '
  const pending = f.api.submitShare()
  await f.api.submitShare()
  f.api.cancel()
  assert.equal(requests, 1)
  assert.equal(payload.password, ' exact password ')
  assert.equal(payload.credential_format, 'password')
  assert.equal(f.api.loading.value, true)
  assert.equal(f.events.some(e => e[0] === 'cancel'), false)
  resolve({ code: 0, data: { share_token: 'confirmed' } })
  await pending
  assert.equal(f.api.link.value, '/webclient/#/?share_token=confirmed')
  assert.equal(f.api.formData.password, '')
  assert.equal(f.linkFocus(), 1)
  assert.equal(f.api.loading.value, false)
  await f.api.submitShare()
  assert.equal(requests, 1)
})
test('unconfirmed and obsolete responses cannot expose a link for the wrong device', async () => {
  const failed = shareFixture(async () => ({ code: 0, data: {} }))
  failed.api.formData.password = 'password'
  await failed.api.submitShare()
  assert.equal(failed.api.failed.value, true)
  assert.equal(failed.api.link.value, '')
  assert.equal(failed.api.loading.value, false)

  let resolve
  const obsolete = shareFixture(() => new Promise(r => { resolve = r }))
  obsolete.api.formData.password = 'password'
  const pending = obsolete.api.submitShare()
  obsolete.changeId('device-2')
  resolve({ code: 0, data: { share_token: 'old-token' } })
  await pending
  assert.equal(obsolete.api.formData.id, 'device-2')
  assert.equal(obsolete.api.link.value, '')
  assert.equal(obsolete.api.loading.value, false)
  assert.equal(obsolete.events.some(e => e[0] === 'success'), false)
})
