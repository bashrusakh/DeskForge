export interface CollectionForm {
  id: number
  name: string
  user_id?: number | null
}

export function createCollectionForm (scope: string, row: { id?: number; name?: string; user_id?: number | null } = {}): CollectionForm {
  const form: CollectionForm = { id: row.id ?? 0, name: row.name ?? '' }
  if (scope === 'admin') form.user_id = row.user_id ?? null
  return form
}
