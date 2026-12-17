import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const rule = (text, selector) => {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const match = text.match(new RegExp(escaped + '\\s*\\{([^}]*)\\}'))
  assert.ok(match, selector)
  return match[1]
}
const count = (text, needle) => (text.match(needle) || []).length

test('simple tab groups independent controls and gives usage full width', () => {
  const control = src('views/rustdesk/control.vue')
  const usage = src('views/rustdesk/usage.vue')
  assert.match(control, /class="command-policies"[\s\S]*?<RelayServers[\s\S]*?<alwaysUseRelay[\s\S]*?<mustLogin/)
  assert.match(control, /class="command-list-grid"[\s\S]*?<blocklist[\s\S]*?<blacklist/)
  assert.match(control, /<page-section>\s*<usage/)
  assert.doesNotMatch(control, /grid-auto-rows:\s*1fr/)
  assert.match(rule(control, '.command-groups'), /grid-template-columns:\s*1fr/)
  assert.match(rule(control, '.command-groups'), /align-items:\s*start/)
  assert.doesNotMatch(usage, /width:\s*500px/)
})
test('simple command panels disclose technical names and render readable IP lists', () => {
  for (const file of ['relay_servers', 'RuntimeToggle', 'usage', 'blocklist', 'blacklist']) {
    const markup = src('views/rustdesk/' + file + '.vue')
    assert.match(markup, /<section class="command-panel">/)
    assert.match(markup, /<h2 class="card-title">/)
    assert.doesNotMatch(markup, /<h3\b/)
    assert.match(markup, /<details class="command-details"><summary\b/)
  }
  const toggle = src('views/rustdesk/RuntimeToggle.vue')
  assert.match(toggle, /<\/details>\s*<\/div>\s*<p>\{\{ T\(name === 'MUST_LOGIN' \? 'CommandMustLoginHelp' : 'CommandAlwaysRelayHelp'\) \}\}<\/p>/)
  assert.doesNotMatch(toggle, /<details class="command-details">[^\n]*Help[^\n]*<\/details>/)
  assert.match(src('views/rustdesk/relay_servers.vue'), /<el-input v-model="form\.option"[^>]*:aria-label="T\('CommandRelayServers'\)"/)
  for (const file of ['blocklist', 'blacklist']) {
    const markup = src('views/rustdesk/' + file + '.vue')
    assert.match(markup, /<li v-for="\(ip, index\) in form.list"/)
    assert.match(markup, /CommandEmptyList/)
    assert.match(markup, /FailedToLoad/)
    assert.doesNotMatch(markup, /form.list.join\('\|'\)/)
  }
})
test('configuration tabs keep a single settings owner and nest LDAP mapping', () => {
  const editor = src('views/server/ProductSettingsEditor.vue')
  assert.match(editor, /<el-tabs v-model="activeGroup"/)
  assert.match(editor, /settingGroups.filter\(group => group.title !== 'ProductLDAPMapping'\)/)
  assert.match(editor, /<slot v-if="!snapshot && !loading && attempted" name="public-key" \/>/)
  assert.match(editor, /<slot name="public-key" \/>/)
  assert.match(editor, /const attempted = ref\(false\)/)
  assert.match(editor, /attempted\.value = true/)
  assert.match(editor, /const drafts = reactive\(\{\}\)/)
  assert.match(editor, /group.sections.flatMap/)
  assert.match(editor, /<info-hint :label=/)
  assert.match(editor, /rows\[field.name\]\.pending && rows\[field.name\]\.source !== rows\[field.name\]\.desired_source/)
  assert.doesNotMatch(editor, /<details class="setting-details">/)
  assert.match(editor, /visibleField\(item, rows\[item.name\], drafts\)/)
})

test('server pages inherit workspace width and constrain controls inside sections', () => {
  const config = src('views/server/config.vue')
  const control = src('views/rustdesk/control.vue')
  const editor = src('views/server/ProductSettingsEditor.vue')
  for (const [text, selector] of [[config, '.server-config'], [control, '.server-control-page']]) {
    const declarations = rule(text, selector)
    assert.doesNotMatch(declarations, /max-width\s*:|margin-inline\s*:\s*auto/)
    assert.match(declarations, /min-width:\s*0/)
  }
  for (const [text, selector] of [[editor, '.setting-row'], [editor, '.setting-value'], [control, '.command-policies'], [control, '.command-list-grid :deep(.command-panel)']]) {
    assert.match(rule(text, selector), /max-width\s*:/, selector)
  }
})

