// Explicit fields: do not persist or compare unrelated server-owned fields.
const editableFields = ['username', 'email', 'nickname', 'remark', 'group_id', 'is_admin', 'password', 'confirmPassword', 'withoutLocalPassword']
export type AccountForm = Record<string, unknown>
export const accountFormSnapshot = (form: AccountForm): string => JSON.stringify(editableFields.map(key => form[key] ?? null))

const positive = (value: unknown, fallback: number): number => {
  if (typeof value !== 'string' && typeof value !== 'number') return fallback
  const n = Number(value)
  return Number.isSafeInteger(n) && n > 0 ? n : fallback
}
const allowedSort = new Set(['username', 'nickname', 'created_at'])

export interface UserListContext {
  page: number
  page_size: number
  username: string
  sort_by: string
  sort_order: 'asc' | 'desc'
}

export function readUserListContext (query: Record<string, unknown> = {}): UserListContext {
  const size = positive(query.page_size, 10)
  const sortBy = query.sort_by
  return {
    page: positive(query.page, 1),
    page_size: [10, 20, 50, 100].includes(size) ? size : 10,
    username: typeof query.username === 'string' ? query.username : '',
    sort_by: typeof sortBy === 'string' && allowedSort.has(sortBy) ? sortBy : 'username',
    sort_order: query.sort_order === 'desc' ? 'desc' : 'asc',
  }
}

export function userListRouteQuery (query: Record<string, unknown>): Record<string, string> {
  const value = readUserListContext(query)
  return {
    page: String(value.page),
    page_size: String(value.page_size),
    username: value.username,
    sort_by: value.sort_by,
    sort_order: value.sort_order,
  }
}
