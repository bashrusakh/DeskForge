import type { OrgPeerQuery } from '@/types/api'
import { ENABLE_STATUS } from '@/utils/common_options'
import { peerMatchStateKey } from '@/utils/peerPresence'
import { orgErrorCode } from './orgErrors'
import {
  PEER_STATUS_DISABLED,
  PEER_STATUS_ENABLED,
  peerHbbsStatus,
  peerIsMatched,
  peerStatusActionDisabled,
  type PeerManagementRow,
} from '@/views/peer/peerManagement'

export const ORG_DEVICE_SORT_FIELDS = ['id', 'hostname', 'last_online_time', 'created_at'] as const
export const ORG_DEVICE_PAGE_SIZES = [10, 20, 50, 100] as const
export const ORG_DEVICE_GROUP_NAME_MAX = 128

function positiveInt (value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value > 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value.trim())) return null
  const parsed = Number(value.trim())
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null
}

function nonNegativeInt (value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value >= 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value.trim())) return null
  const parsed = Number(value.trim())
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
}

function signedInt (value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) ? value : null
  }
  if (typeof value !== 'string' || !/^-?\d+$/.test(value.trim())) return null
  const parsed = Number(value.trim())
  return Number.isSafeInteger(parsed) ? parsed : null
}

export function parseOrgDeviceRowId (value: unknown): number | null {
  return positiveInt(value)
}

export function parseOrgDeviceGroupId (value: unknown): number | null {
  return positiveInt(value)
}

export function parseOrgDeviceIdFallback (value: unknown): number | null {
  return positiveInt(value)
}

export function nonNegativeOrgDeviceId (value: unknown): number | null {
  return nonNegativeInt(value)
}

export function orgDeviceListQuery (params: Record<string, unknown>): OrgPeerQuery {
  const query: OrgPeerQuery = {
    page: positiveInt(params.page) ?? 1,
    page_size: positiveInt(params.page_size) ?? 10,
  }
  const id = typeof params.id === 'string' ? params.id.trim() : ''
  if (id) query.id = id
  const hostname = typeof params.hostname === 'string' ? params.hostname.trim() : ''
  if (hostname) query.hostname = hostname
  const alias = typeof params.alias === 'string' ? params.alias.trim() : ''
  if (alias) query.alias = alias
  const username = typeof params.username === 'string' ? params.username.trim() : ''
  if (username) query.username = username
  const ip = typeof params.ip === 'string' ? params.ip.trim() : ''
  if (ip) query.ip = ip
  const uuids = typeof params.uuids === 'string' ? params.uuids.trim() : ''
  if (uuids) query.uuids = uuids
  const presence = typeof params.presence === 'string' ? params.presence : ''
  if (presence === 'online' || presence === 'offline' || presence === 'unknown') query.presence = presence
  const matchState = nonNegativeInt(params.match_state)
  if (matchState !== null && matchState <= 3) query.match_state = matchState
  const assignmentState = nonNegativeInt(params.assignment_state)
  if (assignmentState !== null && assignmentState <= 2) query.assignment_state = assignmentState
  const groupId = nonNegativeInt(params.group_id)
  if (groupId !== null) query.group_id = groupId
  const timeAgo = signedInt(params.time_ago)
  if (timeAgo !== null) query.time_ago = timeAgo
  const sortBy = typeof params.sort_by === 'string' &&
    (ORG_DEVICE_SORT_FIELDS as readonly string[]).includes(params.sort_by)
    ? params.sort_by
    : ''
  if (sortBy) {
    query.sort_by = sortBy
    query.sort_order = params.sort_order === 'desc' ? 'desc' : 'asc'
  }
  return query
}

export function orgDeviceMatchStateKey (value: unknown): string {
  return peerMatchStateKey(typeof value === 'number' ? value : -1)
}

export function orgDeviceMatchStateTagType (value: unknown): string {
  if (value === 1) return 'success'
  if (value === 2) return 'danger'
  if (value === 3) return 'warning'
  return 'info'
}

export function orgDeviceStatusHint (
  row: PeerManagementRow | null | undefined,
  confirmedAt: string | null,
  t: (key: string, params?: unknown) => string,
): string {
  if (peerHbbsStatus(row) === 'unknown') return t('PeerStatusUnknownHint')
  if (confirmedAt) return t('PeerStatusConfirmedAt', { time: confirmedAt })
  return t('PeerStatusConfirmedUnavailable', { reason: t('DashboardUnknown') })
}

function isOrgNotFoundError (error: unknown): boolean {
  const code = orgErrorCode(error)
  return code === 404 || code === 101
}

export function isOrgDeviceNotFoundError (error: unknown): boolean {
  return isOrgNotFoundError(error)
}

export function isOrgDeviceGroupNotFoundError (error: unknown): boolean {
  return isOrgNotFoundError(error)
}

