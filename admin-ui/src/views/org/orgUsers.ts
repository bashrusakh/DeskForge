import type { OrgRole } from '@/utils/orgRoles'
import { DEFAULT_ORG_ROLE, isValidOrgRole } from '@/utils/orgRoles'
import { parseOrgId } from '@/utils/orgContext'
import { ENABLE_STATUS } from '@/utils/common_options'
import { canManageAccount, isValidAccountPassword } from '@/views/user/composables/accountActions'
import { orgErrorCode } from './orgErrors'

export interface OrgUserRow {
  id?: number
  username?: string
  email?: string
  nickname?: string
  org_role?: string
  group_id?: number
  status?: number
  created_at?: string
  updated_at?: string
  remark?: string
  [key: string]: unknown
}

export const ORG_USER_SORT_FIELDS = ['username', 'nickname', 'created_at'] as const
export type OrgUserSortField = typeof ORG_USER_SORT_FIELDS[number]
export const ORG_USER_PAGE_SIZES = [10, 20, 50, 100] as const

export interface OrgUserListContext {
  page: number
  page_size: number
  username: string
  email: string
  sort_by: OrgUserSortField
  sort_order: 'asc' | 'desc'
}

const positive = (value: unknown, fallback: number): number => {
  if (typeof value !== 'string' && typeof value !== 'number') return fallback
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : fallback
}

const allowedSort = new Set<string>(ORG_USER_SORT_FIELDS)

export function readOrgUserListContext (query: Record<string, unknown> = {}): OrgUserListContext {
  const size = positive(query.page_size, 10)
  const sortBy = typeof query.sort_by === 'string' && allowedSort.has(query.sort_by)
    ? query.sort_by as OrgUserSortField
    : 'username'
  return {
    page: positive(query.page, 1),
    page_size: (ORG_USER_PAGE_SIZES as readonly number[]).includes(size) ? size : 10,
    username: typeof query.username === 'string' ? query.username : '',
    email: typeof query.email === 'string' ? query.email : '',
    sort_by: sortBy,
    sort_order: query.sort_order === 'desc' ? 'desc' : 'asc',
  }
}

export function orgUserListRouteQuery (query: Record<string, unknown>): Record<string, string> {
  const value = readOrgUserListContext(query)
  return {
    page: String(value.page),
    page_size: String(value.page_size),
    username: value.username,
    email: value.email,
    sort_by: value.sort_by,
    sort_order: value.sort_order,
  }
}

export function parseOrgUserId (value: unknown): number | null {
  return parseOrgId(value)
}

export function nonNegativeOrgGroupId (value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value >= 0 ? value : null
  }
  if (typeof value !== 'string' || !/^\d+$/.test(value)) return null
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
}

export function positiveOrgGroupId (value: unknown): number | null {
  const parsed = nonNegativeOrgGroupId(value)
  return parsed !== null && parsed > 0 ? parsed : null
}

export function parseOrgGroupFallbackId (value: unknown): number | null {
  if (typeof value === 'string') {
    const trimmed = value.trim()
    if (!/^\d+$/.test(trimmed)) return null
    return positiveOrgGroupId(trimmed)
  }
  return positiveOrgGroupId(value)
}

export interface OrgGroupOption {
  id: number
  name: string
}

export function orgUserGroupLabel (
  groupId: unknown,
  groups: readonly OrgGroupOption[],
  defaultLabel: string,
): string {
  const id = nonNegativeOrgGroupId(groupId)
  if (id === null || id === 0) return defaultLabel
  const matched = groups.find(group => group.id === id)
  const name = typeof matched?.name === 'string' ? matched.name.trim() : ''
  return name || `#${id}`
}

export function orgUserStatusLabelKey (status: unknown): string {
  return status === ENABLE_STATUS ? 'AccountActive' : 'AccountBlocked'
}

export function orgUserStatusTagType (status: unknown): 'success' | 'info' {
  return status === ENABLE_STATUS ? 'success' : 'info'
}

