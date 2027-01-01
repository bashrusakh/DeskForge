import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  formatLicenseTime,
  licenseCapOrNone,
  licenseDaysLeft,
  licenseFeatureLabel,
  licenseGracePeriodDays,
  licenseIsExpired,
  licenseIsGrace,
  licenseProfileLabel,
  licenseProfileTagType,
  licenseQuotaLabel,
  licenseQuotaUsageText,
  licenseSourceLabel,
  licenseStateLabel,
  licenseStateReasonLabel,
  licenseStateTagType,
  licenseWarningText,
  licenseWarningType,
} from '../src/views/license/licenseLabels.ts'
import {
  orgCountText,
  orgCountValue,
  orgLimitText,
  orgOverQuotaEntries,
  orgQuotaLimitText,
  orgQuotaRemainingText,
  orgQuotaRows,
  orgQuotaUsedText,
  orgSeatLimitText,
  orgSeatSummary,
  orgSeatUsageText,
  orgSeatUsedText,
  projectOrgLicense,
  showsOrgLicenseExpiredBanner,
} from '../src/views/org/orgView.ts'
import { ORG_ERROR_FALLBACK, orgErrorKey } from '../src/views/org/orgErrors.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(src(`utils/i18n/${lang}.json`)),
]))
const en = catalogs.en

const tr = (key, params = {}, num) => {
  const entry = en[key]
  if (!entry) return key
  let msg = (num ?? 0) > 1 ? (entry.Other || entry.One) : entry.One
  msg = typeof msg === 'string' ? msg : key
  const safe = params && typeof params === 'object' ? params : {}
  return msg.replace(/\{(\w+)\}/g, (match, name) =>
    Object.prototype.hasOwnProperty.call(safe, name) ? String(safe[name]) : match)
}
const keyTr = key => key

test('organization counters keep zero as a value and render unknown as an em dash', () => {
  assert.equal(orgCountValue(0), 0)
  assert.equal(orgCountText(0), '0')
  assert.equal(orgCountText(12), '12')
  for (const value of [undefined, null, '', '3', NaN, Infinity, -1, 1.5]) {
    assert.equal(orgCountValue(value), null, String(value))
    assert.equal(orgCountText(value), '—', String(value))
  }
})

test('seat formatting handles unknown, unlimited and over-limit values', () => {
  const unlimited = orgSeatSummary({ seats_used: 3, seat_limit: 0 })
  assert.deepEqual(unlimited, { used: 3, limit: 0, unlimited: true, overLimit: false, remaining: null })
  assert.equal(orgSeatUsedText({ seats_used: 3, seat_limit: 0 }), '3')
  assert.equal(orgSeatLimitText({ seats_used: 3, seat_limit: 0 }, tr), 'Unlimited')
  assert.equal(orgSeatUsageText({ seats_used: 3, seat_limit: 0 }, tr), '3 / Unlimited')

  const over = orgSeatSummary({ seats_used: 5, seat_limit: 3 })
  assert.deepEqual(over, { used: 5, limit: 3, unlimited: false, overLimit: true, remaining: 0 })
  assert.equal(orgSeatUsageText({ seats_used: 5, seat_limit: 3 }, tr), '5 / 3')

  const unknown = orgSeatSummary(null)
  assert.deepEqual(unknown, { used: null, limit: null, unlimited: false, overLimit: false, remaining: null })
  assert.equal(orgSeatUsedText(null), '—')
  assert.equal(orgSeatLimitText(null, tr), '—')
  assert.equal(orgSeatUsageText(null, tr), '— / —')
  assert.equal(orgLimitText(undefined, tr), '—')
  assert.equal(orgLimitText(0, tr), 'Unlimited')
})

