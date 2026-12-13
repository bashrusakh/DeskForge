// Keep the confirmed status unchanged until the backend accepts the update.
export async function requestStatusChange(row, next, pending, update) {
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
export function isValidAccountPassword(value) {
  if (typeof value !== 'string') return false
  const length = Array.from(value).length
  return length >= 4 && length <= 32 && new TextEncoder().encode(value).length <= 72
}

// Fail closed if identity has not been loaded; never compare mutable usernames.
export function canManageAccount(row, currentId) {
  return Number.isSafeInteger(currentId) && currentId > 0 &&
    Number.isSafeInteger(row?.id) && row.id > 0 && row.id !== currentId
}

// Only the creation request carries a local password. Never send the confirmation
// field or an old password after the administrator chooses passwordless provisioning.
export function buildCreateAccountPayload(form) {
  const { password, confirmPassword, withoutLocalPassword, ...account } = form
  if (withoutLocalPassword === true) return account
  if (!isValidAccountPassword(password) || password !== confirmPassword) return null
  return { ...account, password }
}
