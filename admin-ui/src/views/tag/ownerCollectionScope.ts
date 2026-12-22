export interface ResettableLoader {
  (): Promise<unknown>
  reset: () => void
}

export type CollectionQuery = Record<string, unknown>
export type CollectionOwner = number | string | null | undefined

// Each owner selector controls only its own collection field and directory.
export function loadOwnerCollections (query: CollectionQuery, load: ResettableLoader, owner: CollectionOwner): Promise<unknown> | void {
  query.user_id = owner || null
  query.page = 1
  if (!owner) {
    load.reset()
    return
  }
  return load()
}

export function changeCollectionOwner (
  model: Record<string, unknown>,
  query: CollectionQuery,
  load: ResettableLoader,
  owner: CollectionOwner,
  resetValue: unknown,
): Promise<unknown> | void {
  model.collection_id = resetValue
  return loadOwnerCollections(query, load, owner)
}