test('organization license projection keeps allowed fields and own-org quotas only', () => {
  const raw = {
    profile: 'self_hosted',
    enforced: true,
    state: 'grace',
    state_reason: 'grace_period',
    pro: true,
    features: ['sso', 'audit', 'future_feature'],
    denied_features: ['ldap'],
    quotas: {
      users: 5,
      managed_devices: 10,
      relay_channels: 3,
      assignments: 0,
      address_book_entries: 7,
      unknown_quota: 9,
    },
    usage: {
      users: 6,
      managed_devices: 2,
      relay_channels: 99,
      assignments: 0,
      address_book_entries: 1,
      unknown_quota: 8,
    },
    over_quota: ['users', 'relay_channels'],
    expires_at: 1000,
    grace_until: 2000,
    warnings: [{ code: 'license_grace', severity: 'warning', days_left: 3, extra: 'hidden' }],
    grace_period_seconds: 14 * 86400,
    now: 900,
    seat_limit: 0,
    seats_used: 4,
    license_id: 'LIC-SECRET',
    scope_type: 'self_hosted',
    scope_identifier: 'scope-secret',
    artifact_hash: 'hash-secret',
    public_keys_configured: 2,
    imported_at: 11,
    last_seen_at: 12,
    source: 'offline_file',
    issued_at: 13,
    not_before: 14,
    policy_version: '1',
    relay_caps: { free_channels: 1 },
  }
  const projected = projectOrgLicense(raw)
  assert.deepEqual(projected.features, ['sso', 'audit', 'future_feature'])
  assert.deepEqual(projected.denied_features, ['ldap'])
  assert.deepEqual(projected.quotas, { users: 5, managed_devices: 10, assignments: 0, address_book_entries: 7 })
  assert.deepEqual(projected.usage, { users: 6, managed_devices: 2, assignments: 0, address_book_entries: 1 })
  assert.deepEqual(projected.over_quota, ['users'])
  assert.deepEqual(projected.warnings, [{ code: 'license_grace', severity: 'warning', days_left: 3 }])
  assert.equal(projected.expires_at, 1000)
  assert.equal(projected.grace_until, 2000)
  assert.equal(projected.now, 900)
  assert.equal(projected.seat_limit, 0)
  assert.equal(projected.seats_used, 4)
  for (const key of [
    'license_id', 'scope_type', 'scope_identifier', 'artifact_hash', 'public_keys_configured',
    'imported_at', 'last_seen_at', 'source', 'issued_at', 'not_before', 'policy_version',
    'relay_caps', 'pro',
  ]) {
    assert.equal(Object.prototype.hasOwnProperty.call(projected, key), false, key)
  }
  const serialized = JSON.stringify(projected)
  for (const hidden of ['LIC-SECRET', 'scope-secret', 'hash-secret', 'relay_channels', 'unknown_quota', 'hidden']) {
    assert.equal(serialized.includes(hidden), false, hidden)
  }
  const defaults = projectOrgLicense(null)
  assert.equal(defaults.profile, 'off')
  assert.equal(defaults.enforced, false)
  assert.equal(defaults.state, 'not_activated')
  assert.deepEqual(defaults.features, [])
  assert.deepEqual(defaults.warnings, [])
  assert.equal(defaults.seat_limit, null)
  assert.equal(defaults.seats_used, null)
})

test('quota rows show unlimited, unknown usage and over-quota state', () => {
  const license = projectOrgLicense({
    quotas: { users: 5, managed_devices: 10, assignments: 0, address_book_entries: 7, relay_channels: 3 },
    usage: { users: 6, managed_devices: 2, relay_channels: 99 },
    over_quota: ['users', 'relay_channels'],
  })
  const rows = orgQuotaRows(license)
  assert.deepEqual(rows.map(row => row.name), ['users', 'managed_devices', 'assignments', 'address_book_entries'])

  const users = rows[0]
  assert.equal(users.limit, 5)
  assert.equal(users.used, 6)
  assert.equal(users.overQuota, true)
  assert.equal(users.remaining, 0)
  assert.equal(orgQuotaLimitText(users, tr), '5')
  assert.equal(orgQuotaUsedText(users), '6')
  assert.equal(orgQuotaRemainingText(users), '0')

  const devices = rows[1]
  assert.equal(devices.overQuota, false)
  assert.equal(devices.used, 2)
  assert.equal(devices.remaining, 8)
  assert.equal(orgQuotaUsedText(devices), '2')
  assert.equal(orgQuotaRemainingText(devices), '8')

  const assignments = rows[2]
  assert.equal(assignments.unlimited, true)
  assert.equal(assignments.overQuota, false)
  assert.equal(orgQuotaLimitText(assignments, tr), 'Unlimited')
  assert.equal(orgQuotaRemainingText(assignments), '—')

  const book = rows[3]
  assert.equal(book.used, null)
  assert.equal(book.remaining, null)
  assert.equal(orgQuotaUsedText(book), '—')
  assert.equal(orgQuotaRemainingText(book), '—')

  assert.deepEqual(orgOverQuotaEntries(license, tr), [{ name: 'users', text: 'Users: 6 of 5 used' }])
  assert.deepEqual(orgQuotaRows(null), [])
})

