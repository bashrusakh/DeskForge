export function createCollectionForm(scope, row = {}) {
  const form = { id: row.id ?? 0, name: row.name ?? '' }
  if (scope === 'admin') form.user_id = row.user_id ?? null
  return form
}