export function isOrgUserSelf (user: unknown, currentUserId: number): boolean {
  const id = typeof user === 'object' && user !== null
    ? (user as { id?: unknown }).id
    : undefined
  return typeof id === 'number' && Number.isSafeInteger(id) && id > 0 &&
    Number.isSafeInteger(currentUserId) && currentUserId > 0 && id === currentUserId
}

export function canManageOrgUser (user: unknown, currentUserId: number): boolean {
  return canManageAccount(user, currentUserId)
}

export interface OrgUserFormState {
  username: string
  email: string
  nickname: string
  remark: string
  org_role: string
  group_id: number | null
  fallbackGroupId: string
  password: string
  confirmPassword: string
  withoutLocalPassword: boolean
}

export function createDefaultOrgUserForm (): OrgUserFormState {
  return {
    username: '',
    email: '',
    nickname: '',
    remark: '',
    org_role: DEFAULT_ORG_ROLE,
    group_id: 0,
    fallbackGroupId: '',
    password: '',
    confirmPassword: '',
    withoutLocalPassword: false,
  }
}

// Explicit editable fields only: server-owned identity/status/audit values
// never mark the form dirty.
export function orgUserFormSnapshot (form: OrgUserFormState): string {
  return JSON.stringify([
    form.username,
    form.email,
    form.nickname,
    form.remark,
    form.org_role,
    form.group_id ?? null,
    form.fallbackGroupId,
    form.password,
    form.confirmPassword,
    form.withoutLocalPassword,
  ])
}

export interface OrgUserRolePayloadOptions {
  includeRole?: boolean
}

export interface OrgUserCreatePayload {
  username: string
  email: string
  nickname: string
  remark: string
  org_role?: OrgRole
  group_id: number
  status: number
  password?: string
}

// Sends accepted create fields only. Group 0 is the organization default group;
// passwordless provisioning omits the local password entirely. Without
// org.roles.assign the role is omitted so the server applies its default.
export function buildOrgUserCreatePayload (
  form: OrgUserFormState,
  resolvedGroupId: number | null | undefined = form.group_id,
  options: OrgUserRolePayloadOptions = {},
): OrgUserCreatePayload | null {
  const groupId = nonNegativeOrgGroupId(resolvedGroupId)
  if (groupId === null) return null
  const payload: OrgUserCreatePayload = {
    username: form.username,
    email: form.email,
    nickname: form.nickname,
    remark: form.remark,
    group_id: groupId,
    status: ENABLE_STATUS,
  }
  if (options.includeRole !== false) {
    if (!isValidOrgRole(form.org_role)) return null
    payload.org_role = form.org_role
  }
  if (form.withoutLocalPassword === true) return payload
  if (!isValidAccountPassword(form.password) || form.password !== form.confirmPassword) return null
  return { ...payload, password: form.password }
}

export interface OrgUserUpdateBaseline {
  username: string
  email: string
  nickname: string
  remark: string
  group_id: number | null
  org_role: string
}

export interface OrgUserUpdateDraft {
  username: string
  email: string
  nickname: string
  remark: string
  org_role: string
  group_id?: number | null
}

export interface OrgUserUpdatePayload {
  id: number
  username?: string
  email?: string
  nickname?: string
  remark?: string
  group_id?: number
  org_role?: OrgRole
}

// Update sends only changed accepted fields. Group is omitted when null/
// undefined (unchanged/unknown directory fallback), and global role/status/
// password values are never sent. Without org.roles.assign the role is never
// included, preserving the stored value.
export function buildOrgUserUpdatePayload (
  id: number,
  baseline: OrgUserUpdateBaseline,
  draft: OrgUserUpdateDraft,
  options: OrgUserRolePayloadOptions = {},
): OrgUserUpdatePayload | null {
  if (!Number.isSafeInteger(id) || id <= 0) return null
  const payload: OrgUserUpdatePayload = { id }
  let changed = false
  if (draft.username !== baseline.username) {
    payload.username = draft.username
    changed = true
  }
  if (draft.email !== baseline.email) {
    payload.email = draft.email
    changed = true
  }
  if (draft.nickname !== baseline.nickname) {
    payload.nickname = draft.nickname
    changed = true
  }
  if (draft.remark !== baseline.remark) {
    payload.remark = draft.remark
    changed = true
  }
  if (draft.group_id !== undefined && draft.group_id !== null) {
    const groupId = positiveOrgGroupId(draft.group_id)
    if (groupId === null) return null
    if (groupId !== positiveOrgGroupId(baseline.group_id)) {
      payload.group_id = groupId
      changed = true
    }
  }
  if (options.includeRole !== false && draft.org_role !== baseline.org_role) {
    if (!isValidOrgRole(draft.org_role)) return null
    payload.org_role = draft.org_role
    changed = true
  }
  return changed ? payload : null
}

