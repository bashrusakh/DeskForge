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
  const style = dashboard.slice(dashboard.indexOf('<style'))
  assert.doesNotMatch(style, /::after|quick-connect-panel/)
  assert.match(rule(style, '.quick-connect-card'), /--el-card-padding:/)
})

test('dashboard KPI strip keeps online/total context and snapshot controls', () => {
  const dashboard = src('views/index/index.vue')
  assert.equal(count(dashboard, /class="kpi-tile"/g), 6)
  assert.match(dashboard, /<section class="kpi-panel" :aria-label="T\('DashboardOverview'\)" :aria-busy="statsSnapshot\.loading">/)
  assert.doesNotMatch(dashboard, /online_ids|registered_ids|HBBSOnlineIDs|HBBSRegisteredIDs|APIOnlineDevices|APIDevices/)
  assert.match(dashboard, /\{\{\s*stats\.online_peers \?\? '—'\s*\}\}\s*\/\s*\{\{\s*stats\.total_peers \?\? '—'\s*\}\}/)
  assert.match(dashboard, /\{\{\s*stats\.offline_peers \?\? '—'\s*\}\}\s*\/\s*\{\{\s*stats\.unknown_peers \?\? '—'\s*\}\}/)
  assert.match(dashboard, /<template v-if="presenceSnapshotAt">/)
  assert.match(dashboard, /presenceSnapshotShort && presenceSnapshotFull/)
  assert.match(dashboard, /T\('DashboardPresenceSnapshotAt', \{ time: presenceSnapshotShort \}\)/)
  assert.match(dashboard, /T\('DashboardPresenceSnapshotAt', \{ time: presenceSnapshotFull \}\)/)
  assert.match(dashboard, /DashboardPresenceSnapshotUnavailable/)
  for (const key of [
    'DeviceOnline', 'DashboardTotalDevices', 'DeviceOffline', 'DashboardUnknown',
    'TotalUsers', 'TotalGroups', 'RecentLogins', 'TotalLogins',
  ]) {
    assert.match(dashboard, new RegExp(`T\\('${key}'\\)`), key)
  }
  assert.match(dashboard, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('DashboardOverview'\)"/)
  assert.match(dashboard, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('LoginHistory'\)"/)
  for (const prefix of ['stats', 'logs']) {
    assert.match(dashboard, new RegExp(`T\\('DashboardReceivedAt', \\{ time: ${prefix}ReceivedShort \\}\\)`), prefix)
    assert.match(dashboard, new RegExp(`T\\('DashboardReceivedAt', \\{ time: ${prefix}ReceivedFull \\}\\)`), prefix)
  }
  for (const key of ['DashboardRefreshFailedPrevious', 'FailedToLoad', 'DashboardLoading']) {
    assert.match(dashboard, new RegExp(`'${key}'`), key)
  }
  assert.match(dashboard, /:loading="statsSnapshot\.loading" :disabled="statsSnapshot\.loading"/)
  assert.match(dashboard, /:loading="logsSnapshot\.loading" :disabled="logsSnapshot\.loading"/)
  assert.match(dashboard, /const loadStats = createSnapshotLoader\(statsSnapshot, fetchStats, readDashboardStats\)/)
})

test('health bar stays at the top and shares a single polling owner with relay activity', () => {
  const health = src('components/dashboard/ServerHealth.vue')
  const relay = src('components/dashboard/RelayActivity.vue')
  const dashboard = src('views/index/index.vue')
  const polling = src('components/dashboard/useServerHealth.js')
  const layout = src('layout/index.vue')
  assert.match(dashboard, /<div class="dashboard">\s*<server-health :health="health" @refresh="refreshHealth" \/>/)
  assert.match(dashboard, /<relay-activity :health="health" \/>/)
  assert.equal(count(dashboard, /useServerHealth\(\)/g), 1)
  assert.match(health, /v-for="probe in probes"/)
  for (const name of ['HBBS', 'HBBR', 'API', 'DashboardHealthDatabase']) assert.match(health, new RegExp(name))
  assert.match(health, /aria-live="polite"/)
  assert.match(health, /health\.error/)
  assert.match(health, /:animated="false"/)
  assert.doesNotMatch(health, /fetchHealth|el-card|<slot/)
  assert.doesNotMatch(relay, /fetchHealth|<slot/)
  assert.match(rule(health, '.server-health'), /position:\s*sticky/)
  assert.match(rule(health, '.server-health'), /width:\s*fit-content/)
  assert.match(rule(health, '.health-row'), /flex-wrap:\s*wrap/)
  assert.match(layout, /'app-main--dashboard': route\.name === 'DashboardHome'/)
  assert.match(layout, /\.app-main--dashboard\s*\{\s*overflow: visible/)
  assert.match(polling, /state\.databaseOnline = typeof d\.database\?\.online === 'boolean'/)
  assert.match(polling, /state\.apiOnline = true/)
  assert.match(polling, /state\.idOnline = state\.relayOnline = state\.apiOnline = state\.databaseOnline = null/)
  assert.match(polling, /if \(state\.loading\) return/)
  assert.match(polling, /onDeactivated\(stop\)/)
  assert.match(polling, /onUnmounted\(stop\)/)
  assert.match(relay, /class="sessions-bw-row"/)
  for (const key of ['DashboardRelayActivity', 'DashboardRefreshCadence', 'DashboardRelayControls', 'DashboardTelemetryUnavailable']) {
    assert.match(relay, new RegExp(key), key)
  }
  const columns = rule(dashboard.slice(dashboard.indexOf('<style')), '.dashboard-activity')
  assert.match(columns, /grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/)
  assert.match(columns, /align-items:\s*stretch/)
  assert.match(dashboard, /@media \(max-width: 1024px\)[\s\S]*?\.dashboard \.dashboard-activity\s*\{\s*grid-template-columns:\s*minmax\(0,\s*1fr\)/)
  const login = dashboard.slice(dashboard.indexOf('<el-card shadow="never" class="login-card">'))
  for (const key of ['LoginHistory', 'DashboardViewHistory', 'DashboardNoActivity']) assert.match(login, new RegExp(key))
  assert.match(login, /class="activity-list"/)
  assert.match(login, /<span class="activity-time"><server-date v-bind="activityDateProps\(log\)" \/><\/span>/)
  assert.match(login, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('LoginHistory'\)"/)
})

test('dashboard layout uses theme tokens and avoids hardcoded colors', () => {
  for (const path of ['views/index/index.vue', 'components/dashboard/ServerHealth.vue', 'components/dashboard/RelayActivity.vue']) {
    const text = src(path)
    assert.doesNotMatch(text, /#[0-9a-fA-F]{3,8}\b/, path)
    assert.match(text, /var\(--color-/, path)
  }
  const health = src('components/dashboard/ServerHealth.vue')
  assert.match(rule(health.slice(health.indexOf('<style')), '.status-title'), /color:\s*var\(--color-text\)/)
})