test('localized command titles omit parenthesized aliases and define usage in all locales', () => {
  const titles = {
    CommandRelayServers: { en: 'Relay servers', ru: 'Серверы ретрансляции', zh_CN: '中继服务器' },
    CommandMustLogin: { en: 'Require login', ru: 'Обязательный вход', zh_CN: '必须登录' },
    CommandAlwaysRelay: { en: 'Always use relay', ru: 'Всегда через relay', zh_CN: '始终使用中继' },
    CommandBlocklist: { en: 'Blocked IPs', ru: 'Блокировка IP', zh_CN: '阻止 IP' },
    CommandBlacklist: { en: 'Speed-limited IPs', ru: 'Ограничение скорости IP', zh_CN: '限速 IP' },
    CommandUsage: { en: 'Usage', ru: 'Использование', zh_CN: '使用情况' },
  }
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src('utils/i18n/' + lang + '.json'))
    for (const [key, values] of Object.entries(titles)) {
      assert.equal(catalog[key]?.One, values[lang], `${lang} ${key}`)
      assert.doesNotMatch(catalog[key].One, /[()]/, `${lang} ${key}`)
    }
  }
})

test('usage table keeps the DataTable header no-break contract and internal scroll', () => {
  const table = src('components/ui/DataTable.vue')
  const usage = src('views/rustdesk/usage.vue')
  const header = rule(table, ':deep(.data-table__table th.el-table__cell > .cell)')
  assert.match(header, /overflow-wrap:\s*normal/)
  assert.match(header, /word-break:\s*normal/)
  assert.match(header, /max-height:\s*32px/)
  assert.doesNotMatch(table, /\.data-table__table \.el-table th\.el-table__cell/)
  assert.match(usage, /\{\s*prop:\s*'3',\s*label:\s*T\('CommandUsageHighest'\),\s*type:\s*'number'\s*\}/)
  assert.match(usage, /<data-table/)
})

test('usage table localizes column headers and keeps text, date and number types', () => {
  const usage = src('views/rustdesk/usage.vue')
  const columns = [
    ['CommandUsageIp', 'text'], ['CommandUsageTime', 'date'], ['CommandUsageTotal', 'number'],
    ['CommandUsageHighest', 'number'], ['CommandUsageAvg', 'number'], ['CommandUsageSpeed', 'number'],
  ]
  columns.forEach(([key, type], index) => {
    assert.match(usage, new RegExp(`\\{\\s*prop:\\s*'${index}',\\s*label:\\s*T\\('${key}'\\),\\s*type:\\s*'${type}'\\s*\\}`))
  })
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src('utils/i18n/' + lang + '.json'))
    for (const [key] of columns) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
})

test('usage states keep one role-specific message without duplicated empty copy', () => {
  const usage = src('views/rustdesk/usage.vue')
  assert.match(usage, /<p v-if="!canSend" role="status">\{\{ T\('DashboardUnknown'\) \}\}<\/p>/)
  assert.match(usage, /<p v-else-if="failed" role="alert">\{\{ T\(loaded \? 'CommandStaleList' : 'FailedToLoad'\) \}\}<\/p>/)
  assert.match(usage, /v-if="canSend && \(loaded \|\| !failed\)"/)
  assert.match(usage, /:empty-title="T\('TableNoRecords'\)"/)
  assert.doesNotMatch(usage, /:empty-title="[^"]*(?:DashboardUnknown|FailedToLoad)/)
})