// Preserve a stored detail role as received: unknown read-only values are
// displayed as stored instead of being rewritten to the default role.
export function orgUserRoleFromDetail (value: unknown): string {
  return typeof value === 'string' ? value : ''
}

export type OrgUserGroupResolutionFailure =
  | 'invalid_fallback'
  | 'changed_without_directory'
  | 'invalid_group'

export type OrgUserGroupResolution =
  | { ok: true; groupId: number | null; explicit: boolean }
  | { ok: false; reason: OrgUserGroupResolutionFailure }

export interface OrgUserGroupSelectionInput {
  isEditing: boolean
  selectedGroupId?: number | null
  originalGroupId?: number | null
  directoryFailed: boolean
  fallbackGroupId?: unknown
}

// When the group directory is unavailable, create still works with the default
// group (0) and edit keeps the current group by omitting group_id. Any other
// group must be entered as an explicit positive group id fallback.
export function resolveOrgUserGroupSelection (input: OrgUserGroupSelectionInput): OrgUserGroupResolution {
  const selected = input.selectedGroupId ?? null
  const original = nonNegativeOrgGroupId(input.originalGroupId)
  if (input.directoryFailed) {
    const raw = typeof input.fallbackGroupId === 'string'
      ? input.fallbackGroupId.trim()
      : input.fallbackGroupId
    const hasFallback = typeof raw === 'string' ? raw.length > 0 : raw !== null && raw !== undefined
    if (hasFallback) {
      const fallback = typeof raw === 'string'
        ? positiveOrgGroupId(raw)
        : parseOrgGroupFallbackId(raw)
      if (fallback === null) return { ok: false, reason: 'invalid_fallback' }
      return { ok: true, groupId: fallback, explicit: true }
    }
    if (input.isEditing) {
      if (selected !== null && (original === null || selected !== original)) {
        return { ok: false, reason: 'changed_without_directory' }
      }
      return { ok: true, groupId: null, explicit: false }
    }
    if (selected !== null && selected !== 0) {
      return { ok: false, reason: 'changed_without_directory' }
    }
    return { ok: true, groupId: 0, explicit: false }
  }
  if (input.isEditing) {
    if (selected === original) return { ok: true, groupId: null, explicit: false }
    const chosen = positiveOrgGroupId(selected)
    if (chosen === null) return { ok: false, reason: 'invalid_group' }
    return { ok: true, groupId: chosen, explicit: true }
  }
  const chosen = nonNegativeOrgGroupId(selected)
  if (chosen === null) return { ok: false, reason: 'invalid_group' }
  return { ok: true, groupId: chosen, explicit: false }
}

export function orgUserGroupErrorKey (reason: OrgUserGroupResolutionFailure): string {
  if (reason === 'invalid_fallback') return 'OrgUserGroupIdInvalid'
  if (reason === 'changed_without_directory') return 'OrgUsersGroupDirectoryUnavailable'
  return 'OrgUserGroupInvalid'
}

export type OrgUserDeleteMode = 'disable' | 'delete'
export const DEFAULT_ORG_USER_DELETE_MODE: OrgUserDeleteMode = 'disable'

export interface OrgUserDeletePayload {
  id: number
  permanent: boolean
}

export function buildOrgUserDeletePayload (
  id: number,
  mode: OrgUserDeleteMode,
): OrgUserDeletePayload | null {
  if (!Number.isSafeInteger(id) || id <= 0) return null
  return { id, permanent: mode === 'delete' }
}

export function isOrgUserNotFoundError (error: unknown): boolean {
  const code = orgErrorCode(error)
  return code === 404 || code === 101
}
