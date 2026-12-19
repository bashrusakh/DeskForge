import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  POLICY_OUTCOME,
  UNASSIGNED_MODES,
  buildGrantPayload,
  buildRulePayload,
  granteeLabelKey,
  mustLoginLabelKey,
  normalizeReportPage,
  policyHasChanges,
  policyOutcomeKey,
  policyPayload,
  policySaveOutcome,
  reportCountRows,
  reportMode,
  unassignedModeLabelKey,
} from '../src/views/access/accessAdmin.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')

test('policy payload accepts only the three server modes and always sends the deployment flag', () => {
  assert.deepEqual(UNASSIGNED_MODES, ['any', 'logged_in', 'admin_only'])
  assert.deepEqual(policyPayload('logged_in', true), { unassigned: 'logged_in', require_deployment: true })
  assert.deepEqual(policyPayload('admin_only', 0), { unassigned: 'admin_only', require_deployment: false })
  assert.equal(policyPayload('', true), null)
  assert.equal(policyPayload('everyone', true), null)
})

test('a policy save is reported from the re-read value, never from the POST alone', () => {
  const view = { unassigned: 'admin_only', require_deployment: true }
  assert.equal(policySaveOutcome(view, 'admin_only', true), POLICY_OUTCOME.SAVED)
  // The server still reports the old mode: an honest not-applied, not success.
  assert.equal(policySaveOutcome(view, 'any', true), POLICY_OUTCOME.NOT_APPLIED)
  assert.equal(policySaveOutcome(view, 'admin_only', false), POLICY_OUTCOME.NOT_APPLIED)
  // A failed re-read cannot prove anything.
  assert.equal(policySaveOutcome(null, 'admin_only', true), POLICY_OUTCOME.ERROR)
  assert.equal(policyOutcomeKey(POLICY_OUTCOME.NOT_APPLIED), 'AccessPolicyNotApplied')
})

test('the report names a stored mode or the would-be initialization mode', () => {
  assert.deepEqual(reportMode({ unassigned: 'any', configured: true }), {
    mode: 'any', key: 'UnassignedModeAny', configured: true, labelKey: 'AccessModeStored',
  })
  assert.equal(reportMode({ unassigned: 'logged_in', configured: false }).labelKey, 'AccessModeWouldBe')
  assert.equal(reportMode({ unassigned: 'admin_only', configured: false }).key, 'UnassignedModeAdminOnly')
  assert.equal(reportMode(null).key, 'AccessPolicyUnset')
  assert.equal(unassignedModeLabelKey('unknown'), 'AccessPolicyUnset')
  assert.equal(mustLoginLabelKey(true), 'MustLoginOn')
  assert.equal(mustLoginLabelKey(false), 'MustLoginOff')
})

test('report counts keep every independent predicate and only default a received report', () => {
  const rows = reportCountRows({
    total: 9, assigned_verified: 2, assigned_unverified: 3,
    group_assigned: 1, unassigned: 2, hbbs_disabled: 1,
  })
  assert.deepEqual(rows.map(row => row.field), [
    'total', 'assigned_verified', 'assigned_unverified', 'group_assigned', 'unassigned', 'hbbs_disabled',
  ])
  assert.deepEqual(rows.map(row => row.value), [9, 2, 3, 1, 2, 1])
  assert.deepEqual(reportCountRows(undefined).map(row => row.value), [0, 0, 0, 0, 0, 0])
})

test('rule and grant payloads validate before the request is sent', () => {
  assert.deepEqual(buildRulePayload(3, 7), { from_group_id: 3, to_group_id: 7 })
  // Equal ids are the intra-group rule, not a mistake.
  assert.deepEqual(buildRulePayload('4', '4'), { from_group_id: 4, to_group_id: 4 })
  assert.equal(buildRulePayload(0, 7), null)
  assert.equal(buildRulePayload(3, null), null)
  assert.equal(buildRulePayload('x', 7), null)

  assert.deepEqual(buildGrantPayload(5, 'user', 9), {
    device_group_id: 5, grantee_type: 'user', grantee_id: 9,
  })
  assert.deepEqual(buildGrantPayload(5, 'group', 2), {
    device_group_id: 5, grantee_type: 'group', grantee_id: 2,
  })
  assert.equal(buildGrantPayload(5, 'team', 9), null)
  assert.equal(buildGrantPayload(0, 'user', 9), null)
  assert.equal(buildGrantPayload(5, 'user', 0), null)
  assert.equal(granteeLabelKey('group'), 'Group')
  assert.equal(granteeLabelKey('user'), 'User')
})

