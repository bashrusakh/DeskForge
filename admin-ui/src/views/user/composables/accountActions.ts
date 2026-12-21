export interface AccountRow {
  id: number
  status?: unknown
  [key: string]: unknown
}

export type AccountForm = Record<string, unknown>

export interface StatusUpdate {
  id?: number
  status: unknown
}

export interface ApiEnvelope {
  code?: number
}

// Keep the confirmed status unchanged until the backend accepts the update.
export async function requestStatusChange (
  row: AccountRow,
  next: unknown,
  pending: Set<number>,
  update: (payload: StatusUpdate) => Promise<ApiEnvelope | null | undefined>,
): Promise<boolean> {
  if (pending.has(row.id) || next === row.status) return false
  pending.add(row.id)
  try {
    const response = await update({ id: row.id, status: next })
    return response?.code === 0
  } catch {
    return false // The shared request interceptor reports the error.
  } finally {
    pending.delete(row.id)
  }
}

// Match the current API's 4–32 character constraint and bcrypt's byte limit.
export function isValidAccountPassword (value: unknown): boolean {
  if (typeof value !== 'string') return false
  const length = Array.from(value).length
  return length >= 4 && length <= 32 && new TextEncoder().encode(value).length <= 72
}

// Fail closed if identity has not been loaded; never compare mutable usernames.
export function canManageAccount (row: unknown, currentId: number): boolean {
  const id = (row as AccountRow | null | undefined)?.id
  return typeof id === 'number' && Number.isSafeInteger(id) && currentId > 0 && id > 0 && id !== currentId
}

export interface AccountFormInput {
  password?: unknown
  confirmPassword?: unknown
  withoutLocalPassword?: unknown
  [key: string]: unknown
}

// Only the creation request carries a local password. Never send the confirmation
// field or an old password after the administrator chooses passwordless provisioning.
export function buildCreateAccountPayload (form: AccountFormInput): AccountForm | null {
  const { password, confirmPassword, withoutLocalPassword, ...account } = form
  if (withoutLocalPassword === true) return account
  if (!isValidAccountPassword(password) || password !== confirmPassword) return null
  return { ...account, password }
}
