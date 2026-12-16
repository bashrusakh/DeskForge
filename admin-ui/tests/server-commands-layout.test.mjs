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

test('simple tab command cards use a responsive equal-height grid', () => {
  const control = src('views/rustdesk/control.vue')
  const usage = src('views/rustdesk/usage.vue')
  const styles = src('styles/style.scss')
  const gridMarkup = control.match(/<div class="command-card-grid"[\s\S]*?<\/div>/)?.[0] || ''
  for (const tag of ['<RelayServers', '<alwaysUseRelay', '<mustLogin', '<usage', '<blocklist', '<blacklist']) {
    assert.match(gridMarkup, new RegExp(tag), tag)
  }
  assert.doesNotMatch(control, /<el-space wrap :aria-busy="checkingCapabilities">/)
  const grid = rule(control.slice(control.indexOf('<style')), '.command-card-grid')
  assert.match(grid, /display:\s*grid/)
  assert.match(grid, /grid-template-columns:\s*repeat\(auto-fit,\s*minmax\(320px,\s*1fr\)\)/)
  assert.match(grid, /gap:\s*16px/)
  assert.match(grid, /align-items:\s*stretch/)
  assert.match(grid, /grid-auto-rows:\s*1fr/)

  assert.doesNotMatch(usage, /width:\s*500px|\.simple-card\s*\{/)
  assert.doesNotMatch(control.slice(control.indexOf('<style')), /\.simple-card\s*\{/)
  const card = rule(styles, '.simple-card')
  assert.match(card, /display:\s*flex/)
  assert.match(card, /flex-direction:\s*column/)
  assert.match(card, /height:\s*100%/)
  assert.match(card, /min-width:\s*0/)
  assert.match(card, /width:\s*auto/)
  assert.match(card, /margin:\s*0/)
  assert.match(rule(styles, '.simple-card .el-card__body'), /flex:\s*1 1 auto/)
  assert.match(rule(styles, '.simple-card .el-form'), /flex:\s*1 1 auto/)
})

test('command card headers pair localized titles with muted technical identifiers', () => {
  const cards = [
    ['views/rustdesk/relay_servers.vue', /T\('CommandRelayServers'\)/, /class="card-tech">RELAY</],
    ['views/rustdesk/RuntimeToggle.vue', /T\(name === 'MUST_LOGIN' \? 'CommandMustLogin' : 'CommandAlwaysRelay'\)/, /\{\{\s*name\s*\}\}/],
    ['views/rustdesk/usage.vue', /T\('CommandUsage'\)/, /USAGE/],
    ['views/rustdesk/blocklist.vue', /T\('CommandBlocklist'\)/, /BLOCK_LIST/],
    ['views/rustdesk/blacklist.vue', /T\('CommandBlacklist'\)/, /BLACK_LIST/],
  ]
  for (const [path, title, tech] of cards) {
    const text = src(path)
    assert.match(text, /class="card-header"/, path)
    assert.match(text, /class="card-title"[^>]*>[\s\S]*?class="card-tech"/, path)
    assert.match(text, title, path)
    assert.match(text, tech, path)
  }
  const tech = rule(src('styles/style.scss'), '.simple-card .card-tech')
  assert.match(tech, /color:\s*var\(--color-muted\)/)
  assert.match(tech, /font-size:\s*11px/)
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
  assert.match(usage, /\{\s*prop:\s*'3',\s*label:\s*'HIGHEST',\s*type:\s*'number'\s*\}/)
  assert.match(usage, /<data-table/)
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
    assert.match(text, /mutate\(form\.remove_cmd, 'all'\)/, path)
  }
  assert.equal(count(src('views/rustdesk/blocklist.vue'), /form\.remove_cmd, 'all'/g), 1)
})
