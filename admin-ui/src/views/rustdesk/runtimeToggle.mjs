export function runtimeToggleState() {
  return { option: null, confirmed: null, loading: false, saving: false, error: false }
}

export function parseRuntimeToggle(response, name) {
  if (response?.code !== 0 || typeof response.data !== 'string') return null
  const value = response.data.trim()
  if (value === name + ': true') return 'Y'
  if (value === name + ': false') return 'N'
  return null
}

// Serialize reads/writes. A capability change invalidates in-flight results.
export function createRuntimeToggle(state, send, command, name, target) {
  let available = false
  let generation = 0
  const busy = () => state.loading || state.saving
  const unknown = () => { state.option = null; state.confirmed = null }
  const read = async () => parseRuntimeToggle(await send({ cmd: command, target }), name)

  async function refresh() {
    if (!available || busy()) return false
    const current = generation
    state.loading = true
    state.error = false
    // Keep the last known state mounted while an explicit refresh is pending.
    // It remains non-editable; an unsuccessful read invalidates it.
    try {
      const value = await read()
      if (current !== generation) return false
      if (value === null) throw new Error('Invalid runtime setting response')
      state.option = state.confirmed = value
      return true
    } catch {
      if (current === generation) {
        unknown()
        state.error = true
      }
      return false
    } finally {
      state.loading = false
      if (current !== generation && available) refresh()
    }
  }

  async function save() {
    const option = state.option
    if (!available || busy() || !['Y', 'N'].includes(option) || state.confirmed === null || option === state.confirmed) return false
    const current = generation
    state.saving = true
    state.error = false
    try {
      const result = await send({ cmd: command, target, option })
      if (current !== generation) return false
      if (result?.code !== 0) throw new Error('Runtime setting update failed')
      const actual = await read()
      if (current !== generation) return false
      state.option = state.confirmed = actual
      state.error = actual !== option
      return !state.error
    } catch {
      if (current === generation) {
        unknown()
        state.error = true
      }
      return false
    } finally {
      state.saving = false
      if (current !== generation && available) refresh()
    }
  }

  function setAvailable(value) {
    if (available === value) return
    available = value
    generation++
    unknown()
    state.error = false
    if (available && !busy()) return refresh()
  }
  return { refresh, save, setAvailable }
}
