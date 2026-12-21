export interface ShareTokenResponse {
  code?: number
  data?: { share_token?: unknown } | null
}

// The API requires a nonempty password. Do not trim or normalize secrets.
export const sharePasswordRequired = (password: unknown): boolean => typeof password !== 'string' || password.length === 0

export function confirmedShareToken (response: ShareTokenResponse | null | undefined): string | null {
  const token = response?.data?.share_token
  return response?.code === 0 && typeof token === 'string' && token.trim() ? token : null
}
