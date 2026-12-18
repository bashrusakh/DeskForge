// Pure helpers of the access-control page: request payloads, the honest
// save-result comparison and report formatting. No Vue or API imports, so
// node --test can load this module directly.

// The only accepted AccessPolicy.Unassigned values (admin.AccessPolicyForm).
export const UNASSIGNED_MODES = ['any', 'logged_in', 'admin_only']

// A POST success is not a stored-value proof: the caller re-reads the policy.
export const POLICY_OUTCOME = Object.freeze({
  SAVED: 'saved',
  NOT_APPLIED: 'not_applied',
  ERROR: 'error',
})

export function unassignedModeLabelKey (mode) {
  return {
    any: 'UnassignedModeAny',
    logged_in: 'UnassignedModeLoggedIn',
    admin_only: 'UnassignedModeAdminOnly',
  }[mode] || 'AccessPolicyUnset'
}

// policyPayload returns the exact POST /access/policy body, or null when the
// mode is not one the server accepts.
export function policyPayload (mode, requireDeployment) {
  if (!UNASSIGNED_MODES.includes(mode)) return null
  return { unassigned: mode, require_deployment: !!requireDeployment }
}

// policySaveOutcome compares the re-read policy view with what the form asked
// to store. A missing view is an error, a different stored value is an honest
// "not applied" instead of a fake success.
export function policySaveOutcome (view, mode, requireDeployment) {
  if (!view) return POLICY_OUTCOME.ERROR
  const applied = view.unassigned === mode &&
    !!view.require_deployment === !!requireDeployment
  return applied ? POLICY_OUTCOME.SAVED : POLICY_OUTCOME.NOT_APPLIED
}

// policyHasChanges reports whether the editable form differs from the values
// the last server read returned. The save outcome describes exactly that
// baseline, so it must not stay visible once the form no longer matches it.
export function policyHasChanges (form, baseline) {
  if (!baseline) return false
  return String(form?.unassigned || '') !== String(baseline.unassigned || '') ||
    !!form?.require_deployment !== !!baseline.require_deployment
}

export function policyOutcomeKey (outcome) {
  return {
    saved: 'AccessPolicySaved',
    not_applied: 'AccessPolicyNotApplied',
    error: 'AccessPolicySaveFailed',
  }[outcome] || ''
}

export function policyOutcomeTagType (outcome) {
  return { saved: 'success', not_applied: 'warning', error: 'danger' }[outcome] || 'info'
}

// reportMode describes the report's unassigned mode: the stored valid mode when
// configured, otherwise the mode initialization would write from MUST_LOGIN.
export function reportMode (report) {
  const mode = report?.unassigned || ''
  return {
    mode,
    key: unassignedModeLabelKey(mode),
    configured: !!report?.configured,
    labelKey: report?.configured ? 'AccessModeStored' : 'AccessModeWouldBe',
  }
}

export function mustLoginLabelKey (value) {
  return value ? 'MustLoginOn' : 'MustLoginOff'
}

// Independent matched-device predicates, in the order the report returns them.
const REPORT_COUNTS = [
  ['total', 'AccessCountTotal'],
  ['assigned_verified', 'AssignedVerified'],
  ['assigned_unverified', 'AssignedUnverified'],
  ['group_assigned', 'GroupAssigned'],
  ['unassigned', 'AccessCountUnassigned'],
  ['hbbs_disabled', 'HbbsDisabled'],
]

// reportCountRows formats a received report only. An unavailable HBBS read is
// an error state and must never reach this function with zero-filled counts.
export function reportCountRows (counts) {
  return REPORT_COUNTS.map(([field, key]) => ({
    field,
    key,
    value: Number(counts?.[field]) || 0,
  }))
}

export const GRANTEE_TYPES = ['user', 'group']

export function granteeLabelKey (type) {
  return type === 'group' ? 'Group' : 'User'
}

// buildRulePayload validates the create dialog. Equal ids are allowed: the pair
// is the intra-group rule.
export function buildRulePayload (fromGroupId, toGroupId) {
  const from = Number(fromGroupId)
  const to = Number(toGroupId)
  if (!Number.isInteger(from) || !Number.isInteger(to) || from <= 0 || to <= 0) return null
  return { from_group_id: from, to_group_id: to }
}

export function buildGrantPayload (deviceGroupId, granteeType, granteeId) {
  const deviceGroup = Number(deviceGroupId)
  const grantee = Number(granteeId)
  if (!GRANTEE_TYPES.includes(granteeType)) return null
  if (!Number.isInteger(deviceGroup) || deviceGroup <= 0) return null
  if (!Number.isInteger(grantee) || grantee <= 0) return null
  return {
    device_group_id: deviceGroup,
    grantee_type: granteeType,
    grantee_id: grantee,
  }
}

// The report's unverified list is capped at 100 rows per page by the server.
export function normalizeReportPage (page, pageSize) {
  return {
    page: Math.max(1, Number(page) || 1),
    page_size: Math.min(100, Math.max(1, Number(pageSize) || 20)),
  }
}
