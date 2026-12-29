import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  doctorSeverity,
  normalizeDoctorReport,
  normalizeUpdateCheck,
  safeExternalUrl,
  severityTagType,
  summarizeChecks,
  updateCheckStatus,
} from '../src/views/server/upgradeDoctor.ts'
import { getColumnProps } from '../src/components/ui/dataTableColumns.ts'

test('severity maps the documented levels and shows an unknown one as info', () => {
  assert.equal(doctorSeverity('error'), 'error')
  assert.equal(doctorSeverity('warning'), 'warning')
  assert.equal(doctorSeverity('info'), 'info')
  for (const value of [undefined, null, '', 'critical', 'ERROR', 1]) {
    assert.equal(doctorSeverity(value), 'info')
  }
  assert.equal(severityTagType('error'), 'danger')
  assert.equal(severityTagType('warning'), 'warning')
  assert.equal(severityTagType('info'), 'info')
})

test('only absolute http(s) URLs become links', () => {
  assert.equal(safeExternalUrl('https://example.com/notes?a=1'), 'https://example.com/notes?a=1')
  assert.equal(safeExternalUrl('  http://example.com  '), 'http://example.com/')
  for (const value of [
    '',
    undefined,
    'example.com/notes',
    '/admin/server/upgrade',
    'javascript:alert(1)',
    'data:text/html,<b>x</b>',
    'file:///etc/passwd',
  ]) {
    assert.equal(safeExternalUrl(value), '', String(value))
  }
})

test('summary counts every finding by severity', () => {
  const features = [
    { severity: 'info' },
    { severity: 'warning' },
    { severity: 'error' },
    { severity: 'unexpected' },
    {},
  ]
  const deployment = [{ severity: 'error' }]
  assert.deepEqual(summarizeChecks(features, deployment), { errors: 2, warnings: 1, infos: 3 })
  assert.deepEqual(summarizeChecks(undefined, null), { errors: 0, warnings: 0, infos: 0 })
})

test('an empty report normalizes to complete defaults instead of undefined fields', () => {
  const report = normalizeDoctorReport(undefined)
  assert.deepEqual(report, {
    generatedAt: '',
    build: { version: '', commit: '', beta: false, uptime: '' },
    schema: { expected: null, current: null, known: false },
    environment: [],
    features: [],
    deployment: [],
    summary: { errors: 0, warnings: 0, infos: 0 },
  })
  assert.deepEqual(normalizeDoctorReport(null), report)
})

test('the schema state is known only when a numeric current version was reported', () => {
  // Zero is a valid recorded version, not an absent one.
  assert.deepEqual(normalizeDoctorReport({ schema: { expected: 309, current: 0, current_known: true } }).schema,
    { expected: 309, current: 0, known: true })
  // A claimed known flag without a numeric current version stays unknown.
  assert.deepEqual(normalizeDoctorReport({ schema: { expected: 309, current_known: true } }).schema,
    { expected: 309, current: null, known: false })
  assert.deepEqual(normalizeDoctorReport({ schema: { expected: 309, current: 308 } }).schema,
    { expected: 309, current: 308, known: false })
})

test('environment entries report presence only and never copy a value', () => {
  const report = normalizeDoctorReport({
    environment: [
      { name: 'SECRET_ENCRYPTION_KEY', purpose: 'encrypts stored credentials at rest', set: true, value: 'super-secret' },
      { name: 'STUN', set: 'true' },
      { name: 'HBBS_PORT' },
      null,
      'not-an-entry',
    ],
  })
  assert.deepEqual(report.environment, [
    { name: 'SECRET_ENCRYPTION_KEY', purpose: 'encrypts stored credentials at rest', set: true },
    // Only a real boolean true means the setting is present.
    { name: 'STUN', purpose: '', set: false },
    { name: 'HBBS_PORT', purpose: '', set: false },
  ])
  for (const entry of report.environment) {
    assert.deepEqual(Object.keys(entry).sort(), ['name', 'purpose', 'set'])
  }
})

test('findings normalize and the server summary stays authoritative', () => {
  const report = normalizeDoctorReport({
    features: [{ id: 'mfa.disabled', severity: 'warning', title: ' MFA ', detail: 'detail', hint: 'hint', source: 'override' }],
    deployment: [{ id: 'schema.pending', severity: 'error', title: 'Schema' }, { severity: 'weird' }],
    summary: { errors: 7, warnings: 0, infos: 'many' },
  })
  assert.deepEqual(report.features[0], {
    id: 'mfa.disabled',
    severity: 'warning',
    title: 'MFA',
    detail: 'detail',
    hint: 'hint',
    source: 'override',
  })
  assert.equal(report.deployment[0].severity, 'error')
  assert.equal(report.deployment[1].severity, 'info')
  // Valid server counts win; a missing or malformed one falls back to what the
  // report actually returned.
  assert.deepEqual(report.summary, { errors: 7, warnings: 0, infos: 1 })
})

