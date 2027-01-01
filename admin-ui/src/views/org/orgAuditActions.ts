// Server-observed audit labels. Known server constants map to localized keys;
// any future or unknown backend value stays visible as raw text.

export const ORG_SERVER_AUDIT_ACTIONS = [
  'peer_delete',
  'peer_status',
  'peer_assign',
  'peer_metadata_update',
  'my_session_revoke',
  'user_delete',
  'access_policy_update',
  'access_group_delete',
  'device_group_delete',
  'user_group_rule_create',
  'user_group_rule_delete',
  'device_group_grant_create',
  'device_group_grant_delete',
  'device_token_create',
  'device_token_revoke',
  'device_deploy',
  'device_deploy_consume',
  'device_cli',
  'backup_export',
  'organization_create',
  'organization_update',
  'organization_disable',
  'organization_delete',
  'organization_select',
  'organization_user_create',
  'organization_user_update',
  'organization_user_status',
  'organization_user_delete',
  'organization_user_password_reset',
] as const

export type OrgServerAuditAction = typeof ORG_SERVER_AUDIT_ACTIONS[number]

export const ORG_SERVER_AUDIT_ACTION_LABEL_KEYS: Record<OrgServerAuditAction, string> = {
  peer_delete: 'OrgAuditActionPeerDelete',
  peer_status: 'OrgAuditActionPeerStatus',
  peer_assign: 'OrgAuditActionPeerAssign',
  peer_metadata_update: 'OrgAuditActionPeerMetadataUpdate',
  my_session_revoke: 'OrgAuditActionMySessionRevoke',
  user_delete: 'OrgAuditActionUserDelete',
  access_policy_update: 'OrgAuditActionAccessPolicyUpdate',
  access_group_delete: 'OrgAuditActionAccessGroupDelete',
  device_group_delete: 'OrgAuditActionDeviceGroupDelete',
  user_group_rule_create: 'OrgAuditActionUserGroupRuleCreate',
  user_group_rule_delete: 'OrgAuditActionUserGroupRuleDelete',
  device_group_grant_create: 'OrgAuditActionDeviceGroupGrantCreate',
  device_group_grant_delete: 'OrgAuditActionDeviceGroupGrantDelete',
  device_token_create: 'OrgAuditActionDeviceTokenCreate',
  device_token_revoke: 'OrgAuditActionDeviceTokenRevoke',
  device_deploy: 'OrgAuditActionDeviceDeploy',
  device_deploy_consume: 'OrgAuditActionDeviceDeployConsume',
  device_cli: 'OrgAuditActionDeviceCli',
  backup_export: 'OrgAuditActionBackupExport',
  organization_create: 'OrgAuditActionOrganizationCreate',
  organization_update: 'OrgAuditActionOrganizationUpdate',
  organization_disable: 'OrgAuditActionOrganizationDisable',
  organization_delete: 'OrgAuditActionOrganizationDelete',
  organization_select: 'OrgAuditActionOrganizationSelect',
  organization_user_create: 'OrgAuditActionOrganizationUserCreate',
  organization_user_update: 'OrgAuditActionOrganizationUserUpdate',
  organization_user_status: 'OrgAuditActionOrganizationUserStatus',
  organization_user_delete: 'OrgAuditActionOrganizationUserDelete',
  organization_user_password_reset: 'OrgAuditActionOrganizationUserPasswordReset',
}

export const ORG_SERVER_AUDIT_RESULTS = ['success', 'failure', 'unknown', 'partial'] as const
export type OrgServerAuditResult = typeof ORG_SERVER_AUDIT_RESULTS[number]

export const ORG_SERVER_AUDIT_RESULT_LABEL_KEYS: Record<OrgServerAuditResult, string> = {
  success: 'OrgAuditResultSuccess',
  failure: 'OrgAuditResultFailure',
  unknown: 'OrgAuditResultUnknown',
  partial: 'OrgAuditResultPartial',
}

const hasOwn = (record: object, key: string): boolean =>
  Object.prototype.hasOwnProperty.call(record, key)

const nonNegativeInt = (value: unknown): number | null => {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value >= 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value.trim())) return null
  const parsed = Number(value.trim())
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
}

export function serverAuditActionKey (action: unknown): string | null {
  const raw = typeof action === 'string' ? action.trim() : ''
  if (!raw || !hasOwn(ORG_SERVER_AUDIT_ACTION_LABEL_KEYS, raw)) return null
  return ORG_SERVER_AUDIT_ACTION_LABEL_KEYS[raw as OrgServerAuditAction]
}

export function serverAuditResultKey (result: unknown): string | null {
  const raw = typeof result === 'string' ? result.trim() : ''
  if (!raw || !hasOwn(ORG_SERVER_AUDIT_RESULT_LABEL_KEYS, raw)) return null
  return ORG_SERVER_AUDIT_RESULT_LABEL_KEYS[raw as OrgServerAuditResult]
}

export function serverAuditActionLabel (action: unknown, t: (key: string) => string): string {
  if (typeof action !== 'string') return '—'
  const raw = action.trim()
  if (!raw) return '—'
  const key = serverAuditActionKey(raw)
  return key ? t(key) : raw
}

export function serverAuditResultLabel (result: unknown, t: (key: string) => string): string {
  if (typeof result !== 'string') return '—'
  const raw = result.trim()
  if (!raw) return '—'
  const key = serverAuditResultKey(raw)
  return key ? t(key) : raw
}

export function serverAuditResultTagType (result: unknown): 'success' | 'danger' | 'warning' | 'info' {
  const raw = typeof result === 'string' ? result.trim() : ''
  if (raw === 'success') return 'success'
  if (raw === 'failure') return 'danger'
  if (raw === 'partial') return 'warning'
  return 'info'
}

export interface OrgServerAuditFilterOption {
  value: string
  label: string
}

export function serverAuditActionOptions (
  t: (key: string) => string,
  current?: unknown,
): OrgServerAuditFilterOption[] {
  const options: OrgServerAuditFilterOption[] = ORG_SERVER_AUDIT_ACTIONS.map(action => ({
    value: action,
    label: t(ORG_SERVER_AUDIT_ACTION_LABEL_KEYS[action]),
  }))
  const raw = typeof current === 'string' ? current.trim() : ''
  if (raw && !serverAuditActionKey(raw)) options.push({ value: raw, label: raw })
  return options
}

export function serverAuditResultOptions (
  t: (key: string) => string,
  current?: unknown,
): OrgServerAuditFilterOption[] {
  const options: OrgServerAuditFilterOption[] = ORG_SERVER_AUDIT_RESULTS.map(result => ({
    value: result,
    label: t(ORG_SERVER_AUDIT_RESULT_LABEL_KEYS[result]),
  }))
  const raw = typeof current === 'string' ? current.trim() : ''
  if (raw && !serverAuditResultKey(raw)) options.push({ value: raw, label: raw })
  return options
}

export function serverAuditOperatorLabel (
  row: { operator_user_id?: unknown, operator_name?: unknown } | null | undefined,
  systemLabel: string,
): string {
  const id = nonNegativeInt(row?.operator_user_id)
  if (id === 0) return systemLabel
  const name = typeof row?.operator_name === 'string' ? row.operator_name.trim() : ''
  if (id !== null && id > 0) return name || `#${id}`
  return name || '—'
}