test('command capability gates and destructive confirmations remain wired', () => {
  const control = src('views/rustdesk/control.vue')
  for (const prop of [
    '<RelayServers :can-send="canSendIdServerCmd"/>',
    '<alwaysUseRelay :can-send="canSendIdServerCmd"/>',
    '<mustLogin :can-send="canControlMustLogin&&canSendIdServerCmd"/>',
    '<usage :can-send="canSendRelayServerCmd"/>',
    '<blocklist :can-send="canSendRelayServerCmd"/>',
    '<blacklist :can-send="canSendRelayServerCmd"/>',
  ]) {
    assert.ok(control.includes(prop), prop)
  }
  const toggle = src('views/rustdesk/RuntimeToggle.vue')
  assert.match(toggle, /state\.option === null/)
  assert.match(toggle, /T\('DashboardUnknown'\)/)
  assert.match(toggle, /:disabled="!canSend \|\| state\.loading \|\| state\.option === null \|\| state\.option === state\.confirmed"/)
  for (const path of ['views/rustdesk/blocklist.vue', 'views/rustdesk/blacklist.vue']) {
    const text = src(path)
    assert.match(text, /CommandClearListConfirm/, path)
    assert.match(text, /CommandClearList'/, path)
    assert.match(text, /title:\s*T\('CommandClearList'\)/, path)
    assert.match(text, /mutate\(form\.remove_cmd, 'all'\)/, path)
  }
  assert.equal(count(src('views/rustdesk/blocklist.vue'), /form\.remove_cmd, 'all'/g), 1)
})

test('IP-list mutation controls share the loading and busy gate and restore focus', () => {
  for (const path of ['views/rustdesk/blocklist.vue', 'views/rustdesk/blacklist.vue']) {
    const text = src(path)
    assert.match(text, /const actionsDisabled = computed\(\(\) => !props\.canSend \|\| loading\.value \|\| busy\.value \|\| !loaded\.value \|\| failed\.value\)/, path)
    assert.equal(count(text, /:disabled="actionsDisabled"/g), 2, path)
    assert.equal(count(text, /:disabled="actionsDisabled \|\| !form\.list\.length"/g), 2, path)
    assert.match(text, /if \(actionsDisabled\.value \|\| !option\) return/, path)
    assert.match(text, /ref="refreshButton"[^>]*@click="refresh"/, path)
    assert.match(text, /const initiatedWithFocus = event\?\.currentTarget === document\.activeElement/, path)
    assert.match(text, /if \(!form\.form_visible\) await focusRemainingControl\(\)/, path)
  }
  const usage = src('views/rustdesk/usage.vue')
  assert.match(usage, /<el-button ref="refreshButton" icon="ElIconRefresh" :loading="loading" :disabled="!canSend \|\| loading" @click="refresh">/)
  assert.match(usage, /const initiatedWithFocus = event\?\.currentTarget === document\.activeElement/)
  assert.match(usage, /if \(document\.activeElement === document\.body && el && !el\.disabled\) el\.focus\(\)/)
})

test('async command and settings actions keep focus inside their scope', () => {
  for (const path of ['views/rustdesk/relay_servers.vue', 'views/rustdesk/RuntimeToggle.vue']) {
    const text = src(path)
    assert.match(text, /import \{ keepFocusIn, restoreFocusWhenLost, triggeredWithFocus \} from '@\/utils\/focus\.mjs'/, path)
    assert.match(text, /const initiatedWithFocus = triggeredWithFocus\(event\)/, path)
    assert.match(text, /keepFocusIn\(panel\(\)\)/, path)
    assert.match(text, /restoreFocusWhenLost\(panel\(\), \[/, path)
    assert.match(text, /@click="refresh"/, path)
    assert.match(text, /const save = async \(event\)/, path)
  }
  assert.match(src('views/rustdesk/RuntimeToggle.vue'), /const switchInput = \(\) => panel\(\)\?\.querySelector\('\.el-switch__input'\)/)
  assert.match(src('views/rustdesk/relay_servers.vue'), /ref="refreshButton"[^>]*@click="refresh"/)
  assert.match(src('views/rustdesk/relay_servers.vue'), /if \(res\?\.code !== 0\) \{\s*ElMessage\.error\(T\('OperationFailed'\)\)\s*return\s*\}/)
  const editor = src('views/server/ProductSettingsEditor.vue')
  assert.match(editor, /@focusout="keepBusyFocus"/)
  assert.match(editor, /@click="discardDrafts"/)
  assert.match(editor, /@click="reset\(field, \$event\)"/)
  assert.match(editor, /const apply = event => runFocused\(event, applyChanges, origin => \[origin, activeTab\(\)\]\)/)
  assert.match(editor, /const save = \(field, event\) =>/)
  assert.match(editor, /const clearSecret = \(field, event\) => runFocused/)
  const config = src('views/server/config.vue')
  assert.match(config, /import \{ keepFocusIn, restoreFocusWhenLost, triggeredWithFocus \} from '@\/utils\/focus\.mjs'/)
  assert.match(config, /const refreshAll = async event =>/)
  const control = src('views/rustdesk/control.vue')
  assert.match(control, /const refreshCapabilities = async \(event\) =>/)
  assert.match(control, /const refreshList = async \(event\) =>/)
})

test('command views suppress the shared interceptor toast when they own error feedback', () => {
  for (const [file, calls] of [['relay_servers', 2], ['blocklist', 2], ['blacklist', 2], ['usage', 1]]) {
    const text = src('views/rustdesk/' + file + '.vue')
    assert.equal(count(text, /skipErrorMessage: true/g), calls, file)
  }
  const toggle = src('views/rustdesk/RuntimeToggle.vue')
  assert.match(toggle, /createRuntimeToggle\(state, payload => sendCmd\(payload, \{ skipErrorMessage: true \}\)/)
  const control = src('views/rustdesk/control.vue')
  assert.match(control, /sendCmd\(\{ cmd: 'h', target \}, \{ skipErrorMessage: true \}\)/)
  assert.match(control, /sendCmd\(payload, \{ skipErrorMessage: true \}\)/)
  assert.match(control, /list\(listQuery, \{ skipErrorMessage: true \}\)/)
  const api = src('api/rustdesk.js')
  assert.match(api, /export function sendCmd \(data, options = \{\}\) \{\s*return request\(\{\s*\.\.\.options,\s*url: '\/rustdesk\/sendCmd'/)
  assert.match(api, /export function list \(params, options = \{\}\) \{\s*return request\(\{\s*\.\.\.options,\s*url: '\/rustdesk\/cmdList'/)
})

test('AppDialog keeps keyboard focus inside while busy or closing', () => {
  const dialog = src('components/ui/AppDialog.vue')
  assert.match(dialog, /@focusout="onDialogFocusOut"/)
  assert.match(dialog, /@keydown="onDialogKeydown"/)
  assert.match(dialog, /const dialogOpen = ref\(props\.modelValue\)/)
  assert.match(dialog, /watch\(\(\) => props\.loading, loading => \{/)
  assert.match(dialog, /watch\(dialogOpen, open => \{/)
  assert.match(dialog, /anotherLayerFocused\(container, active\)/)
  assert.match(dialog, /if \(!items\.length\) \{\s*event\.preventDefault\(\)\s*focusElement\(container\)/)
  assert.match(dialog, /const firstDialogControl = container =>/)
})

test('changed command and settings surfaces override failing Element Plus tokens', () => {
  const control = src('views/rustdesk/control.vue')
  assert.match(control, /<el-alert type="warning"[^>]*class="mb-15 command-runtime-alert"/)
  assert.match(rule(control, '.command-runtime-alert.el-alert--warning'), /--el-alert-bg-color:\s*var\(--color-warning-soft\)/)
  assert.match(rule(control, '.command-runtime-alert.el-alert--warning'), /color:\s*var\(--color-text\)/)
  assert.match(rule(control, '.el-button--danger:not(.is-plain):not(.is-text)'), /--el-button-text-color:\s*var\(--color-surface\)/)
  assert.match(rule(control, '.el-button--danger:not(.is-plain):not(.is-text)'), /--el-button-bg-color:\s*var\(--color-danger\)/)
  assert.match(rule(control, '.el-button--danger.is-plain'), /--el-button-text-color:\s*var\(--color-danger\)/)
  assert.match(rule(control, '.el-button--danger.is-plain'), /--el-button-bg-color:\s*var\(--color-surface\)/)
  assert.match(rule(control, '.el-button--danger.is-text'), /--el-button-text-color:\s*var\(--color-danger\)/)
  const editor = src('views/server/ProductSettingsEditor.vue')
  assert.match(rule(editor, '.product-settings :deep(.el-tag--warning)'), /--el-tag-text-color:\s*var\(--color-text\)/)
  assert.match(rule(editor, '.product-settings :deep(.el-tag--warning)'), /--el-tag-bg-color:\s*var\(--color-warning-soft\)/)
})
