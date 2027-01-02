import { parseOrgId } from '@/utils/orgContext'
import { orgErrorCode } from '@/views/org/orgErrors'
import type { Organization } from '@/types/api'

// Pure helpers for the global organizations management screen. The server
// remains the authority for organization validation and delete eligibility.

export const ORGANIZATION_PAGE_SIZES = [10, 20, 50, 100] as const
export const ORGANIZATION_NAME_MAX_LENGTH = 128
export const ORGANIZATION_STATUS_DISABLED = 0
export const ORGANIZATION_STATUS_ENABLED = 1

export interface OrganizationListContext {
  page: number
  page_size: number
}

const positiveInt = (value: unknown, fallback: number): number => {
  if (typeof value !== 'string' && typeof value !== 'number') return fallback
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed > 0 ? parsed : fallback
}

export function readOrganizationListContext (query: Record<string, unknown> = {}): OrganizationListContext {
  const size = positiveInt(query.page_size, 10)
  return {
    page: positiveInt(query.page, 1),
    page_size: (ORGANIZATION_PAGE_SIZES as readonly number[]).includes(size) ? size : 10,
  }
}

export function organizationListRouteQuery (query: Record<string, unknown>): Record<string, string> {
  const value = readOrganizationListContext(query)
  return {
    page: String(value.page),
    page_size: String(value.page_size),
  }
}

export interface OrganizationRow {
  id?: number
  name?: string
  seat_limit?: number
  status?: number
  created_at?: string
  updated_at?: string
  [key: string]: unknown
}

export function normalizeOrganizationRow (row: unknown): OrganizationRow | null {
  if (!row || typeof row !== 'object') return null
  const record = row as Record<string, unknown>
  const id = parseOrgId(record.id)
  const seatLimit = parseOrganizationSeatLimit(record.seat_limit)
  const status = record.status === ORGANIZATION_STATUS_ENABLED || record.status === ORGANIZATION_STATUS_DISABLED
    ? record.status
    : undefined
  return {
    ...record,
    id: id ?? undefined,
    name: typeof record.name === 'string' ? record.name : '',
    seat_limit: seatLimit ?? undefined,
    status,
    created_at: typeof record.created_at === 'string' ? record.created_at : '',
    updated_at: typeof record.updated_at === 'string' ? record.updated_at : '',
  }
}

export function normalizeOrganizationRows (rows: unknown): OrganizationRow[] {
  if (!Array.isArray(rows)) return []
  return rows
    .map(row => normalizeOrganizationRow(row))
    .filter((row): row is OrganizationRow => row !== null)
}

