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

test('dashboard uses a compact quick-connect card without duplicate header context', () => {
  const dashboard = src('views/index/index.vue')
  const header = src('layout/components/header.vue')
  assert.equal(count(dashboard, /<h1\b/g), 1)
  assert.match(dashboard, /<h1[^>]*>\{\{\s*T\('DashboardConnectTitle'\)\s*\}\}<\/h1>/)
  assert.doesNotMatch(dashboard, /RemoteAccessConsole|panel-kicker|quick-connect-panel/)
  assert.equal(count(header, /T\('RemoteAccessConsole'\)/g), 1)
  assert.match(dashboard, /class="quick-connect-card"/)
  assert.match(dashboard, /class="quick-connect-form"/)
  assert.match(dashboard, /T\('DashboardDeviceId'\)/)
  assert.match(dashboard, /T\('DashboardConnect'\)/)
  assert.match(dashboard, /T\('ConfigWebClient'\)/)
  const actions = dashboard.match(/<div class="quick-actions">[\s\S]*?<\/div>/)?.[0] || ''
  for (const key of ['AllDevices', 'Users', 'LoginHistory', 'ServerConfig']) {
    assert.match(actions, new RegExp(`T\\('${key}'\\)`), key)
  }
  assert.equal(count(dashboard, /<el-button\b[^>]*\btext\b[^>]*\bsize="small"/g), 4)
  assert.equal(count(dashboard, /T\('AllDevices'\)/g), 1)
  assert.doesNotMatch(dashboard, /overview-grid|overview-card|DashboardAccountActivity|linear-gradient/)
  assert.doesNotMatch(dashboard, /T\('DashboardIdInventory'\)/)
  assert.match(dashboard, /class="kpi-tile" :title="T\('DashboardIdInventoryHelp'\)"/)
  assert.match(dashboard, /class="kpi-tile" :title="T\('DashboardApiInventoryHelp'\)"/)
  const style = dashboard.slice(dashboard.indexOf('<style'))
  assert.doesNotMatch(style, /::after|quick-connect-panel/)
  assert.match(rule(style, '.quick-connect-card'), /--el-card-padding:/)
})

test('dashboard KPI strip keeps online/total context and snapshot controls', () => {
  const dashboard = src('views/index/index.vue')
  assert.equal(count(dashboard, /class="kpi-tile"/g), 6)
  assert.match(dashboard, /<section class="kpi-panel" :aria-label="T\('DashboardOverview'\)" :aria-busy="statsSnapshot\.loading">/)
  assert.match(dashboard, /\{\{\s*stats\.online_ids \?\? '—'\s*\}\}\s*\/\s*\{\{\s*stats\.registered_ids \?\? '—'\s*\}\}/)
  assert.match(dashboard, /\{\{\s*stats\.online_peers \?\? '—'\s*\}\}\s*\/\s*\{\{\s*stats\.total_peers \?\? '—'\s*\}\}/)
  for (const key of [
    'HBBSOnlineIDs', 'HBBSRegisteredIDs', 'APIOnlineDevices', 'APIDevices',
    'TotalUsers', 'TotalGroups', 'RecentLogins', 'TotalLogins',
  ]) {
    assert.match(dashboard, new RegExp(`T\\('${key}'\\)`), key)
  }
  assert.match(dashboard, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('DashboardOverview'\)"/)
  assert.match(dashboard, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('LoginHistory'\)"/)
  assert.equal(count(dashboard, /T\('DashboardReceivedAt', \{ time: statsSnapshot\.receivedAt \|\| '—' \}\)/g), 1)
  assert.equal(count(dashboard, /T\('DashboardReceivedAt', \{ time: logsSnapshot\.receivedAt \|\| '—' \}\)/g), 1)
  for (const key of ['DashboardRefreshFailedPrevious', 'FailedToLoad', 'DashboardLoading']) {
    assert.match(dashboard, new RegExp(`'${key}'`), key)
  }
  assert.match(dashboard, /:loading="statsSnapshot\.loading" :disabled="statsSnapshot\.loading"/)
  assert.match(dashboard, /:loading="logsSnapshot\.loading" :disabled="logsSnapshot\.loading"/)
  assert.match(dashboard, /const loadStats = createSnapshotLoader\(statsSnapshot, fetchStats, readDashboardStats\)/)
})

test('server health renders compact probes and two-column relay/login history slot', () => {
  const health = src('components/dashboard/ServerHealth.vue')
  const dashboard = src('views/index/index.vue')
  assert.equal(count(health, /class="health-chip status-card"/g), 2)
  assert.equal(count(health, /<connection-pulse\b/g), 2)
  assert.equal(count(health, /class="status-addr"/g), 2)
  assert.match(health, /<slot name="aside" \/>/)
  assert.match(health, /class="sessions-bw-row"/)
  for (const key of ['DashboardRelayActivity', 'DashboardRefreshCadence', 'DashboardRelayControls', 'DashboardSeconds', 'refreshNow']) {
    assert.match(health, new RegExp(key), key)
  }
  const columns = rule(health.slice(health.indexOf('<style')), '.health-columns')
  assert.match(columns, /grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/)
  assert.match(columns, /align-items:\s*stretch/)
  assert.match(health, /@media \(max-width: 1024px\)[\s\S]*?\.health-columns\s*\{\s*grid-template-columns:\s*minmax\(0,\s*1fr\)/)
  const row = rule(health.slice(health.indexOf('<style')), '.health-row')
  assert.match(row, /grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/)
  assert.match(rule(health.slice(health.indexOf('<style')), '.health-chip'), /border-radius:\s*999px/)

  const aside = dashboard.slice(dashboard.indexOf('<template #aside>'), dashboard.indexOf('</server-health>'))
  assert.match(aside, /T\('LoginHistory'\)/)
  assert.match(aside, /T\('DashboardViewHistory'\)/)
  assert.match(aside, /class="activity-list"/)
  assert.match(aside, /T\('DashboardNoActivity'\)/)
  assert.match(aside, /log\.created_at \|\| '—'/)
  assert.match(aside, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('LoginHistory'\)"/)
})

test('dashboard layout uses theme tokens and avoids hardcoded colors', () => {
  for (const path of ['views/index/index.vue', 'components/dashboard/ServerHealth.vue']) {
    const text = src(path)
    assert.doesNotMatch(text, /#[0-9a-fA-F]{3,8}\b/, path)
    assert.match(text, /var\(--color-/, path)
  }
  const health = src('components/dashboard/ServerHealth.vue')
  assert.match(rule(health.slice(health.indexOf('<style')), '.status-addr'), /color:\s*var\(--color-text\)/)
})
