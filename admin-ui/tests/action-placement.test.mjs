import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const style = (text, selector) => {
  const match = text.match(new RegExp(selector.replaceAll('.', '\\.') + '\\s*\\{([^}]*)\\}'))
  assert.ok(match, selector)
  return match[1]
}

test('page and device header actions stay at the start without constraining tables', () => {
  for (const [path, selector] of [
    ['components/ui/PageHeader.vue', '.page-header'],
    ['views/peer/index.vue', '.device-table-toolbar'],
  ]) {
    const css = style(src(path), selector)
    assert.match(css, /align-items:\s*flex-start/)
    assert.match(css, /flex-direction:\s*column/)
    assert.doesNotMatch(css, /space-between/)
  }
  const user = src('views/user/index.vue')
  const create = user.indexOf('@click="toAdd"')
  const exportAction = user.indexOf('@click="toExport"')
  assert.ok(create >= 0 && exportAction > create, 'views/user/index.vue')
  // Registered identity is server-owned: All Devices offers no create action.
  const peer = src('views/peer/index.vue')
  assert.equal(peer.includes('@click="toAdd"'), false)
  assert.ok(peer.includes('@click="toExport"'))
})

test('bulk actions precede the stable count in DOM and layout', () => {
  const text = src('components/ui/ActionsToolbar.vue')
  assert.ok(text.indexOf('class="actions-toolbar__buttons"') < text.indexOf('class="actions-toolbar__count"'))
  assert.match(style(text, '.actions-toolbar'), /justify-content:\s*flex-start/)
  assert.match(style(text, '.actions-toolbar__buttons'), /flex-wrap:\s*wrap/)
  assert.match(text, /class="actions-toolbar__live"[^>]*aria-live="polite"/)
})

test('bulk action labels wrap inside the Element Plus button at narrow widths', () => {
  const text = src('components/ui/ActionsToolbar.vue')
  const button = text.match(/\.actions-toolbar__buttons :deep\(\.el-button\)\s*\{([^}]*)\}/)?.[1] || ''
  const label = text.match(/\.actions-toolbar__buttons :deep\(\.el-button > span\)\s*\{([^}]*)\}/)?.[1] || ''
  assert.match(button, /min-width:\s*0/)
  assert.match(button, /max-width:\s*100%/)
  assert.match(button, /height:\s*auto/)
  assert.match(button, /white-space:\s*normal/)
  assert.match(label, /min-width:\s*0/)
  assert.match(label, /overflow-wrap:\s*anywhere/)
})

test('action groups can shrink and wrap in a narrow workspace', () => {
  for (const [path, selector] of [
    ['components/ui/PageHeader.vue', '.page-header__actions'],
    ['components/ui/ActionsToolbar.vue', '.actions-toolbar__buttons'],
    ['views/peer/index.vue', '.device-table-actions'],
  ]) {
    const css = style(src(path), selector)
    assert.match(css, /min-width:\s*0/)
    assert.match(css, /max-width:\s*100%/)
    assert.match(css, /flex-wrap:\s*wrap/)
  }
})

test('organizations management header keeps refresh secondary before create primary', () => {
  const view = src('views/organizations/index.vue')
  const header = view.slice(view.indexOf('<page-header'), view.indexOf('</page-header>'))
  assert.match(header, /T\('OrganizationManagement'\)/)
  assert.match(header, /T\('OrganizationsHelp'\)/)
  const refresh = header.indexOf("T('Refresh')")
  const create = header.indexOf("T('OrganizationsCreate')")
  assert.ok(refresh >= 0 && create > refresh)
  assert.match(header, /<el-button type="primary"[^>]*@click="openCreate"/)
})

test('organization user form keeps the primary action at the start edge within the shared measure', () => {
  const form = src('views/org/userEdit.vue')
  const footerStart = form.indexOf('<div class="org-user-form__footer">')
  assert.ok(footerStart > 0)
  const footer = form.slice(footerStart)
  const save = footer.indexOf("T('Save')")
  const cancel = footer.indexOf("T('Cancel')")
  assert.ok(save >= 0 && cancel > save)
  const css = style(form, '.org-user-form__footer')
  assert.match(css, /justify-content:\s*flex-start/)
  assert.match(form, /\.org-user-form\s*\{[^}]*max-width:\s*var\(--measure-form\)/)
})