test('a documented update status wins over the available flag', () => {
  assert.equal(updateCheckStatus({ status: 'up_to_date', available: true }), 'up_to_date')
  assert.equal(updateCheckStatus({ status: 'update_available', available: false }), 'update_available')
  assert.equal(updateCheckStatus({ status: 'unavailable' }), 'unavailable')
  // Without a status the fields decide; an empty answer is unknown, never current.
  assert.equal(updateCheckStatus({ available: true }), 'update_available')
  assert.equal(updateCheckStatus({ latest: { version: '1.2.3' } }), 'up_to_date')
  assert.equal(updateCheckStatus({ status: 'future-status', latest: { version: '1.2.3' } }), 'up_to_date')
  assert.equal(updateCheckStatus({}), 'unknown')
})

test('an update check normalizes its identity, links and published entries', () => {
  assert.equal(normalizeUpdateCheck(undefined), null)
  assert.equal(normalizeUpdateCheck(null), null)

  const check = normalizeUpdateCheck({
    status: 'update_available',
    available: true,
    current: { version: '1.0.0', commit: 'abc' },
    latest: { version: '1.1.0', tag: 'v1.1.0', channel: 'stable', beta: true },
    release_notes_url: 'https://example.com/notes',
    manifest_url: 'javascript:alert(1)',
    schema_version: 309,
    advisories: [
      { id: 'adv-1', severity: 'critical', summary: 'Rotate the key', url: 'https://example.com/adv' },
      { summary: 'No id' },
      null,
    ],
    irreversible_migrations: [
      { version: 309, summary: 'drops users.is_admin' },
      { summary: 'No version' },
    ],
    message: '  manifest read  ',
  })
  assert.ok(check)
  assert.equal(check.status, 'update_available')
  assert.equal(check.currentVersion, '1.0.0')
  assert.equal(check.latestVersion, '1.1.0')
  assert.equal(check.latestTag, 'v1.1.0')
  assert.equal(check.latestChannel, 'stable')
  assert.equal(check.latestBeta, true)
  assert.equal(check.releaseNotesUrl, 'https://example.com/notes')
  assert.equal(check.manifestUrl, '')
  assert.equal(check.schemaVersion, 309)
  assert.deepEqual(check.advisories, [
    { id: 'adv-1', severity: 'critical', summary: 'Rotate the key', url: 'https://example.com/adv' },
    { id: '', severity: '', summary: 'No id', url: '' },
  ])
  assert.deepEqual(check.migrations, [
    { version: 309, summary: 'drops users.is_admin' },
    { version: null, summary: 'No version' },
  ])
  assert.equal(check.message, 'manifest read')
})

test('the page never runs the update check on mount', () => {
  const view = readFileSync(new URL('../src/views/server/upgrade.vue', import.meta.url), 'utf8')
  assert.match(view, /onMounted\(loadReport\)/)
  assert.doesNotMatch(view, /onMounted\([^)]*checkForUpdates/)
  // The network-reaching action exists only behind the explicit button.
  assert.match(view, /@click="checkForUpdates"/)
  assert.equal((view.match(/configUpdateCheck\(\)/g) || []).length, 1)
})

test('a successful check renders the server message as data, not only when unavailable', () => {
  const view = readFileSync(new URL('../src/views/server/upgrade.vue', import.meta.url), 'utf8')
  // One rendering in each positive branch (up to date and update available);
  // the unavailable alert keeps showing it as its description.
  assert.equal((view.match(/\{\{ checkResult\.message \}\}/g) || []).length, 2)
})

test('the environment table uses the shared compact DataTable with preserved widths and empty title', () => {
  const view = readFileSync(new URL('../src/views/server/upgrade.vue', import.meta.url), 'utf8')
  assert.doesNotMatch(view, /<el-table\b/)
  const section = view.slice(view.indexOf(":title=\"T('UpgradeEnvironmentTitle')\""), view.indexOf(":title=\"T('UpgradeFindingsTitle')\""))
  assert.match(section, /<data-table[\s\S]*?:data="report\.environment"[\s\S]*?row-key="name"[\s\S]*?density="compact"[\s\S]*?\bborder\b[\s\S]*?:empty-title="T\('UpgradeEnvironmentEmpty'\)"[\s\S]*?:columns="environmentColumns"[\s\S]*?#environmentName="\{ row \}"[\s\S]*?<code class="upgrade-env-name">[\s\S]*?#environmentState="\{ row \}"[\s\S]*?UpgradeEnvironmentSet[\s\S]*?UpgradeEnvironmentNotSet/)
  assert.match(view, /const environmentColumns = computed\(\(\) => \[[\s\S]*?minWidth: 280[\s\S]*?minWidth: 260[\s\S]*?width: 120, preserveWidth: true/)
  const state = getColumnProps({ label: 'State', slot: 'environmentState', width: 120, preserveWidth: true })
  assert.deepEqual([
    getColumnProps({ label: 'Name', slot: 'environmentName', minWidth: 280 }).minWidth,
    getColumnProps({ prop: 'purpose', label: 'Purpose', minWidth: 260 }).minWidth,
    state.width, state.minWidth,
  ], [280, 260, 120, undefined])
})
