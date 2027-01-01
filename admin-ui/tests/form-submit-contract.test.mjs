import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('audited filter forms route button and implicit submit through the same handler', () => {
  const bar = src('components/ui/FilterBar.vue')
  assert.match(bar, /<el-form[^>]*@submit\.prevent="\$emit\('filter'\)"/)
  assert.match(bar, /native-type="submit"/)
  for (const path of ['views/user/index.vue', 'views/address_book/collection.vue']) {
    const text = src(path)
    assert.match(text, /<filter-bar[^>]*@filter="handlerQuery"/, path)
  }
})

test('dialog body prevents unhandled native navigation and audited edit forms explicitly submit', () => {
  for (const name of ['AppDialog', 'AppDrawer']) {
    assert.match(src('components/ui/' + name + '.vue'), /__body" @submit\.prevent>/)
  }
  for (const path of ['views/group/index.vue', 'views/group/deviceGroupList.vue', 'views/my/address_book/collection.vue', 'views/address_book/collection.vue', 'views/org/userEdit.vue', 'views/org/deviceGroups.vue']) {
    assert.match(src(path), /@submit\.prevent="submit"/, path)
  }
  assert.match(src('views/org/users.vue'), /@submit\.prevent="submitResetPassword"/)
  assert.match(src('views/org/devices.vue'), /@submit\.prevent="submitAssign"/)
  assert.match(src('views/organizations/index.vue'), /@submit\.prevent="submitForm"/)
  assert.match(src('views/organizations/index.vue'), /@submit\.prevent="submitDelete"/)
  assert.match(src('views/rustdesk/relay_servers.vue'), /@submit\.prevent="save"/)
  assert.match(src('views/address_book/collection.ts'), /if \(submitting\.value\) return/)
})