test('extended quota rows follow server over_quota even without a usage counter', () => {
  const license = projectOrgLicense({
    quotas: { managed_devices: 4 },
    usage: {},
    over_quota: ['managed_devices'],
  })
  const rows = orgQuotaRows(license)
  assert.equal(rows.length, 1)
  assert.equal(rows[0].overQuota, true)
  assert.equal(rows[0].used, null)
  assert.equal(rows[0].remaining, null)
  assert.equal(orgOverQuotaEntries(license, tr)[0].text, 'Managed devices: — of 4 used')
})

test('expiry, grace and days-left derive from the authoritative server clock', () => {
  const now = 1_700_000_000
  const day = 86400
  assert.equal(licenseDaysLeft({ state: 'valid', expires_at: now + 2 * day, grace_until: 0, now }, undefined), 2)
  assert.equal(licenseDaysLeft({ state: 'grace', expires_at: now - day, grace_until: now + 5 * day, now }, undefined), 5)
  assert.equal(licenseDaysLeft({ state: 'expired', expires_at: now - 10, grace_until: 0, now }, undefined), 0)
  assert.equal(licenseDaysLeft({ state: 'valid', expires_at: now + 2 * day, now: 0 }, undefined), null)
  assert.equal(licenseDaysLeft({ state: 'valid', expires_at: now + 2 * day, now: 0 }, now), 2)
  assert.equal(licenseDaysLeft({ state: 'valid', expires_at: 0, now }, undefined), null)
  assert.equal(licenseGracePeriodDays(14 * day), 14)
  assert.equal(licenseGracePeriodDays(0), 0)
  assert.equal(formatLicenseTime(0, () => 'formatted'), '—')
  assert.equal(formatLicenseTime(123, (unix, options) => `${unix}:${options.fallback}`), '123:—')
  assert.equal(licenseIsExpired({ enforced: true, state: 'expired' }), true)
  assert.equal(licenseIsExpired({ enforced: false, state: 'expired' }), false)
  assert.equal(licenseIsGrace({ enforced: true, state: 'grace' }), true)
  assert.equal(licenseIsGrace({ enforced: true, state: 'valid' }), false)

  const projected = projectOrgLicense({
    state: 'grace',
    enforced: true,
    expires_at: now - day,
    grace_until: now + 3 * day,
    now,
    grace_period_seconds: 14 * day,
  })
  assert.equal(licenseDaysLeft(projected), 3)
  assert.equal(licenseIsGrace(projected), true)
})

