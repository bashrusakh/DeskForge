// Explicit fields: do not persist or compare unrelated server-owned fields.
const editableFields = ['username', 'email', 'nickname', 'remark', 'group_id', 'is_admin', 'password', 'confirmPassword', 'withoutLocalPassword']
export const accountFormSnapshot = form => JSON.stringify(editableFields.map(key => form[key] ?? null))

const positive = (value, fallback) => {
  if (typeof value !== 'string' && typeof value !== 'number') return fallback
  const n = Number(value)
  return Number.isSafeInteger(n) && n > 0 ? n : fallback
}
const allowedSort = new Set(['username', 'nickname', 'created_at'])
export function readUserListContext(query = {}) {
  const size = positive(query.page_size, 10)
  return {
    page: positive(query.page, 1),
    page_size: [10,20,50,100].includes(size) ? size : 10,
    username: typeof query.username === 'string' ? query.username : '',
    sort_by: allowedSort.has(query.sort_by) ? query.sort_by : 'username',
    sort_order: query.sort_order === 'desc' ? 'desc' : 'asc',
  }
}

export function userListRouteQuery(query) {
  const value = readUserListContext(query)
  return {
    page: String(value.page),
    page_size: String(value.page_size),
    username: value.username,
    sort_by: value.sort_by,
    sort_order: value.sort_order,
  }
}
