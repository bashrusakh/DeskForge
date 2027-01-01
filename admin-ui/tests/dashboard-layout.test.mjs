import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { canAccessRoute } from '../src/layout/components/menu/sidebarRoutes.ts'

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
  const quickActions = [...actions.matchAll(/v-if="canAccess\('([^']+)'\)"[^>]*>\{\{ T\('([^']+)'\) \}\}/g)]
    .map(match => [match[1], match[2]])
  assert.deepEqual(quickActions, [
    ['Peer', 'AllDevices'], ['UserList', 'Users'], ['LoginLog', 'LoginHistory'], ['ServerConfig', 'ServerConfig'],
  ])
  assert.match(dashboard, /import \{ canAccessRoute \} from '@\/layout\/components\/menu\/sidebarRoutes\.ts'/)
  assert.match(dashboard, /const canAccess = \(name: string\) => canAccessRoute\(userStore\.route_names, name\)/)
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
  assert.match(dashboard, /<template v-if="presenceSnapshotShort && presenceSnapshotFull">/)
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
  const polling = src('components/dashboard/useServerHealth.ts')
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
  const login = dashboard.slice(dashboard.indexOf('<el-card v-if="canAccess(\'LoginLog\')" shadow="never" class="login-card">'))
  for (const key of ['LoginHistory', 'DashboardViewHistory', 'DashboardNoActivity']) assert.match(login, new RegExp(key))
  assert.match(login, /class="activity-list"/)
  assert.match(login, /<cell-text :text="formatTimestamp\(log\.created_at\)" \/>/)
  assert.match(dashboard, /display\.formatDateTime\(value, \{ withTimeZone, fallback: '—' \}\)/)
  assert.match(login, /:aria-label="T\('Refresh'\) \+ ' — ' \+ T\('LoginHistory'\)"/)
  assert.match(relay, /v-if="canAccess\('ServerCmd'\)"/)
  assert.match(dashboard, /if \(canAccess\('LoginLog'\)\) loadLogs\(\)/)
})

test('dashboard links follow the server route projection for every console role', () => {
  // Mirrors api/model/user.go RouteNamesForRole; the Go projection is authoritative.
  const selfService = ['MyTagList', 'MyAddressBookList', 'MyInfo', 'MyAddressBookCollection',
    'MyPeer', 'MyShareRecordList', 'MyLoginLog']
  const admin = ['*']
  const operator = [...selfService, 'DashboardHome', 'Peer', 'DeviceGroup', 'UserAddressBookName',
    'UserAddressBook', 'UserTag', 'DeviceToken', 'ServerMetrics', 'LoginLog']
  const auditor = [...selfService, 'DashboardHome', 'LoginLog', 'AuditConn', 'AuditFile',
    'ShareRecord', 'ServerMetrics']
  const targets = ['Peer', 'UserList', 'LoginLog', 'ServerConfig', 'ServerCmd']
  const reachable = routeNames => targets.filter(name => canAccessRoute(routeNames, name))
  assert.deepEqual(reachable(admin), targets)
  assert.deepEqual(reachable(operator), ['Peer', 'LoginLog'])
  assert.deepEqual(reachable(auditor), ['LoginLog'])
  assert.deepEqual(reachable([]), [])
  // Administrator-only targets stay unreachable for the reduced roles.
  for (const routeNames of [operator, auditor]) {
    for (const name of ['UserList', 'ServerConfig', 'ServerCmd']) {
      assert.equal(canAccessRoute(routeNames, name), false, name)
    }
  }
})

test('organization route projection mirrors RouteNamesForPrincipal for each actor', () => {
  // Mirrors api/model/user.go RouteNamesForPrincipal; the Go projection is authoritative.
  const selfService = ['MyTagList', 'MyAddressBookList', 'MyInfo', 'MyAddressBookCollection',
    'MyPeer', 'MyShareRecordList', 'MyLoginLog']
  const orgPortal = ['OrgHome', 'OrgUsers', 'OrgUserAdd', 'OrgUserEdit',
    'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups']
  const orgOperatorRoutes = ['OrgHome', 'OrgUsers', 'OrgLicense', 'OrgDevices', 'OrgDeviceGroups']
  const orgAuditorRoutes = ['OrgHome', 'OrgUsers', 'OrgLicense', 'OrgAudit', 'OrgDevices', 'OrgDeviceGroups']
  const principalRoutes = (role, orgRole, organizationsEnabled) => {
    if (!organizationsEnabled) {
      if (role === 'admin') return ['*']
      if (role === 'operator') return [...selfService, 'DashboardHome', 'Peer', 'DeviceGroup', 'UserAddressBookName', 'UserAddressBook', 'UserTag', 'DeviceToken', 'ServerMetrics', 'LoginLog']
      if (role === 'auditor') return [...selfService, 'DashboardHome', 'LoginLog', 'AuditConn', 'AuditFile', 'ShareRecord', 'ServerMetrics']
      return [...selfService]
    }
    if (role === 'admin') return ['*']
    if (role === 'operator' || role === 'auditor') return principalRoutes(role, '', false)
    if (role === 'self-service') {
      if (orgRole === 'org_admin') return [...selfService, ...orgPortal]
      if (orgRole === 'org_operator') return [...selfService, ...orgOperatorRoutes]
      if (orgRole === 'org_auditor') return [...selfService, ...orgAuditorRoutes]
    }
    return [...selfService]
  }

  const orgAdmin = principalRoutes('self-service', 'org_admin', true)
  for (const name of orgPortal) assert.equal(canAccessRoute(orgAdmin, name), true, name)
  assert.equal(canAccessRoute(orgAdmin, 'UserList'), false)
  assert.equal(canAccessRoute(orgAdmin, 'DashboardHome'), false)

  const orgOperator = principalRoutes('self-service', 'org_operator', true)
  for (const name of orgOperatorRoutes) assert.equal(canAccessRoute(orgOperator, name), true, name)
  for (const name of ['OrgAudit', 'OrgUserAdd', 'OrgUserEdit', 'UserList', 'AdminOrganizations']) {
    assert.equal(canAccessRoute(orgOperator, name), false, name)
  }
  assert.equal(canAccessRoute(orgOperator, 'MyInfo'), true)

  const orgAuditor = principalRoutes('self-service', 'org_auditor', true)
  for (const name of orgAuditorRoutes) assert.equal(canAccessRoute(orgAuditor, name), true, name)
  for (const name of ['OrgUserAdd', 'OrgUserEdit', 'UserList', 'AdminOrganizations']) {
    assert.equal(canAccessRoute(orgAuditor, name), false, name)
  }
  assert.equal(canAccessRoute(orgAuditor, 'MyInfo'), true)

  const member = principalRoutes('self-service', 'org_member', true)
  for (const name of orgPortal) assert.equal(canAccessRoute(member, name), false, name)
  assert.equal(canAccessRoute(member, 'MyInfo'), true)

  const globalAdmin = principalRoutes('admin', '', true)
  assert.equal(canAccessRoute(globalAdmin, 'OrgHome'), true)
  assert.equal(canAccessRoute(globalAdmin, 'OrgUserAdd'), true)
  assert.equal(canAccessRoute(globalAdmin, 'OrgAudit'), true)
  assert.equal(canAccessRoute(globalAdmin, 'UserList'), true)
  assert.equal(canAccessRoute(globalAdmin, 'AdminOrganizations'), true)
  assert.equal(canAccessRoute(globalAdmin, 'OrganizationList'), true)

  const operator = principalRoutes('operator', '', true)
  const auditor = principalRoutes('auditor', '', true)
  for (const routeNames of [operator, auditor, member]) {
    assert.equal(canAccessRoute(routeNames, 'OrgHome'), false)
    assert.equal(canAccessRoute(routeNames, 'OrgUsers'), false)
    assert.equal(canAccessRoute(routeNames, 'AdminOrganizations'), false)
    assert.equal(canAccessRoute(routeNames, 'OrganizationList'), false)
  }
  assert.equal(canAccessRoute(orgAdmin, 'AdminOrganizations'), false)
  assert.equal(canAccessRoute(orgAdmin, 'OrganizationList'), false)
  assert.equal(principalRoutes('self-service', 'org_admin', false).includes('OrgHome'), false)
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
