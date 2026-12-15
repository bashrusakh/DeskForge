export const toWebClientLink = (row) => {
  window.open(`${window.location.origin}/webclient/#/${row.id}`)
}

export function getV2ShareUrl (token) {
  return `${window.location.origin}/webclient/#/?share_token=${token}`
}
