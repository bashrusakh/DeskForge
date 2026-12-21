export type RuntimeOption = 'Y' | 'N'

export interface RuntimeToggleState {
  option: RuntimeOption | null
  confirmed: RuntimeOption | null
  loading: boolean
  saving: boolean
  error: boolean
}

export interface RuntimeResponse {
  code?: number
  data?: unknown
}

export interface RuntimeSendPayload {
  cmd: string
  target: string
  option?: RuntimeOption
}

export type RuntimeSend = (payload: RuntimeSendPayload) => Promise<RuntimeResponse | null | undefined>

export interface RuntimeToggle {
  refresh: () => Promise<boolean>
  save: () => Promise<boolean>
  setAvailable: (value: boolean) => Promise<boolean> | void
}

export function runtimeToggleState (): RuntimeToggleState {
  return { option: null, confirmed: null, loading: false, saving: false, error: false }
}

export function parseRuntimeToggle (response: RuntimeResponse | null | undefined, name: string): RuntimeOption | null {
  if (response?.code !== 0 || typeof response.data !== 'string') return null
  const value = response.data.trim()
  if (value === name + ': true') return 'Y'
  if (value === name + ': false') return 'N'
  return null
}

// Serialize reads/writes. A capability change invalidates in-flight results.
export function createRuntimeToggle (state: RuntimeToggleState, send: RuntimeSend, command: string, name: string, target: string): RuntimeToggle {
  let available = false
  let generation = 0
  const busy = () => state.loading || state.saving
  const unknown = () => { state.option = null; state.confirmed = null }
  const read = async (): Promise<RuntimeOption | null> => parseRuntimeToggle(await send({ cmd: command, target }), name)

  async function refresh (): Promise<boolean> {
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

  async function save (): Promise<boolean> {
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

  function setAvailable (value: boolean): Promise<boolean> | void {
    if (available === value) return
    available = value
    generation++
    unknown()
    state.error = false
    if (available && !busy()) return refresh()
  }
  return { refresh, save, setAvailable }
}
