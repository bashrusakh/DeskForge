import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('shared control geometry uses the approved size scale', () => {
  const style = src('styles/style.scss')
  for (const [name, value] of Object.entries({ small: 24, default: 32, large: 40 })) {
    assert.match(style, new RegExp('--control-size-' + name + ': ' + value + 'px'))
  }
  assert.match(style, /--control-icon-size: 16px/)
  assert.match(style, /--control-radius: 10px/)
  assert.match(style, /--table-row-height: 44px/)
  assert.match(style, /--el-component-size: var\(--control-size-default\)/)
})

test('contextual help has a keyboard-operable target and preserves help content', () => {
  const hint = src('components/ui/InfoHint.vue')
  const settings = src('views/server/ProductSettingsEditor.vue')
  assert.match(hint, /<button type="button"[^>]+:aria-label="label"/)
  assert.match(hint, /:trigger="\['hover', 'focus'\]"/)
  assert.match(hint, /:enterable="true"/)
  assert.match(hint, /event.key === 'Escape'/)
  assert.match(hint, /v-click-outside:\[content\]="dismiss"/)
  assert.match(hint, /@before-hide="unlisten"/)
  assert.doesNotMatch(hint, /stopPropagation|preventDefault|onEscape, true/)
  assert.match(hint, /onBeforeUnmount\(unlisten\)/)
  assert.match(settings, /<info-hint[\s\S]*?ProductDesiredSource[\s\S]*?ProductActiveSource[\s\S]*?<\/info-hint>/)
  assert.match(settings, /v-if="criticalHelp.has\(field.name\)"/)
})