export interface OrgDeviceActionState {
  matched: boolean
  enableDisabled: boolean
  disableDisabled: boolean
}

export function orgDeviceActionState (row: PeerManagementRow | null | undefined): OrgDeviceActionState {
  const matched = peerIsMatched(row)
  return {
    matched,
    enableDisabled: !matched || peerStatusActionDisabled(row, PEER_STATUS_ENABLED),
    disableDisabled: !matched || peerStatusActionDisabled(row, PEER_STATUS_DISABLED),
  }
}

export interface OrgPeerStatusPayload {
  row_id: number
  status: number
}

export function buildOrgPeerStatusPayload (rowId: unknown, status: unknown): OrgPeerStatusPayload | null {
  const id = parseOrgDeviceRowId(rowId)
  if (id === null || (status !== 0 && status !== 1)) return null
  return { row_id: id, status }
}

export interface OrgPeerDeletePayload {
  row_id: number
}

export function buildOrgPeerDeletePayload (rowId: unknown): OrgPeerDeletePayload | null {
  const id = parseOrgDeviceRowId(rowId)
  return id === null ? null : { row_id: id }
}

export type OrgPeerAssignFailure =
  | 'invalid_owner'
  | 'invalid_owner_fallback'
  | 'invalid_group'
  | 'invalid_group_fallback'
  | 'owner_changed_without_directory'
  | 'group_changed_without_directory'

export interface OrgPeerAssignSelectionInput {
  row?: PeerManagementRow | null
  userId?: unknown
  groupId?: unknown
  userDirectoryFailed?: boolean
  groupDirectoryFailed?: boolean
  userFallbackId?: unknown
  groupFallbackId?: unknown
}

export type OrgPeerAssignResolution =
  | { ok: true; userId: number; groupId: number }
  | { ok: false; reason: OrgPeerAssignFailure }

interface FallbackValue {
  present: boolean
  parsed: number | null
}

function readFallback (value: unknown): FallbackValue {
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!trimmed) return { present: false, parsed: null }
    return { present: true, parsed: parseOrgDeviceIdFallback(trimmed) }
  }
  if (value === null || value === undefined) return { present: false, parsed: null }
  return { present: true, parsed: parseOrgDeviceIdFallback(value) }
}

// Directory failure only restricts changing to an option that would have come
// from the failed directory. Keeping the stored value, clearing to 0, and an
// explicit #id fallback remain available because the device endpoints are not
// gated by the directory's feature policy.
export function resolveOrgPeerAssignSelection (input: OrgPeerAssignSelectionInput): OrgPeerAssignResolution {
  const originalUser = nonNegativeInt(input.row?.user_id) ?? 0
  const originalGroup = nonNegativeInt(input.row?.group_id) ?? 0

  let userId: number
  if (input.userDirectoryFailed) {
    const fallback = readFallback(input.userFallbackId)
    if (fallback.present) {
      if (fallback.parsed === null) return { ok: false, reason: 'invalid_owner_fallback' }
      userId = fallback.parsed
    } else {
      const selected = nonNegativeInt(input.userId)
      if (selected === null) return { ok: false, reason: 'invalid_owner' }
      if (selected !== 0 && selected !== originalUser) {
        return { ok: false, reason: 'owner_changed_without_directory' }
      }
      userId = selected
    }
  } else {
    const selected = nonNegativeInt(input.userId)
    if (selected === null) return { ok: false, reason: 'invalid_owner' }
    userId = selected
  }

  let groupId: number
  if (input.groupDirectoryFailed) {
    const fallback = readFallback(input.groupFallbackId)
    if (fallback.present) {
      if (fallback.parsed === null) return { ok: false, reason: 'invalid_group_fallback' }
      groupId = fallback.parsed
    } else {
      const selected = nonNegativeInt(input.groupId)
      if (selected === null) return { ok: false, reason: 'invalid_group' }
      if (selected !== 0 && selected !== originalGroup) {
        return { ok: false, reason: 'group_changed_without_directory' }
      }
      groupId = selected
    }
  } else {
    const selected = nonNegativeInt(input.groupId)
    if (selected === null) return { ok: false, reason: 'invalid_group' }
    groupId = selected
  }

  return { ok: true, userId, groupId }
}

export function orgPeerAssignErrorKey (reason: OrgPeerAssignFailure): string {
  switch (reason) {
    case 'invalid_owner_fallback': return 'OrgDeviceOwnerIdInvalid'
    case 'invalid_group_fallback': return 'OrgDeviceGroupIdInvalid'
    case 'owner_changed_without_directory': return 'OrgDeviceOwnerChangedWithoutDirectory'
    case 'group_changed_without_directory': return 'OrgDeviceGroupChangedWithoutDirectory'
    case 'invalid_owner': return 'OrgDeviceOwnerInvalid'
    case 'invalid_group': return 'OrgDeviceGroupInvalid'
  }
}

