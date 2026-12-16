// Each owner selector controls only its own collection field and directory.
export function loadOwnerCollections(query, load, owner) {
  query.user_id = owner || null
  query.page = 1
  if (!owner) {
    load.reset()
    return
  }
  return load()
}

export function changeCollectionOwner(model, query, load, owner, resetValue) {
  model.collection_id = resetValue
  return loadOwnerCollections(query, load, owner)
}