test('shared license labels map known values and keep unknown raw fallbacks', () => {
  assert.equal(licenseFeatureLabel('sso', keyTr), 'LicenseFeatureSSO')
  assert.equal(licenseFeatureLabel('future_feature', keyTr), 'future_feature')
  assert.equal(licenseFeatureLabel('constructor', keyTr), 'constructor')
  assert.equal(licenseQuotaLabel('users', keyTr), 'LicenseQuotaUsers')
  assert.equal(licenseQuotaLabel('future_quota', keyTr), 'future_quota')
  assert.equal(licenseStateLabel('expired', keyTr), 'LicenseStateExpired')
  assert.equal(licenseStateLabel('future_state', keyTr), 'LicenseStateUnknown')
  assert.equal(licenseStateReasonLabel('license_expired', keyTr), 'LicenseStateReasonExpired')
  assert.equal(licenseStateReasonLabel('future_reason', keyTr), 'future_reason')
  assert.equal(licenseStateReasonLabel(undefined, keyTr), '')
  assert.equal(licenseProfileLabel('self_hosted', keyTr), 'LicenseProfileSelfHosted')
  assert.equal(licenseProfileLabel('future_profile', keyTr), 'LicenseProfileUnknown')
  assert.equal(licenseSourceLabel('offline_file', keyTr), 'LicenseSourceOfflineFile')
  assert.equal(licenseSourceLabel('future_source', keyTr), 'future_source')
  assert.equal(licenseSourceLabel('', keyTr), '—')
  assert.equal(licenseProfileTagType('self_hosted'), 'success')
  assert.equal(licenseProfileTagType('future'), 'info')
  assert.equal(licenseStateTagType('expired'), 'danger')
  assert.equal(licenseStateTagType('future'), 'info')
  assert.equal(licenseCapOrNone(0, keyTr), 'LicenseNoCap')
  assert.equal(licenseCapOrNone(8, keyTr), 8)
  assert.equal(licenseQuotaUsageText('users', 10, { users: 4 }, tr), '4 of 10 used')
  assert.equal(licenseQuotaUsageText('users', 10, {}, tr), '— of 10 used')
  assert.equal(licenseWarningType({ severity: 'error' }), 'error')
  assert.equal(licenseWarningType({ severity: 'warning' }), 'warning')
  assert.equal(licenseWarningType({ severity: 'info' }), 'info')
  assert.equal(licenseWarningType(undefined), 'info')
  assert.equal(licenseWarningText({ code: 'license_expired', severity: 'error' }, keyTr), 'LicenseWarningExpired')
  assert.equal(licenseWarningText({ code: 'future_warning', severity: 'info' }, keyTr), 'future_warning')
  const calls = []
  licenseWarningText({ code: 'license_expiring', severity: 'warning', days_left: 4 }, (key, params) => {
    calls.push([key, params])
    return key
  })
  assert.deepEqual(calls, [['LicenseWarningExpiring', { count: 4 }]])
})

test('organization error mapping distinguishes entitlement and quota rejections', () => {
  assert.equal(orgErrorKey({ code: 402, message: 'license expired' }), 'OrgErrorLicenseExpired')
  assert.equal(orgErrorKey({ code: 402, message: 'feature not included in the current license' }), 'OrgErrorFeatureNotIncluded')
  assert.equal(
    orgErrorKey({ code: 402, message: 'feature not included in the current license' }, { enforced: true, state: 'expired' }),
    'OrgErrorFeatureNotIncluded',
  )
  assert.equal(orgErrorKey({ code: 402, message: '' }, { enforced: true, state: 'expired' }), 'OrgErrorLicenseExpired')
  assert.equal(orgErrorKey({ code: 402, message: '' }, { enforced: true, state: 'valid' }), 'OrgErrorFeatureNotIncluded')
  assert.equal(orgErrorKey({ code: '409', message: 'organization seat limit exceeded' }), 'OrgErrorSeatLimit')
  assert.equal(orgErrorKey({ code: 409, message: 'user quota exceeded' }), 'OrgErrorUsersQuota')
  assert.equal(orgErrorKey({ code: 409, message: 'quota exceeded: users (3/2)' }), 'OrgErrorUsersQuota')
  assert.equal(orgErrorKey({ code: 409, message: 'quota exceeded: managed_devices (3/2)' }), 'OrgErrorQuotaExceeded')
  assert.equal(orgErrorKey({ code: 409, message: '' }), 'OrgErrorQuotaExceeded')
  assert.equal(orgErrorKey({ code: 500, message: 'database is down' }), ORG_ERROR_FALLBACK)
  for (const message of ['NoAccess', 'No access.', 'Нет доступа.', '无权限。']) {
    assert.equal(orgErrorKey({ code: 403, message }), 'OrgErrorPermissionDenied', message)
  }
  assert.equal(orgErrorKey({ code: 101, message: 'username already exists' }), 'OrgErrorUsernameExists')
  assert.equal(orgErrorKey({ code: 101, message: 'unknown validation failure' }), ORG_ERROR_FALLBACK)
  assert.equal(orgErrorKey(new Error('network')), ORG_ERROR_FALLBACK)
  assert.equal(orgErrorKey({ response: { status: 402, data: { message: 'license expired' } } }), 'OrgErrorLicenseExpired')
  assert.equal(
    orgErrorKey({ response: { status: 402, data: { message: '' } } }, { enforced: true, state: 'expired' }),
    'OrgErrorLicenseExpired',
  )
})

