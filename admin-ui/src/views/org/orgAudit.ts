import type {
  OrgAuditConnQuery,
  OrgAuditFileQuery,
  OrgLoginLogQuery,
  OrgServerAuditQuery,
} from '@/types/api'
import { orgLocation, type OrgLocation } from '@/utils/orgContext.ts'
import { historyRangeParams } from '@/utils/historyRange.ts'

export const ORG_AUDIT_TAB_IDS = ['login', 'connections', 'files', 'server'] as const
export type OrgAuditTab = typeof ORG_AUDIT_TAB_IDS[number]
export const DEFAULT_ORG_AUDIT_TAB: OrgAuditTab = 'login'
export const ORG_AUDIT_PAGE_SIZES = [10, 20, 50, 100] as const
export const ORG_AUDIT_LOGIN_SORT_FIELDS = ['created_at'] as const
export const ORG_AUDIT_CONN_SORT_FIELDS = ['created_at', 'close_time'] as const
export const ORG_AUDIT_FILE_SORT_FIELDS = ['created_at'] as const

const positiveInt = (value: unknown): number | null => {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value > 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value.trim())) return null
  const parsed = Number(value.trim())
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null
}

const nonNegativeInt = (value: unknown): number | null => {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value >= 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value.trim())) return null
  const parsed = Number(value.trim())
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
}

const trimmed = (value: unknown): string => typeof value === 'string' ? value.trim() : ''

export function isOrgAuditTab (value: unknown): value is OrgAuditTab {
  return typeof value === 'string' && (ORG_AUDIT_TAB_IDS as readonly string[]).includes(value)
}

export function parseOrgAuditTab (value: unknown): OrgAuditTab {
  return isOrgAuditTab(value) ? value : DEFAULT_ORG_AUDIT_TAB
}

export function orgAuditTabLocation (
  tab: unknown,
  isGlobalAdmin: boolean,
  selectedOrgId: unknown,
): OrgLocation {
  return orgLocation('OrgAudit', isGlobalAdmin, selectedOrgId, { tab: parseOrgAuditTab(tab) })
}

export interface OrgAuditBaseQuery {
  page: number
  page_size: number
  created_from?: string
  created_to?: string
}

export function orgAuditBaseQuery (params: Record<string, unknown>): OrgAuditBaseQuery {
  const page = positiveInt(params.page) ?? 1
  const requestedSize = positiveInt(params.page_size)
  const page_size = requestedSize !== null && (ORG_AUDIT_PAGE_SIZES as readonly number[]).includes(requestedSize)
    ? requestedSize
    : 10
  const range = historyRangeParams({ createdRange: params.createdRange }) as {
    created_from?: string
    created_to?: string
  }
  const query: OrgAuditBaseQuery = { page, page_size }
  if (range.created_from) query.created_from = range.created_from
  if (range.created_to) query.created_to = range.created_to
  return query
}

function assignSort (
  query: { sort_by?: string, sort_order?: string },
  params: Record<string, unknown>,
  allowed: readonly string[],
): void {
  const sortBy = typeof params.sort_by === 'string' && allowed.includes(params.sort_by)
    ? params.sort_by
    : ''
  if (!sortBy) return
  query.sort_by = sortBy
  query.sort_order = params.sort_order === 'desc' ? 'desc' : 'asc'
}

export interface OrgAuditDirectoryUser {
  id?: number
  username?: string
}

export function parseOrgAuditUserIdFallback (value: unknown): number | null {
  return positiveInt(value)
}

export interface OrgAuditUserFilterResolution {
  userId: number | null
  fallbackError: boolean
}

export class OrgAuditFilterValidationError extends Error {
  readonly code = 'org_audit_user_id_invalid'

  constructor () {
    super('Invalid organization audit user ID fallback')
    this.name = 'OrgAuditFilterValidationError'
  }
}

export function resolveOrgAuditUserFilter (
  selected: unknown,
  fallbackInput: unknown,
): OrgAuditUserFilterResolution {
  const fallback = trimmed(fallbackInput)
  if (fallback) {
    const parsed = parseOrgAuditUserIdFallback(fallback)
    return { userId: parsed, fallbackError: parsed === null }
  }
  return { userId: parseOrgAuditUserIdFallback(selected), fallbackError: false }
}

