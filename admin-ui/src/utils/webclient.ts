export interface WebClientTarget {
  id: number | string
}

export const toWebClientLink = (row: WebClientTarget): void => {
  window.open(`${window.location.origin}/webclient/#/${row.id}`)
}

export function getV2ShareUrl (token: string): string {
  return `${window.location.origin}/webclient/#/?share_token=${token}`
}
