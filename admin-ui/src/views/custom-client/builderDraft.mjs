// Parse before mutating live controls. Do not copy unknown fields or log
// parser messages: custom_json may contain a permanent password.
export function preparePresetDraft(preset, defaults, fields, recordFields) {
  if (!preset || !Number.isSafeInteger(preset.id) || preset.id <= 0) throw Error('Invalid preset')
  const cfg = JSON.parse(preset.custom_json || '{}')
  if (!cfg || typeof cfg !== 'object' || Array.isArray(cfg)) throw Error('Invalid preset object')
  const values = { ...defaults }
  const explicitFields = []
  for (const key of fields) {
    if (!Object.hasOwn(cfg, key) || cfg[key] === undefined) continue
    // Do not guess server format rules. Reject only non-scalar structures
    // which cannot be represented by the existing form controls.
    if (cfg[key] !== null && !['string','number','boolean'].includes(typeof cfg[key])) throw Error('Invalid preset field structure')
    values[key] = cfg[key]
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

export function builderDraftSnapshot(form, fields, presetId, clearIntent) {
  return { values: Object.fromEntries(fields.map(key => [key, form[key]])), presetId: presetId || null, clearIntent: !!clearIntent }
}

export function builderDraftEqual(a, b) {
  return a.presetId === b.presetId && a.clearIntent === b.clearIntent &&
    Object.keys(a.values).length === Object.keys(b.values).length &&
    Object.keys(a.values).every(key => Object.hasOwn(b.values, key) && a.values[key] === b.values[key])
}