test('report paging is clamped to the server bounds', () => {
  assert.deepEqual(normalizeReportPage(0, 0), { page: 1, page_size: 20 })
  assert.deepEqual(normalizeReportPage(2, 500), { page: 2, page_size: 100 })
  assert.deepEqual(normalizeReportPage('3', '10'), { page: 3, page_size: 10 })
})

test('a save outcome is hidden once the form differs from the last read baseline', () => {
  const baseline = { unassigned: 'any', require_deployment: false }
  assert.equal(policyHasChanges({ unassigned: 'any', require_deployment: false }, baseline), false)
  assert.equal(policyHasChanges({ unassigned: 'logged_in', require_deployment: false }, baseline), true)
  assert.equal(policyHasChanges({ unassigned: 'any', require_deployment: true }, baseline), true)
  assert.equal(policyHasChanges({ unassigned: 'any' }, baseline), false)
  assert.equal(policyHasChanges({}, baseline), true)
  // Without a baseline nothing can be called changed.
  assert.equal(policyHasChanges({ unassigned: 'admin_only' }, null), false)
})

test('the policy form is locked while saving and its outcome follows the baseline', () => {
  const view = src('views/access/index.vue')
  assert.match(view, /:disabled="policyState\.saving"/)
  assert.match(view, /v-if="policyState\.outcome && !policyDirty"/)
  assert.match(view, /policyHasChanges\(policyForm, policyBaseline\.value\)/)
  assert.match(view, /policyBaseline\.value = \{ \.\.\.policyForm \}/)
  // A refresh cannot overwrite the form during the save/readback either.
  assert.match(view, /if \(policyState\.saving\) return/)
})

test('a report page change keeps the last report mounted with scoped loading', () => {
  const view = src('views/access/index.vue')
  assert.match(view, /v-if="reportState\.loading && !reportState\.data"/)
  assert.match(view, /class="report-unverified" v-loading="reportState\.loading"/)
})

test('a policy refresh keeps the form mounted, serialized and edit-safe', () => {
  const view = src('views/access/index.vue')
  // Loading is an overlay on the mounted form, never a replacement.
  assert.match(view, /v-loading="policyState\.loading"/)
  assert.doesNotMatch(view, /v-if="policyState\.loading" role="status"/)
  // The failure is reported separately without unmounting the form.
  assert.match(view, /v-if="policyState\.error" role="alert"/)
  // Concurrent reads, and reads during a save/readback, are refused.
  assert.match(view, /if \(policyState\.loading \|\| policyState\.saving\) return/)
  // A response cannot overwrite edits newer than the last server read.
  assert.match(view, /if \(policyDirty\.value\) return/)
  // A save invalidates an older in-flight read.
  assert.match(view, /policyGeneration\+\+/)
})

test('the report pagination wraps inside its body like the section footer', () => {
  const view = src('views/access/index.vue')
  const block = view.match(/\.table-pagination\s*\{([^}]*)\}/)?.[1] || ''
  assert.match(block, /display:\s*flex/)
  assert.match(block, /flex-wrap:\s*wrap/)
  assert.match(block, /justify-content:\s*flex-end/)
  const pager = view.match(/\.table-pagination :deep\(\.el-pagination\)\s*\{([^}]*)\}/)?.[1] || ''
  assert.match(pager, /max-width:\s*100%/)
  assert.match(pager, /flex-wrap:\s*wrap/)
})

test('directory failures are reported inside the create dialogs with retry', () => {
  const view = src('views/access/index.vue')
  const dialogs = view.slice(view.indexOf('<!-- Rule create -->'))
  assert.match(dialogs, /directoryError\.groups/)
  assert.match(dialogs, /@click="loadGroups"/)
  assert.match(dialogs, /:disabled="directoryError\.groups"/)
  assert.match(dialogs, /directoryError\.deviceGroups/)
  assert.match(dialogs, /@click="loadDeviceGroups"/)
  assert.match(dialogs, /:disabled="directoryError\.deviceGroups"/)
})