test('license and organization view keys exist in every locale with Russian plural forms', () => {
  const keys = new Set([
    ...['sso', 'ldap', 'audit', 'web_client', 'custom_client_builder', 'address_book', 'device_groups',
      'api_tokens', 'multi_user', 'concurrent_relay_limit', 'relay_bandwidth_limit'].map(id => licenseFeatureLabel(id, keyTr)),
    ...['users', 'managed_devices', 'relay_channels', 'address_book_entries', 'assignments'].map(id => licenseQuotaLabel(id, keyTr)),
    ...['not_activated', 'valid', 'grace', 'expired', 'invalid', 'revoked', 'clock_rollback'].map(id => licenseStateLabel(id, keyTr)),
    ...['no_license', 'license_valid', 'grace_period', 'license_expired', 'revoked', 'clock_rollback',
      'scope_mismatch', 'invalid_claims', 'not_yet_valid', 'unknown_profile', 'invalid_quotas'].map(id => licenseStateReasonLabel(id, keyTr)),
    ...['off', 'self_hosted', 'cloud'].map(id => licenseProfileLabel(id, keyTr)),
    ...['offline_file', 'cloud'].map(id => licenseSourceLabel(id, keyTr)),
    ...['license_expiring', 'license_grace', 'license_expired', 'license_revoked', 'clock_rollback',
      'license_invalid', 'license_quotas_invalid', 'license_not_activated', 'license_profile_unknown',
      'sso_login_entry'].map(code => licenseWarningText({ code, severity: 'info' }, keyTr)),
    'OrgHome', 'OrgHomeHelp', 'OrgHomeAddMember', 'OrgHomeOverviewTitle', 'OrgHomeOverviewHelp',
    'OrgStatTotalUsers', 'OrgStatEnabledUsers', 'OrgStatDisabledUsers', 'OrgStatGroups',
    'OrgStatDeviceGroups', 'OrgStatDevices', 'OrgHomeLicenseTitle', 'OrgHomeLicenseHelp',
    'OrgHomeLicenseExpiredAlert', 'OrgHomeLicenseGraceAlert', 'OrgHomeOpenLicense', 'OrgHomeLinksTitle',
    'OrgHomeLinkUsers', 'OrgHomeLinkDevices', 'OrgHomeLinkAudit', 'OrgHomeLoading',
    'OrgHomeCurrentLoadFailed', 'OrgHomeDashboardFailed', 'OrgHomeLicenseFailed',
    'OrgRefreshFailedPrevious', 'OrgRefreshing', 'OrgSeatUsage', 'OrgSeatLabel', 'OrgSeatsHelp',
    'OrgUnlimited', 'OrgQuotaOver', 'OrgQuotaWithin', 'OrgSeatLimitExceeded',
    'OrgLicense', 'OrgLicenseHelp', 'OrgLicenseReadOnlyNotice', 'OrgLicenseLoading', 'OrgLicenseLoadFailed',
    'OrgLicenseEnforcedLabel', 'OrgLicenseEnforced', 'OrgLicenseNotEnforced', 'OrgLicenseFeaturesTitle',
    'OrgLicenseLimitsTitle', 'OrgLicenseLimitsHelp', 'OrgLicenseQuotaColumn', 'OrgLicenseLimitColumn',
    'OrgLicenseUsedColumn', 'OrgLicenseRemainingColumn', 'OrgLicenseStatusColumn',
    'OrgRequestFailed', 'OrgErrorLicenseExpired', 'OrgErrorFeatureNotIncluded', 'OrgErrorSeatLimit',
    'OrgErrorUsersQuota', 'OrgErrorQuotaExceeded',
    'OrgContextDisabledHelp', 'OrgContextManageOrganizations', 'LoginOrganizationDisabled',
  ])
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const key of keys) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
  for (const form of ['One', 'Few', 'Many', 'Other']) {
    assert.ok(catalogs.ru.OrgHomeLicenseGraceAlert?.[form]?.trim(), `ru OrgHomeLicenseGraceAlert ${form}`)
  }
  assert.match(catalogs.ru.OrgHomeLicenseGraceAlert.Many, /\{count\}/)
})

