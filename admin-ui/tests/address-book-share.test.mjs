import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { sharePasswordRequired, confirmedShareToken } from '../src/views/address_book/components/shareValidation.mjs'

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
    assert.equal(source.match(new RegExp(':title="T\\(\'' + title + '\'\\)"','g'))?.length, 2)
  }
  for (const lang of ['en','ru','zh_CN']) {
    const locale = JSON.parse(src('utils/i18n/' + lang + '.json'))
    assert.ok(locale.Contacts.One)
    assert.ok(locale.Collections.One)
    assert.ok(locale.ShareCreationUnconfirmed.One)
  }
})
