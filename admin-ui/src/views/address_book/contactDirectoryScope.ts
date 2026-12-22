export interface ResettableLoader {
  (): Promise<unknown>
  reset: () => void
}

// Query parameters must be whole IDs, not parseInt prefixes or arrays.
function integerId (value: unknown, minimum: number): number | null {
  if (typeof value !== 'number' && (typeof value !== 'string' || !/^\d+$/.test(value))) return null
  const n = Number(value)
  return Number.isSafeInteger(n) && n >= minimum ? n : null
}
export const ownerId = (value: unknown): number | null => integerId(value, 1)
export const collectionId = (value: unknown): number | null => integerId(value, 0)

// Clearing a parent must also invalidate the already in-flight request.
export function reloadScopedOptions (load: ResettableLoader, eligible: boolean): Promise<unknown> | void {
  return eligible ? load() : load.reset()
}

export interface DirectoryState {
  error?: boolean
  loading?: boolean
}

export function directoryIssue (...states: DirectoryState[]): string | null {
  if (states.some(state => state.error)) return 'FailedToLoad'
  if (states.some(state => state.loading)) return 'TableLoading'
  return null
}
