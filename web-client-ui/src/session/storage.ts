// localStorage access for UI setup paths. Privacy modes and blocked-storage
// contexts throw on access (or on read), and a component must still mount:
// callers get a null/false result instead of an exception.

export function readLocalStorage(key: string): string | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage.getItem(key) : null
  } catch {
    return null
  }
}

export function writeLocalStorage(key: string, value: string): boolean {
  try {
    if (typeof localStorage === 'undefined') return false
    localStorage.setItem(key, value)
    return true
  } catch {
    return false
  }
}