export function orgAuditUserFilterErrorKey (
  selected: unknown,
  fallbackInput: unknown,
): string {
  return resolveOrgAuditUserFilter(selected, fallbackInput).fallbackError
    ? 'OrgAuditUserIdInvalid'
    : ''
}

export interface OrgAuditUserOption {
  value: number
  label: string
}

export function orgAuditUserOptions (
  users: readonly OrgAuditDirectoryUser[] | null | undefined,
  selectedId?: unknown,
): OrgAuditUserOption[] {
  const options: OrgAuditUserOption[] = []
  const seen = new Set<number>()
  for (const user of users ?? []) {
    const id = positiveInt(user?.id)
    if (id === null || seen.has(id)) continue
    seen.add(id)
    options.push({ value: id, label: trimmed(user?.username) || `#${id}` })
  }
  const selected = positiveInt(selectedId)
  if (selected !== null && !seen.has(selected)) {
    options.push({ value: selected, label: `#${selected}` })
  }
  return options
}

export function orgAuditUserLabel (
  userId: unknown,
  users: readonly OrgAuditDirectoryUser[] | null | undefined,
): string {
  const id = positiveInt(userId)
  if (id === null) return '—'
  const matched = (users ?? []).find(user => positiveInt(user?.id) === id)
  const name = trimmed(matched?.username)
  return name || `#${id}`
}

export function orgAuditLoginPeerLabel (row: Record<string, unknown> | null | undefined): string {
  const deviceId = trimmed(row?.device_id)
  if (deviceId) return deviceId
  const uuid = trimmed(row?.uuid)
  if (uuid) return uuid
  return '—'
}

export function orgLoginLogQuery (params: Record<string, unknown>): OrgLoginLogQuery {
  const query: OrgLoginLogQuery = orgAuditBaseQuery(params)
  const user = resolveOrgAuditUserFilter(params.user_id, params.user_id_fallback)
  if (user.fallbackError) throw new OrgAuditFilterValidationError()
  if (user.userId !== null) query.user_id = user.userId
  assignSort(query, params, ORG_AUDIT_LOGIN_SORT_FIELDS)
  return query
}

export function orgAuditConnQuery (params: Record<string, unknown>): OrgAuditConnQuery {
  const query: OrgAuditConnQuery = orgAuditBaseQuery(params)
  const peerId = trimmed(params.peer_id)
  if (peerId) query.peer_id = peerId
  const fromPeer = trimmed(params.from_peer)
  if (fromPeer) query.from_peer = fromPeer
  const guid = trimmed(params.guid)
  if (guid) query.guid = guid
  const source = trimmed(params.source)
  if (source) query.source = source
  assignSort(query, params, ORG_AUDIT_CONN_SORT_FIELDS)
  return query
}

export function orgAuditFileQuery (params: Record<string, unknown>): OrgAuditFileQuery {
  const query: OrgAuditFileQuery = orgAuditBaseQuery(params)
  const peerId = trimmed(params.peer_id)
  if (peerId) query.peer_id = peerId
  const fromPeer = trimmed(params.from_peer)
  if (fromPeer) query.from_peer = fromPeer
  const guid = trimmed(params.guid)
  if (guid) query.guid = guid
  const source = trimmed(params.source)
  if (source) query.source = source
  assignSort(query, params, ORG_AUDIT_FILE_SORT_FIELDS)
  return query
}

export function orgServerAuditQuery (params: Record<string, unknown>): OrgServerAuditQuery {
  const query: OrgServerAuditQuery = orgAuditBaseQuery(params)
  const action = trimmed(params.action)
  if (action) query.action = action
  const result = trimmed(params.result)
  if (result) query.result = result
  const objectId = trimmed(params.object_id)
  if (objectId) query.object_id = objectId
  const objectGuid = trimmed(params.object_guid)
  if (objectGuid) query.object_guid = objectGuid
  const operatorUserId = nonNegativeInt(params.operator_user_id)
  if (operatorUserId !== null) query.operator_user_id = operatorUserId
  query.sort_order = params.sort_order === 'asc' ? 'asc' : 'desc'
  return query
}