export interface OrgDeviceDirectoryUser {
  id?: number
  username?: string
  status?: number
}

export interface OrgDeviceOwnerOption {
  id: number
  label: string
  blocked: boolean
  disabled: boolean
  fallback: boolean
}

export function orgDeviceOwnerOptions (
  users: readonly OrgDeviceDirectoryUser[] | null | undefined,
  currentUserId?: unknown,
): OrgDeviceOwnerOption[] {
  const options: OrgDeviceOwnerOption[] = []
  const seen = new Set<number>()
  for (const user of users ?? []) {
    const id = positiveInt(user?.id)
    if (id === null || seen.has(id)) continue
    seen.add(id)
    const username = typeof user.username === 'string' ? user.username.trim() : ''
    const blocked = user.status !== ENABLE_STATUS
    options.push({
      id,
      label: username || `#${id}`,
      blocked,
      disabled: blocked,
      fallback: false,
    })
  }
  const current = positiveInt(currentUserId)
  if (current !== null && !seen.has(current)) {
    options.push({ id: current, label: `#${current}`, blocked: false, disabled: false, fallback: true })
  }
  return options
}

export interface OrgDeviceDirectoryGroup {
  id?: number
  name?: string
}

export interface OrgDeviceGroupOption {
  id: number
  label: string
  fallback: boolean
}

export function orgDeviceGroupOptions (
  groups: readonly OrgDeviceDirectoryGroup[] | null | undefined,
  currentGroupId?: unknown,
): OrgDeviceGroupOption[] {
  const options: OrgDeviceGroupOption[] = []
  const seen = new Set<number>()
  for (const group of groups ?? []) {
    const id = positiveInt(group?.id)
    if (id === null || seen.has(id)) continue
    seen.add(id)
    const name = typeof group.name === 'string' ? group.name.trim() : ''
    options.push({ id, label: name || `#${id}`, fallback: false })
  }
  const current = positiveInt(currentGroupId)
  if (current !== null && !seen.has(current)) {
    options.push({ id: current, label: `#${current}`, fallback: true })
  }
  return options
}

export interface OrgDeviceGroupNameRow {
  id?: unknown
  name?: unknown
}

export type OrgDeviceGroupNameValidation =
  | { ok: true; name: string }
  | { ok: false; errorKey: string }

export function normalizeOrgDeviceGroupName (value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

// Name trimming, length bounds and duplicate detection are client-side UX only.
// The backend accepts any non-empty name and does not enforce uniqueness.
export function validateOrgDeviceGroupName (
  name: unknown,
  existing: readonly OrgDeviceGroupNameRow[] | null | undefined = [],
  editingId: unknown = 0,
): OrgDeviceGroupNameValidation {
  const trimmed = normalizeOrgDeviceGroupName(name)
  if (!trimmed) return { ok: false, errorKey: 'OrgDeviceGroupNameRequired' }
  if (trimmed.length > ORG_DEVICE_GROUP_NAME_MAX) {
    return { ok: false, errorKey: 'OrgDeviceGroupNameTooLong' }
  }
  const currentId = positiveInt(editingId) ?? 0
  const normalized = trimmed.toLowerCase()
  const duplicate = (existing ?? []).some(row => {
    const id = positiveInt(row?.id) ?? 0
    if (currentId > 0 && id === currentId) return false
    return normalizeOrgDeviceGroupName(row?.name).toLowerCase() === normalized
  })
  if (duplicate) return { ok: false, errorKey: 'OrgDeviceGroupNameDuplicate' }
  return { ok: true, name: trimmed }
}

export interface OrgDeviceGroupCreatePayload {
  name: string
}

export function buildOrgDeviceGroupCreatePayload (name: unknown): OrgDeviceGroupCreatePayload | null {
  const trimmed = normalizeOrgDeviceGroupName(name)
  if (!trimmed || trimmed.length > ORG_DEVICE_GROUP_NAME_MAX) return null
  return { name: trimmed }
}

export interface OrgDeviceGroupUpdatePayload {
  id: number
  name: string
}

export function buildOrgDeviceGroupUpdatePayload (
  id: unknown,
  name: unknown,
): OrgDeviceGroupUpdatePayload | null {
  const groupId = positiveInt(id)
  const trimmed = normalizeOrgDeviceGroupName(name)
  if (groupId === null || !trimmed || trimmed.length > ORG_DEVICE_GROUP_NAME_MAX) return null
  return { id: groupId, name: trimmed }
}

export interface OrgDeviceGroupDeletePayload {
  id: number
  name: string
}

export function buildOrgDeviceGroupDeletePayload (
  id: unknown,
  name: unknown,
): OrgDeviceGroupDeletePayload | null {
  const groupId = positiveInt(id)
  if (groupId === null) return null
  return { id: groupId, name: typeof name === 'string' ? name : '' }
}
