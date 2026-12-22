export interface FilterField {
  key: string
  resetValue?: unknown
}

export type FilterQuery = Record<string, unknown>

// Only declared controls are filters; never clear pagination or fixed scope.
const isActive = (value: unknown): boolean => value !== null && value !== undefined && value !== '' &&
  (!Array.isArray(value) || value.length > 0)

export function countActiveFilters (query: FilterQuery, fields: FilterField[]): number {
  return fields.filter(field => isActive(query[field.key])).length
}

export function resetDeclaredFilters (query: FilterQuery, fields: FilterField[]): void {
  for (const field of fields) {
    query[field.key] = Object.hasOwn(field, 'resetValue') ? field.resetValue : null
  }
}
