// Pure helpers of the access-control page: request payloads, the honest
// save-result comparison and report formatting. No Vue or API imports, so
// node --test can load this module directly.

export type UnassignedMode = 'any' | 'logged_in' | 'admin_only'

// The only accepted AccessPolicy.Unassigned values (admin.AccessPolicyForm).
export const UNASSIGNED_MODES: readonly UnassignedMode[] = ['any', 'logged_in', 'admin_only']

export const isUnassignedMode = (mode: string): mode is UnassignedMode =>
  (UNASSIGNED_MODES as readonly string[]).includes(mode)

// A POST success is not a stored-value proof: the caller re-reads the policy.
export const POLICY_OUTCOME = {
  SAVED: 'saved',
  NOT_APPLIED: 'not_applied',
  ERROR: 'error',
} as const
export type PolicyOutcome = (typeof POLICY_OUTCOME)[keyof typeof POLICY_OUTCOME]

const MODE_LABEL_KEYS: Record<string, string> = {
  any: 'UnassignedModeAny',
  logged_in: 'UnassignedModeLoggedIn',
  admin_only: 'UnassignedModeAdminOnly',
}

export function unassignedModeLabelKey (mode: string): string {
  return MODE_LABEL_KEYS[mode] || 'AccessPolicyUnset'
}

export interface PolicyFields {
  unassigned?: string | null
  require_deployment?: boolean | null
}

export interface PolicyPayload {
  unassigned: UnassignedMode
  require_deployment: boolean
}

// policyPayload returns the exact POST /access/policy body, or null when the
// mode is not one the server accepts.
export function policyPayload (mode: string, requireDeployment: boolean): PolicyPayload | null {
  if (!isUnassignedMode(mode)) return null
  return { unassigned: mode, require_deployment: !!requireDeployment }
}

// policySaveOutcome compares the re-read policy view with what the form asked
// to store. A missing view is an error, a different stored value is an honest
// "not applied" instead of a fake success.
export function policySaveOutcome (
  view: PolicyFields | null | undefined,
  mode: string,
  requireDeployment: boolean,
): PolicyOutcome {
  if (!view) return POLICY_OUTCOME.ERROR
  const applied = view.unassigned === mode &&
    !!view.require_deployment === !!requireDeployment
  return applied ? POLICY_OUTCOME.SAVED : POLICY_OUTCOME.NOT_APPLIED
}

// policyHasChanges reports whether the editable form differs from the values
// the last server read returned. The save outcome describes exactly that
// baseline, so it must not stay visible once the form no longer matches it.
export function policyHasChanges (
  form: PolicyFields | null | undefined,
  baseline: PolicyFields | null | undefined,
): boolean {
  if (!baseline) return false
  return String(form?.unassigned || '') !== String(baseline.unassigned || '') ||
    !!form?.require_deployment !== !!baseline.require_deployment
}

const OUTCOME_KEYS: Record<string, string> = {
  saved: 'AccessPolicySaved',
  not_applied: 'AccessPolicyNotApplied',
  error: 'AccessPolicySaveFailed',
}

export function policyOutcomeKey (outcome: string): string {
  return OUTCOME_KEYS[outcome] || ''
}

type TagType = 'success' | 'warning' | 'danger' | 'info'

const OUTCOME_TAG_TYPES: Record<string, TagType> = {
  saved: 'success',
  not_applied: 'warning',
  error: 'danger',
}

export function policyOutcomeTagType (outcome: string): TagType {
  return OUTCOME_TAG_TYPES[outcome] || 'info'
}

export interface ReportMode {
  mode: string
  key: string
  configured: boolean
  labelKey: string
}

// reportMode describes the report's unassigned mode: the stored valid mode when
// configured, otherwise the mode initialization would write from MUST_LOGIN.
export function reportMode (report: { unassigned?: string, configured?: boolean } | null | undefined): ReportMode {
  const mode = report?.unassigned || ''
  return {
    mode,
    key: unassignedModeLabelKey(mode),
    configured: !!report?.configured,
    labelKey: report?.configured ? 'AccessModeStored' : 'AccessModeWouldBe',
  }
}

export function mustLoginLabelKey (value: unknown): string {
  return value ? 'MustLoginOn' : 'MustLoginOff'
}

// Independent matched-device predicates, in the order the report returns them.
const REPORT_COUNTS: ReadonlyArray<readonly [string, string]> = [
  ['total', 'AccessCountTotal'],
  ['assigned_verified', 'AssignedVerified'],
  ['assigned_unverified', 'AssignedUnverified'],
  ['group_assigned', 'GroupAssigned'],
  ['unassigned', 'AccessCountUnassigned'],
  ['hbbs_disabled', 'HbbsDisabled'],
]

export interface ReportCountRow {
  field: string
  key: string
  value: number
}

// reportCountRows formats a received report only. An unavailable HBBS read is
// an error state and must never reach this function with zero-filled counts.
export function reportCountRows (counts: Record<string, unknown> | null | undefined): ReportCountRow[] {
  return REPORT_COUNTS.map(([field, key]) => ({
    field,
    key,
    value: Number(counts?.[field]) || 0,
  }))
}

export const GRANTEE_TYPES = ['user', 'group'] as const
export type GranteeType = (typeof GRANTEE_TYPES)[number]

export const isGranteeType = (value: string): value is GranteeType =>
  (GRANTEE_TYPES as readonly string[]).includes(value)

export function granteeLabelKey (type: string): string {
  return type === 'group' ? 'Group' : 'User'
}

export interface RulePayload {
  from_group_id: number
  to_group_id: number
}

// buildRulePayload validates the create dialog. Equal ids are allowed: the pair
// is the intra-group rule.
export function buildRulePayload (fromGroupId: unknown, toGroupId: unknown): RulePayload | null {
  const from = Number(fromGroupId)
  const to = Number(toGroupId)
  if (!Number.isInteger(from) || !Number.isInteger(to) || from <= 0 || to <= 0) return null
  return { from_group_id: from, to_group_id: to }
}

export interface GrantPayload {
  device_group_id: number
  grantee_type: GranteeType
  grantee_id: number
}

export function buildGrantPayload (
  deviceGroupId: unknown,
  granteeType: string,
  granteeId: unknown,
): GrantPayload | null {
  const deviceGroup = Number(deviceGroupId)
  const grantee = Number(granteeId)
  if (!isGranteeType(granteeType)) return null
  if (!Number.isInteger(deviceGroup) || deviceGroup <= 0) return null
  if (!Number.isInteger(grantee) || grantee <= 0) return null
  return {
    device_group_id: deviceGroup,
    grantee_type: granteeType,
    grantee_id: grantee,
  }
}

export interface ReportPage {
  page: number
  page_size: number
}

// The report's unverified list is capped at 100 rows per page by the server.
export function normalizeReportPage (page: unknown, pageSize: unknown): ReportPage {
  return {
    page: Math.max(1, Number(page) || 1),
    page_size: Math.min(100, Math.max(1, Number(pageSize) || 20)),
  }
}
