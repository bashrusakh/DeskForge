// Keep the confirmed status unchanged until the backend accepts the update.
export async function requestStatusChange(row, next, pending, update) {
  if (pending.has(row.id) || next === row.status) return false
  pending.add(row.id)
  try {
    const response = await update({ ...row, status: next })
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
