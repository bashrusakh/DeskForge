// Query parameters must be whole IDs, not parseInt prefixes or arrays.
function integerId(value, minimum) {
  if (typeof value !== 'number' && (typeof value !== 'string' || !/^\d+$/.test(value))) return null
  const n = Number(value)
  return Number.isSafeInteger(n) && n >= minimum ? n : null
}
export const ownerId = value => integerId(value, 1)
export const collectionId = value => integerId(value, 0)

// Clearing a parent must also invalidate the already in-flight request.
export function reloadScopedOptions(load, eligible) {
  return eligible ? load() : load.reset()
}

export function directoryIssue(...states) {
  if (states.some(state => state.error)) return 'FailedToLoad'
  if (states.some(state => state.loading)) return 'TableLoading'
  return null
}
