// Only declared controls are filters; never clear pagination or fixed scope.
const isActive = value => value !== null && value !== undefined && value !== '' &&
  (!Array.isArray(value) || value.length > 0)

export function countActiveFilters(query, fields) {
  return fields.filter(field => isActive(query[field.key])).length
}

export function resetDeclaredFilters(query, fields) {
  for (const field of fields) {
    query[field.key] = Object.hasOwn(field, 'resetValue') ? field.resetValue : null
  }
}
