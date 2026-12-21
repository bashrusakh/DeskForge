export interface ShareTokenResponse {
  code?: number
  data?: unknown
}

// The API requires a nonempty password. Do not trim or normalize secrets.
export const sharePasswordRequired = (password: unknown): boolean => typeof password !== 'string' || password.length === 0

export function confirmedShareToken (response: ShareTokenResponse | null | undefined): string | null {
  const data = response?.data
  const token = typeof data === 'object' && data !== null ? (data as { share_token?: unknown }).share_token : undefined
  return response?.code === 0 && typeof token === 'string' && token.trim() ? token : null
}
