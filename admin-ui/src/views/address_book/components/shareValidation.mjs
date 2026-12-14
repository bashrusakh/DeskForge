// The API requires a nonempty password. Do not trim or normalize secrets.
export const sharePasswordRequired = password => typeof password !== 'string' || password.length === 0

export function confirmedShareToken(response) {
  const token = response?.data?.share_token
  return response?.code === 0 && typeof token === 'string' && token.trim() ? token : null
}
