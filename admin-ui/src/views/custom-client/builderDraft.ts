export interface PresetRecord {
  id?: unknown
  custom_json?: unknown
  [key: string]: unknown
}

export type FormValues = Record<string, unknown>

export interface BuilderDraft {
  values: FormValues
  presetId: number | null
  clearIntent: boolean
}

// Parse before mutating live controls. Do not copy unknown fields or log
// parser messages: custom_json may contain a permanent password.
export function preparePresetDraft (
  preset: PresetRecord | null | undefined,
  defaults: FormValues,
  fields: string[],
  recordFields: string[],
): { values: FormValues; explicitFields: string[] } {
  const presetId = preset?.id
  if (!preset || !Number.isSafeInteger(presetId) || (presetId as number) <= 0) throw Error('Invalid preset')
  const cfg: unknown = JSON.parse((preset.custom_json || '{}') as string)
  if (!cfg || typeof cfg !== 'object' || Array.isArray(cfg)) throw Error('Invalid preset object')
  const record = cfg as Record<string, unknown>
  const values = { ...defaults }
  const explicitFields: string[] = []
  for (const key of fields) {
    if (!Object.hasOwn(record, key) || record[key] === undefined) continue
    // Do not guess server format rules. Reject only non-scalar structures
    // which cannot be represented by the existing form controls.
    if (record[key] !== null && !['string', 'number', 'boolean'].includes(typeof record[key])) throw Error('Invalid preset field structure')
    values[key] = record[key]
    explicitFields.push(key)
  }
  for (const key of recordFields) {
    if (!Object.hasOwn(preset, key)) continue
    if (preset[key] != null && typeof preset[key] !== 'string') throw Error('Invalid preset record structure')
    values[key] = preset[key] ?? ''
    explicitFields.push(key)
  }
  return { values, explicitFields }
}

export function builderDraftSnapshot (form: FormValues, fields: string[], presetId: number | null | undefined, clearIntent: unknown): BuilderDraft {
  return { values: Object.fromEntries(fields.map(key => [key, form[key]])), presetId: presetId || null, clearIntent: !!clearIntent }
}

export function builderDraftEqual (a: BuilderDraft, b: BuilderDraft): boolean {
  return a.presetId === b.presetId && a.clearIntent === b.clearIntent &&
    Object.keys(a.values).length === Object.keys(b.values).length &&
    Object.keys(a.values).every(key => Object.hasOwn(b.values, key) && a.values[key] === b.values[key])
}