test('org views use only organization APIs and preserve org-scoped links', () => {
  const home = src('views/org/home.vue')
  const license = src('views/org/license.vue')
  const licenseCache = src('views/org/composables/orgLicenseCache.ts')
  const contextSync = src('views/org/composables/useOrgContextSync.ts')
  const clientImports = text => [...text.matchAll(/import\s*\{([^}]*)\}\s*from\s*'@\/api\/client'/g)]
    .flatMap(match => match[1].split(',').map(name => name.trim()))
    .filter(Boolean)
  assert.deepEqual(clientImports(home).sort(), ['orgCurrent', 'orgDashboard'])
  assert.deepEqual(clientImports(license), [])
  assert.match(home, /import \{ loadOrgLicense as loadLicense \} from '\.\/composables\/orgLicenseCache'/)
  assert.match(license, /import \{ loadOrgLicense as loadLicense \} from '\.\/composables\/orgLicenseCache'/)
  assert.match(licenseCache, /orgLicense\(\)/)
  assert.match(licenseCache, /!orgStore\.licenseStale/)
  assert.match(licenseCache, /orgStore\.contextEpoch !== epoch/)
  assert.match(licenseCache, /setLicenseCache\(/)
  assert.match(contextSync, /import \{ loadOrgLicense \} from '\.\/orgLicenseCache'/)
  assert.match(contextSync, /orgStore\.contextState !== 'ready'/)
  assert.match(contextSync, /void loadOrgLicense\(\)/)

  for (const [label, text] of [['home', home], ['license', license]]) {
    for (const forbidden of [
      'dashboardStats', 'serverMetrics', 'licenseStatus', 'licenseImport', 'licenseProfileUpdate',
      'licenseRevoke', 'licenseResetClock', 'loginLogList', 'peerList', 'loadAllUsers',
      '/admin/dashboard', '/admin/metrics', '/admin/license', '/admin/health', '/admin/peer',
      '/admin/login_log',
    ]) {
      assert.equal(text.includes(forbidden), false, `${label} must not use ${forbidden}`)
    }
  }

  assert.match(home, /orgLocation\(/)
  assert.match(home, /invalidateMutationCaches\(\)/)
  assert.match(home, /!orgStore\.dashboardStale/)
  assert.match(home, /orgCurrent\(\)/)
  assert.match(home, /orgDashboard\(\)/)
  assert.match(home, /loadLicense\(\)/)
  assert.match(home, /loadLicense\(true\)/)
  for (const routeName of ['OrgUsers', 'OrgUserAdd', 'OrgDevices', 'OrgAudit', 'OrgLicense']) {
    assert.ok(home.includes(`orgLink('${routeName}')`), routeName)
  }
  assert.match(home, /const canViewUsers = computed\(\(\) =>[\s\S]*?canAccess\('OrgUsers'\) && orgStore\.can\(ORG_PERMISSION\.usersRead\)/)
  assert.match(home, /const canViewDevices = computed\(\(\) =>[\s\S]*?canAccess\('OrgDevices'\) && orgStore\.can\(ORG_PERMISSION\.devicesRead\)/)
  assert.match(home, /const canViewAudit = computed\(\(\) =>[\s\S]*?canAccess\('OrgAudit'\) && orgStore\.can\(ORG_PERMISSION\.auditRead\)/)
  assert.match(home, /const canViewLicense = computed\(\(\) =>[\s\S]*?canAccess\('OrgLicense'\) && orgStore\.can\(ORG_PERMISSION\.licenseRead\)/)
  assert.match(home, /const addMemberLocation = computed\(\(\) => \{[\s\S]*?if \(!orgStore\.can\(ORG_PERMISSION\.usersCreate\) \|\| !canAccess\('OrgUserAdd'\)\) return null[\s\S]*?return orgLink\('OrgUserAdd'\)/)
  assert.match(home, /<router-link\s+v-if="addMemberLocation"[\s\S]*?:to="addMemberLocation"[\s\S]*?T\('OrgHomeAddMember'\)/)
  assert.match(home, /<router-link v-if="canViewUsers" :to="orgLink\('OrgUsers'\)/)
  assert.match(home, /<router-link v-if="canViewDevices" :to="orgLink\('OrgDevices'\)/)
  assert.match(home, /<router-link v-if="canViewAudit" :to="orgLink\('OrgAudit'\)/)
  assert.match(home, /<page-section v-if="canViewLicense" :title="T\('OrgHomeLicenseTitle'\)"/)
  for (const token of [
    'OrgStatTotalUsers', 'OrgStatEnabledUsers', 'OrgStatDisabledUsers', 'OrgStatGroups',
    'OrgStatDeviceGroups', 'OrgStatDevices', 'seatUsageText', 'OrgHomeLicenseExpiredAlert',
    'OrgHomeLicenseGraceAlert', 'OrgHomeOpenLicense', 'OrgHomeCurrentLoadFailed',
    'OrgHomeDashboardFailed', 'OrgHomeLicenseFailed', 'OrgRefreshFailedPrevious',
  ]) {
    assert.ok(home.includes(token), token)
  }
  assert.doesNotMatch(home, /org_admin|org_operator|org_auditor|org_member/)
  assert.ok(src('views/org/orgView.ts').includes('OrgSeatUsage'))
  assert.match(home, /role="status"/)
  assert.match(home, /T\('OrgHomeAddMember'\)/)
  assert.match(license, /@\/views\/license\/licenseLabels/)
  assert.match(license, /projectOrgLicense/)
  assert.match(license, /loadLicense\(\)/)
  assert.match(license, /loadLicense\(true\)/)
  assert.match(license, /T\('OrgLicenseReadOnlyNotice'\)/)
  assert.match(license, /T\('LicenseOverQuotaTitle'\)/)
  assert.match(license, /role="status"/)
})

test('org license has no mutation controls or excluded projection fields', () => {
  const license = src('views/org/license.vue')
  for (const term of [
    'license_id', 'scope_type', 'scope_identifier', 'artifact_hash', 'public_keys', 'imported_at',
    'last_seen_at', 'issued_at', 'not_before', 'policy_version', 'LicenseId', 'LicenseScope',
    'LicenseArtifactHash', 'LicensePublicKeys', 'LicenseImportedAt', 'LicenseLastSeenAt',
    'LicenseSource', 'LicenseIssuedAt', 'LicenseNotBefore', 'LicensePolicyVersion', 'LicenseImport',
    'LicenseProfileTitle', 'LicenseProfileHelp', 'LicenseResetClock', 'LicenseRevoke', 'danger-zone',
    'el-upload', 'type="danger"',
  ]) {
    assert.equal(license.includes(term), false, term)
  }
  assert.doesNotMatch(license, /<el-input|<el-radio-group|<danger-zone|<el-upload/)
  for (const word of ['source', 'artifact', 'imported', 'issued', 'not_before']) {
    assert.equal(new RegExp(`\\b${word}\\b`).test(license), false, word)
  }
})

test('central expired-license banner covers org portal routes except home and license', () => {
  for (const route of [
    { name: 'OrgUsers', path: '/org/users' },
    { name: 'OrgUserAdd', path: '/org/users/add' },
    { name: 'OrgUserEdit', path: '/org/users/edit/1' },
    { name: 'OrgDevices', path: '/org/devices' },
    { name: 'OrgDeviceGroups', path: '/org/device-groups' },
    { name: 'OrgAudit', path: '/org/audit' },
    { name: 'OrgCustom', path: '/org/custom', meta: { orgScoped: true } },
    { path: '/org/users' },
  ]) {
    assert.equal(showsOrgLicenseExpiredBanner(route, true), true, route.name || route.path)
  }
  for (const route of [
    { name: 'OrgHome', path: '/org' },
    { name: 'OrgLicense', path: '/org/license' },
    { path: '/org' },
    { path: '/org/license?x=1' },
    { name: 'DashboardHome', path: '/dashboard' },
    { name: 'UserList', path: '/admin/users' },
    null,
    undefined,
  ]) {
    assert.equal(showsOrgLicenseExpiredBanner(route, true), false, String(route?.name ?? route?.path ?? route))
  }
  for (const route of [{ name: 'OrgUsers' }, { name: 'OrgDevices' }, { name: 'OrgHome' }]) {
    assert.equal(showsOrgLicenseExpiredBanner(route, false), false, route.name)
  }
})

test('expired-license banner is owned by the layout and local duplicates are removed', () => {
  const banner = src('views/org/components/OrgLicenseExpiredBanner.vue')
  const layout = src('layout/index.vue')
  const users = src('views/org/users.vue')
  const form = src('views/org/userEdit.vue')
  for (const token of [
    '<el-alert', 'type="error"', 'role="alert"', ':closable="false"',
    "T('OrgHomeLicenseExpiredAlert')", "T('OrgHomeOpenLicense')",
    "orgLocation('OrgLicense', orgStore.isGlobalAdmin, orgStore.selectedOrgId)",
    'showsOrgLicenseExpiredBanner(route, orgStore.mutationBlockedByLicense)',
  ]) {
    assert.ok(banner.includes(token), token)
  }
  const bannerStyle = banner.slice(banner.indexOf('<style'))
  assert.doesNotMatch(bannerStyle, /max-width/)
  assert.match(bannerStyle, /var\(--color-primary\)/)

  const mfaIndex = layout.indexOf('<admin-mfa-warning')
  const bannerIndex = layout.indexOf('<org-license-expired-banner')
  const routerIndex = layout.indexOf('<router-view')
  assert.ok(mfaIndex >= 0 && bannerIndex > mfaIndex && routerIndex > bannerIndex)
  assert.equal((layout.match(/<org-license-expired-banner\b/g) || []).length, 1)
  assert.match(layout, /import OrgLicenseExpiredBanner from '@\/views\/org\/components\/OrgLicenseExpiredBanner\.vue'/)

  for (const [label, text] of [['users', users], ['userEdit', form]]) {
    assert.doesNotMatch(text, /OrgHomeLicenseExpiredAlert|OrgHomeOpenLicense/, label)
    assert.doesNotMatch(text, /mutationBlockedByLicense/, label)
    assert.doesNotMatch(text, /orgLocation\('OrgLicense'/, label)
  }
  for (const path of ['views/org/devices.vue', 'views/org/deviceGroups.vue', 'views/org/audit.vue']) {
    const text = src(path)
    assert.doesNotMatch(text, /OrgHomeLicenseExpiredAlert/, path)
    assert.doesNotMatch(text, /mutationBlockedByLicense/, path)
  }
  assert.match(src('views/org/users.vue'), /table-id="org\.users"/)
  assert.match(src('views/org/devices.vue'), /table-id="org\.devices"/)
  assert.match(src('views/org/deviceGroups.vue'), /table-id="org\.device-groups"/)
  assert.match(src('views/org/audit.vue'), /OrgAuditReadOnlyNotice/)
})

test('organization views avoid per-view width caps and use shared helpers', () => {
  for (const path of ['views/org/home.vue', 'views/org/license.vue']) {
    const text = src(path)
    const style = text.slice(text.indexOf('<style'))
    assert.doesNotMatch(style, /max-width/, path)
    assert.match(text, /@\/views\/license\/licenseLabels/)
  }
  const server = src('views/server/license.vue')
  assert.match(server, /from '@\/views\/license\/licenseLabels'/)
  for (const helper of [
    'formatLicenseTimeText', 'licenseDaysLeft', 'licenseFeatureLabel', 'licenseQuotaLabel',
    'licenseSourceLabel', 'licenseStateLabel', 'licenseWarningText', 'licenseStateTagType',
  ]) {
    assert.ok(server.includes(helper), helper)
  }
  for (const legacy of [
    'const FEATURE_LABELS', 'const QUOTA_LABELS', 'const STATE_LABELS', 'const SOURCE_LABELS',
    'const WARNING_KEYS', 'const STATE_REASON_LABELS', 'const PROFILE_LABELS',
  ]) {
    assert.equal(server.includes(legacy), false, legacy)
  }
  assert.match(server, /display\.formatDateTime\(unix/)
})