export function normalizeOrganizationName (value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

export function organizationNameErrorKey (value: unknown): string {
  const name = normalizeOrganizationName(value)
  if (!name) return 'OrganizationsNameRequired'
  if ([...name].length > ORGANIZATION_NAME_MAX_LENGTH) return 'OrganizationsNameTooLong'
  return ''
}

export function parseOrganizationSeatLimit (value: unknown): number | null {
  if (typeof value === 'number') {
    return Number.isSafeInteger(value) && value >= 0 ? value : null
  }
  if (typeof value !== 'string') return null
  const trimmed = value.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const parsed = Number(trimmed)
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null
}

export function organizationSeatLimitErrorKey (value: unknown): string {
  return parseOrganizationSeatLimit(value) === null ? 'OrganizationsSeatLimitInvalid' : ''
}

export interface OrganizationFormState {
  name: string
  seat_limit: string
}

export function createDefaultOrganizationForm (): OrganizationFormState {
  return { name: '', seat_limit: '0' }
}

export interface OrganizationCreatePayload {
  name: string
  seat_limit: number
}

export function buildOrganizationCreatePayload (form: OrganizationFormState): OrganizationCreatePayload | null {
  if (organizationNameErrorKey(form.name) || organizationSeatLimitErrorKey(form.seat_limit)) return null
  const seatLimit = parseOrganizationSeatLimit(form.seat_limit)
  if (seatLimit === null) return null
  return {
    name: normalizeOrganizationName(form.name),
    seat_limit: seatLimit,
  }
}

export interface OrganizationUpdateBaseline {
  name: string
  seat_limit: number
}

export interface OrganizationUpdatePayload {
  id: number
  name?: string
  seat_limit?: number
}

// Update sends only changed editable fields; status is never part of this
// payload and omitted fields keep their stored values on the server.
export function buildOrganizationUpdatePayload (
  id: unknown,
  baseline: OrganizationUpdateBaseline,
  form: OrganizationFormState,
): OrganizationUpdatePayload | null {
  const organizationId = parseOrgId(id)
  if (organizationId === null) return null
  if (organizationNameErrorKey(form.name) || organizationSeatLimitErrorKey(form.seat_limit)) return null
  const name = normalizeOrganizationName(form.name)
  const seatLimit = parseOrganizationSeatLimit(form.seat_limit)
  const baselineSeatLimit = parseOrganizationSeatLimit(baseline?.seat_limit)
  if (seatLimit === null || baselineSeatLimit === null) return null
  const baselineName = normalizeOrganizationName(baseline?.name)
  const payload: OrganizationUpdatePayload = { id: organizationId }
  let changed = false
  if (name !== baselineName) {
    payload.name = name
    changed = true
  }
  if (seatLimit !== baselineSeatLimit) {
    payload.seat_limit = seatLimit
    changed = true
  }
  return changed ? payload : null
}

export function organizationRowId (value: unknown): number | null {
  if (!value || typeof value !== 'object') return null
  return parseOrgId((value as { id?: unknown }).id)
}

export function organizationRowIdLabel (value: unknown): string {
  const id = parseOrgId(value)
  return id === null ? '—' : `#${id}`
}

export function organizationSeatLimitText (value: unknown, t: (key: string) => string): string {
  const seatLimit = parseOrganizationSeatLimit(value)
  if (seatLimit === null) return '—'
  return seatLimit === 0 ? t('OrganizationsUnlimited') : String(seatLimit)
}

export function organizationStatusLabelKey (status: unknown): string {
  return status === ORGANIZATION_STATUS_ENABLED ? 'OrganizationsStatusEnabled' : 'OrganizationsStatusDisabled'
}

export function organizationStatusTagType (status: unknown): 'success' | 'info' {
  return status === ORGANIZATION_STATUS_ENABLED ? 'success' : 'info'
}

export type OrganizationRowActionId = 'edit' | 'disable' | 'enable' | 'delete'

export const ORGANIZATION_ACTION_LABEL_KEYS: Record<OrganizationRowActionId, string> = {
  edit: 'Edit',
  disable: 'OrganizationsDisableAction',
  enable: 'OrganizationsEnableAction',
  delete: 'Delete',
}

export function organizationRowActionIds (row: { status?: unknown } | null | undefined): OrganizationRowActionId[] {
  const actions: OrganizationRowActionId[] = ['edit']
  if (!row || typeof row !== 'object') return actions
  if (row.status === ORGANIZATION_STATUS_ENABLED) actions.push('disable')
  if (row.status === ORGANIZATION_STATUS_DISABLED) {
    actions.push('enable')
    actions.push('delete')
  }
  return actions
}

export function organizationDeleteNameMatches (name: unknown, confirmation: unknown): boolean {
  const target = typeof name === 'string' ? name.trim() : ''
  const typed = typeof confirmation === 'string' ? confirmation.trim() : ''
  return target.length > 0 && typed === target
}

export function organizationResponseMatches (data: unknown, id: unknown): data is Organization {
  const expected = parseOrgId(id)
  if (expected === null || !data || typeof data !== 'object') return false
  return parseOrgId((data as { id?: unknown }).id) === expected
}

export const ORGANIZATION_MANAGEMENT_FALLBACK = 'OrganizationsRequestFailed'

const errorRecord = (value: unknown): Record<string, unknown> =>
  typeof value === 'object' && value !== null ? value as Record<string, unknown> : {}

const errorMessages = (error: unknown): string => {
  const record = errorRecord(error)
  const data = errorRecord(errorRecord(record.response).data)
  const nested = errorRecord(data.data)
  return [record.message, data.message, nested.message]
    .filter((value): value is string => typeof value === 'string' && value.trim() !== '')
    .join(' ')
    .toLowerCase()
}

export function organizationManagementErrorKey (error: unknown): string {
  const code = orgErrorCode(error)
  const message = errorMessages(error)
  if (code === 101) {
    // Organization delete sentinels are fixed English API strings; only ItemNotFound is localized.
    if (/organization is not empty/.test(message)) return 'OrgErrorOrganizationNotEmpty'
    if (/default organization cannot be deleted/.test(message)) {
      return 'OrgErrorOrganizationDefault'
    }
    if (/organization must be disabled before deletion/.test(message)) {
      return 'OrgErrorOrganizationDisabledFirst'
    }
    if (/organization name is required/.test(message)) return 'OrganizationsNameRequired'
    if (/organization name must be at most 128 characters/.test(message)) return 'OrganizationsNameTooLong'
    if (/seat_limit must not be negative/.test(message)) return 'OrganizationsSeatLimitInvalid'
    if (/no organization fields to update/.test(message)) return 'OrganizationsNoChanges'
    if (/organization status must be 0 or 1/.test(message)) return ORGANIZATION_MANAGEMENT_FALLBACK
    if (/organization id is required|item[\s_-]*not[\s_-]*found|данные не найдены|数据不存在/.test(message)) {
      return 'OrganizationsNotFound'
    }
    return ORGANIZATION_MANAGEMENT_FALLBACK
  }
  if (code === 403) return 'OrganizationsPermissionDenied'
  if (code === 404) return 'OrganizationsNotFound'
  return ORGANIZATION_MANAGEMENT_FALLBACK
}

export function isOrganizationNotFoundError (error: unknown): boolean {
  return orgErrorCode(error) === 404 || organizationManagementErrorKey(error) === 'OrganizationsNotFound'
}
