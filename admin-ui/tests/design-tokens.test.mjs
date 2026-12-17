import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

const block = (text, selector) => {
  const start = text.indexOf(selector)
  assert.ok(start >= 0, selector)
  const open = text.indexOf('{', start)
  let depth = 0
  for (let i = open; i < text.length; i++) {
    if (text[i] === '{') depth++
    else if (text[i] === '}' && --depth === 0) return text.slice(open + 1, i)
  }
  assert.fail(`unclosed block: ${selector}`)
}

const rule = (text, selector) => {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const match = text.match(new RegExp(escaped + '\\s*\\{([^}]*)\\}'))
  assert.ok(match, selector)
  return match[1]
}

const MONO = /font-family:\s*var\(--font-mono\)/

test('typography scale tokens drive header and section typography', () => {
  const style = src('styles/style.scss')
  const root = block(style, ':root')
  assert.match(root, /--font-size-h1:\s*24px;/)
  assert.match(root, /--font-size-section:\s*16px;/)
  assert.match(root, /--font-size-body:\s*14px;/)
  assert.match(root, /--font-size-secondary:\s*13px;/)
  assert.match(root, /--line-height-h1:/)
  assert.match(root, /--line-height-secondary:/)

  const header = src('components/ui/PageHeader.vue')
  const h1 = rule(header, 'h1')
  assert.match(h1, /font-size:\s*var\(--font-size-h1\)/)
  assert.doesNotMatch(h1, /clamp\(/)
  const subtitle = rule(header, 'p')
  assert.match(subtitle, /max-width:\s*100%/)
  assert.match(subtitle, /color:\s*var\(--color-muted\)/)
  assert.match(subtitle, /font-size:\s*var\(--font-size-secondary\)/)
  assert.match(subtitle, /text-overflow:\s*ellipsis/)
  assert.match(subtitle, /white-space:\s*nowrap/)
  assert.match(header, /<p v-if="subtitle" :title="subtitle">/)

  const section = src('components/ui/PageSection.vue')
  assert.match(rule(section, '.page-section__title'), /font-size:\s*var\(--font-size-section\)/)
  assert.match(rule(section, '.page-section__subtitle'), /font-size:\s*var\(--font-size-secondary\)/)
})

test('light and dark tokens override Element Plus surfaces, inputs and tables', () => {
  const style = src('styles/style.scss')
  const root = block(style, ':root')
  const dark = block(style, 'html[data-theme="dark"],')
  const value = (scope, name) => {
    const match = scope.match(new RegExp(name + ':\\s*([^;]+);'))
    assert.ok(match, name)
    return match[1].trim()
  }
  assert.notEqual(value(root, '--color-bg'), value(root, '--color-surface'))

  const tableTokens = [
    '--el-table-bg-color',
    '--el-table-tr-bg-color',
    '--el-table-header-bg-color',
    '--el-table-row-hover-bg-color',
    '--el-table-border-color',
    '--el-table-text-color',
    '--el-table-header-text-color',
  ]
  for (const [name, scope] of [['light', root], ['dark', dark]]) {
    for (const token of tableTokens) {
      assert.match(scope, new RegExp(token + ':\\s*var\\(--color-'), `${name} ${token}`)
    }
    assert.match(scope, /--color-input-bg:/)
    assert.match(scope, /--color-input-border:/)
    assert.match(scope, /--color-tooltip-bg:/)
    assert.match(scope, /--color-tooltip-text:/)
    assert.match(scope, /--el-input-bg-color:\s*var\(--color-input-bg\)/)
    assert.match(scope, /--el-input-border-color:\s*var\(--color-input-border\)/)
    assert.match(scope, /--el-border-color:\s*var\(--color-/)
    assert.match(scope, /--el-bg-color-overlay:\s*var\(--color-surface\)/)
    assert.match(scope, /--el-border-color-light:\s*var\(--color-border\)/)
    assert.match(scope, /--el-dialog-bg-color:\s*var\(--color-surface\)/)
    assert.match(scope, /--el-drawer-bg-color:\s*var\(--color-surface\)/)
    assert.match(scope, /--el-pagination-bg-color:\s*var\(--color-surface\)/)
  }
  assert.notEqual(value(root, '--color-tooltip-bg'), value(dark, '--color-tooltip-bg'))
  assert.notEqual(value(root, '--color-tooltip-bg'), value(root, '--color-tooltip-text'))
  assert.notEqual(value(dark, '--color-tooltip-bg'), value(dark, '--color-tooltip-text'))
  assert.match(style, /\.el-popper\.is-dark,\s*\.el-popper\.is-dark\.el-tooltip\s*\{[^}]*background:\s*var\(--color-tooltip-bg\)[^}]*color:\s*var\(--color-tooltip-text\)/)
  assert.match(style, /\.el-popper\.is-dark > \.el-popper__arrow::before,\s*\.el-popper\.is-dark\.el-tooltip > \.el-popper__arrow::before\s*\{[^}]*background:\s*var\(--color-tooltip-bg\)[^}]*border-color:\s*var\(--color-tooltip-bg\)/)

  const thead = rule(style, '.el-table thead')
  assert.doesNotMatch(thead, /text-transform:\s*uppercase/)
  assert.match(thead, /color:\s*var\(--color-muted\)/)
  assert.match(thead, /font-weight:\s*600/)
  assert.match(style, /\.el-table__fixed-right-patch\s*\{[^}]*background:\s*var\(--color-surface\)/)
  assert.match(style, /el-table-fixed-column--right[^{]*\{[^}]*background-color:\s*var\(--color-table-header-bg\)/)
})

test('message toasts use theme tokens with readable text and semantic accents', () => {
  const style = src('styles/style.scss')
  const errorToast = rule(style, '.el-message.el-message--error')
  assert.match(errorToast, /--el-message-bg-color:\s*var\(--color-surface\)/)
  assert.match(errorToast, /--el-message-border-color:\s*var\(--color-danger\)/)
  assert.match(errorToast, /--el-message-text-color:\s*var\(--color-danger\)/)

  for (const type of ['success', 'warning', 'info']) {
    const toast = rule(style, `.el-message.el-message--${type}`)
    assert.match(toast, /--el-message-bg-color:\s*var\(--color-surface\)/, type)
    assert.match(toast, /--el-message-text-color:\s*var\(--color-text\)/, type)
  }
  assert.match(rule(style, '.el-message.el-message--success'),
    /--el-message-border-color:\s*color-mix\(in srgb,\s*var\(--color-success\) 80%,\s*var\(--color-text\)\)/)
  assert.match(rule(style, '.el-message.el-message--warning'),
    /--el-message-border-color:\s*color-mix\(in srgb,\s*var\(--color-warning\) 65%,\s*var\(--color-text\)\)/)
  assert.match(rule(style, '.el-message.el-message--info'),
    /--el-message-border-color:\s*var\(--color-muted\)/)

  const iconColors = {
    success: /color:\s*color-mix\(in srgb,\s*var\(--color-success\) 80%,\s*var\(--color-text\)\)/,
    warning: /color:\s*color-mix\(in srgb,\s*var\(--color-warning\) 65%,\s*var\(--color-text\)\)/,
    info: /color:\s*var\(--color-muted\)/,
  }
  for (const [type, pattern] of Object.entries(iconColors)) {
    assert.match(rule(style, `.el-message.el-message--${type} .el-message-icon--${type}`), pattern, type)
  }

  const root = block(style, ':root')
  const dark = block(style, 'html[data-theme="dark"],')
  for (const scope of [root, dark]) {
    for (const token of ['--color-surface', '--color-text', '--color-success', '--color-warning', '--color-muted']) {
      assert.match(scope, new RegExp(token + ':\\s*(?:var\\(--color-[^)]+\\)|#[0-9a-f]{6})'), token)
    }
  }
  assert.match(root, /--color-danger:\s*#dc2626/)
  assert.match(root, /--color-surface:\s*#ffffff/)
  assert.match(dark, /--color-danger:\s*#f87171/)
  assert.match(dark, /--color-surface:\s*#111a2c/)
})

test('prose labels use UI type while code, IDs and IPs keep mono', () => {
  for (const [path, selector] of [
    ['components/ui/PageHeader.vue', '.page-header__eyebrow'],
    ['components/ui/DangerZone.vue', '.danger-zone__eyebrow'],
    ['components/dashboard/ServerHealth.vue', '.section-label'],
    ['components/dashboard/ServerHealth.vue', '.status-title'],
    ['components/dashboard/RelayActivity.vue', '.bw-label span:first-child'],
    ['components/dashboard/RelayActivity.vue', '.bw-label span:last-child'],
    ['components/dashboard/RelayActivity.vue', '.bw-footnote'],
    ['layout/components/aside.vue', '.brand-subtitle'],
    ['views/audit/fileList.vue', '.file-info-size'],
    ['views/index/index.vue', '.quick-actions-label'],
    ['views/login/login.vue', '.visual-kicker'],
    ['views/register/index.vue', '.visual-kicker'],
    ['views/oauth/login.vue', '.card-kicker'],
    ['views/oauth/bind.vue', '.card-kicker'],
    ['views/oauth/login.vue', '.impt'],
    ['views/oauth/bind.vue', '.impt'],
    ['views/rustdesk/control.vue', '.command-result-toolbar'],
  ]) {
    assert.doesNotMatch(rule(src(path), selector), MONO, `${path} ${selector}`)
  }
  for (const [path, selector] of [
    ['components/dashboard/RelayActivity.vue', '.top-ip'],
    ['components/ui/CopyableText.vue', '.copyable-text'],
    ['views/server/config.vue', 'code'],
    ['views/index/index.vue', ':deep(.el-input__wrapper)'],
    ['views/oauth/login.vue', '.impt--mono'],
    ['views/oauth/bind.vue', '.impt--mono'],
    ['views/rustdesk/control.vue', ':deep(.command-result textarea)'],
  ]) {
    assert.match(rule(src(path), selector), MONO, `${path} ${selector}`)
  }

  const control = src('views/rustdesk/control.vue')
  assert.doesNotMatch(control, /#0b1020|#d1e7ff/)
  assert.doesNotMatch(control, /var\(--(?:bg-tertiary|border-secondary|bg-secondary|text-secondary)\)/)
  assert.match(rule(control, ':deep(.command-result textarea)'), /background:\s*var\(--color-code-bg\)/)
})

test('decorative uppercase is removed from labels and table headers', () => {
  for (const [path, selector] of [
    ['components/ui/PageHeader.vue', '.page-header__eyebrow'],
    ['components/ui/DangerZone.vue', '.danger-zone__eyebrow'],
    ['layout/components/header.vue', '.header-status'],
    ['components/dashboard/ServerHealth.vue', '.section-label'],
    ['components/dashboard/ServerHealth.vue', '.status-badge'],
    ['components/dashboard/RelayActivity.vue', '.top-table th'],
    ['views/login/login.vue', '.visual-kicker'],
    ['views/login/login.vue', 'span'],
    ['views/register/index.vue', '.visual-kicker'],
    ['views/register/index.vue', 'span'],
    ['views/oauth/login.vue', '.card-kicker'],
    ['views/oauth/bind.vue', '.card-kicker'],
    ['views/index/index.vue', '.quick-actions-label'],
  ]) {
    assert.doesNotMatch(rule(src(path), selector), /text-transform:\s*uppercase/, `${path} ${selector}`)
  }
})
