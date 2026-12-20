// Layout invariants for the Custom Client settings groups (UI-16/UI-17,
// UIC-10/UIC-11): one divided list per group, one control per row, control
// beside its label, shared inner measures. Behavior stays covered by
// custom-client-validation.test.mjs.
import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const style = (text, selector) => {
  const match = text.match(new RegExp(selector.replaceAll('.', '\\.') + '\\s*\\{([^}]*)\\}'))
  assert.ok(match, selector)
  return match[1]
}

test('shared measure tokens bound content without a per-view page cap', () => {
  const styles = src('styles/style.scss')
  assert.match(styles, /--measure-form-control:\s*520px/, 'the 520px control reference is preserved')
  assert.match(styles, /--measure-form:\s*\d+px/)
  const view = src('views/custom-client/index.vue')
  // Page width stays owned by the shell: no max-width on the root view.
  assert.doesNotMatch(style(view, '.custom-client'), /max-width/)
  // The field grid and its controls use the shared measures.
  assert.match(view, /\.builder-fields\s*\{[\s\S]*?max-width:\s*var\(--measure-form\)/)
  assert.match(view, /max-width:\s*var\(--measure-form-control\)/)
})

test('settings primitives keep the control in the label group', () => {
  const list = src('components/ui/SettingsList.vue')
  const row = src('components/ui/SettingsRow.vue')
  const listCss = style(list, '.settings-list')
  assert.match(listCss, /display:\s*flex/)
  assert.match(listCss, /flex-direction:\s*column/)
  assert.match(listCss, /max-width:\s*var\(--measure-form\)/)
  // One divided list: only the boundary between rows draws a rule.
  assert.match(list, /\.settings-row \+ \.settings-row\)\s*\{[^}]*border-top:\s*1px solid var\(--color-border\)/)
  const rowCss = style(row, '.settings-row')
  assert.match(rowCss, /gap:/)
  assert.doesNotMatch(rowCss, /space-between/, 'the control must not be justified away from its label')
  assert.ok(row.indexOf('settings-row__label') < row.indexOf('settings-row__control'),
    'the control follows the label in DOM order')
  assert.match(row, /<info-hint v-if="hint" :label="label">\{\{ hint \}\}<\/info-hint>/)
})

test('every builder switch lives in exactly one settings row of a settings list', () => {
  const view = src('views/custom-client/index.vue')
  const template = view.slice(0, view.lastIndexOf('</template>'))
  const rows = [...template.matchAll(/<settings-row\b[\s\S]*?<\/settings-row>/g)].map(match => match[0])
  assert.ok(rows.length > 0)
  for (const row of rows) {
    assert.equal([...row.matchAll(/<el-switch\b/g)].length, 1, 'a settings row carries exactly one control')
  }
  // No switch survives outside a settings row, so none sits in the field grid.
  const withoutRows = template.replace(/<settings-row\b[\s\S]*?<\/settings-row>/g, '')
  assert.doesNotMatch(withoutRows, /<el-switch\b/)
  // Every row belongs to a divided list, not to a bare div.
  const withoutLists = template.replace(/<settings-list\b[\s\S]*?<\/settings-list>/g, '')
  assert.doesNotMatch(withoutLists, /<settings-row\b/)
  // Every switch keeps its accessible name.
  for (const [tag] of template.matchAll(/<el-switch\b[^>]*>/g)) {
    assert.match(tag, /:aria-label="T\('/)
  }
  assert.doesNotMatch(view, /builder-setting-row/)
})

test('settings hints and dependency bindings are preserved', () => {
  const view = src('views/custom-client/index.vue')
  const hints = [...view.matchAll(/:hint="T\('([^']+)'\)"/g)].map(match => match[1]).sort()
  assert.deepEqual(hints, [
    'BuilderAllowLogonScreenPasswordHint',
    'BuilderCycleMonitorHint',
    'BuilderDisableChangeIdHint',
    'BuilderDisableChangePermanentPasswordHint',
    'BuilderHideStopServiceHint',
    'BuilderMainWindowAlwaysOnTopHint',
    'BuilderOneWayClipboardRedirectionHint',
    'BuilderOneWayFileTransferHint',
    'BuilderUpdateNotificationHint',
    'BuilderXOfflineHint',
    'HideConnectionManagementHint',
  ].sort())
  // hide_cm and pass_approve_mode keep their compatibility handlers.
  assert.match(view, /v-model="form\.hide_cm"[^>]*@change="onHideConnectionManagementChange"/)
  assert.match(view, /v-model="form\.pass_approve_mode"[\s\S]*?@change="onApproveModeChange"/)
  // The permission switches stay behind the same custom-mode condition.
  assert.match(view, /<settings-list v-if="form\.permissions_type === 'custom'">/)
})

test('short enumerations are content-sized and text fields keep the field measure', () => {
  const view = src('views/custom-client/index.vue')
  assert.doesNotMatch(view, /style="width:100%"/)
  assert.match(view, /\.builder-field--short :deep\(\.el-select\)\s*\{[^}]*--el-select-width:\s*max-content/)
  for (const label of ['Platform', 'Version', 'PasswordApproveMode', 'PermissionType', 'Theme', 'Direction']) {
    assert.match(view, new RegExp(`class="builder-field--short"[^>]*:label="T\\('${label}'\\)"`), label)
  }
  // The permanent password is a text field, so it stays within the control measure.
  assert.doesNotMatch(view, /<el-form-item class="builder-field--full" :label="T\('PermanentPassword'\)"/)
})
