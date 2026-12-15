// Account login for the Vue web client, ported from the legacy Dart-page
// adapter (api/resources/web/auth.js). The server owns challenge validation
// and token issuance; codes and challenge secrets stay in memory and are
// never logged or persisted.

// API origin discovery shared by the session facade, account login and the
// hash bootstrap. The Dart page receives it through ConfigJs as the
// localStorage "api-server" option (see ljw.js); empty means same origin.
export function apiBase(): string {
  try {
    return localStorage.getItem('api-server') || ''
  } catch {
    return ''
  }
}

export interface AccountUser {
  name?: string
  email?: string
  is_admin?: boolean | null
  status?: number
  [key: string]: any
}

export interface AccountSession {
  token: string
  user: AccountUser
  raw: any
}

export type LoginResult =
  | { kind: 'session'; session: AccountSession }
  | { kind: 'challenge'; secret: string }
  | { kind: 'error'; message: string; retryable: boolean }

export type VerifyResult =
  | { kind: 'session'; session: AccountSession }
  | { kind: 'error'; message: string; retryable: boolean; mfaError?: 'blocked' | 'expired' }

export interface StorageLike {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

export interface AccountLoginDeps {
  fetch?: typeof fetch
  storage?: StorageLike
  apiBase?: () => string
  // Called after a session is persisted; the default refreshes peers and the
  // rendezvous server config without reloading the page.
  refreshServerConf?: (token: string, apiBase: string) => void
}

const INVALID_RESPONSE = 'Invalid login response.'
const LOGIN_FAILED = 'Login failed. Check your connection and try again.'
const VERIFY_FAILED = 'Verification failed. Try another code, or cancel and sign in again.'
const TERMINAL_MESSAGES: Record<'blocked' | 'expired', string> = {
  blocked: 'Too many verification attempts. Wait for the lockout to end and sign in again.',
  expired: 'Verification expired. Cancel and sign in again.',
}

// Opaque first-factor challenge, kept in module memory only.
let pendingSecret = ''

export function clearChallenge(): void {
  pendingSecret = ''
}

function browserStorage(): StorageLike {
  return {
    getItem(key) {
      try {
        return localStorage.getItem(key)
      } catch {
        return null
      }
    },
    setItem(key, value) {
      try {
        localStorage.setItem(key, value)
      } catch {
        // Private mode or quota: the in-memory session still works.
      }
    },
    removeItem(key) {
      try {
        localStorage.removeItem(key)
      } catch {
        // Nothing to clear if storage is unavailable.
      }
    },
  }
}

function readSession(body: any): AccountSession | null {
  if (!body || body.type !== 'access_token') return null
  if (typeof body.access_token !== 'string' || !body.access_token) return null
  if (!body.user || typeof body.user !== 'object' || Array.isArray(body.user)) return null
  return { token: body.access_token, user: body.user, raw: body }
}

function readChallenge(body: any): string | null {
  if (!body || body.type !== 'email_check' || body.tfa_type !== 'tfa_check') return null
  if (typeof body.secret !== 'string' || !/^[a-f0-9]{64}$/.test(body.secret)) return null
  // The server serializes an empty access_token on challenges; only a real
  // token must be rejected (same check as auth.js).
  if (body.access_token) return null
  return body.secret
}

// First-factor classification, matching auth.js completeLogin().
export function classifyLoginResponse(body: any): LoginResult {
  if (typeof body?.error === 'string' && body.error) {
    return { kind: 'error', message: body.error, retryable: true }
  }
  const session = readSession(body)
  if (session) return { kind: 'session', session }
  const secret = readChallenge(body)
  if (secret) return { kind: 'challenge', secret }
  return { kind: 'error', message: INVALID_RESPONSE, retryable: true }
}

// Second-factor classification: 400 + mfa_error is terminal, anything else
// non-OK or malformed is retryable (login.go maps blocked/expired this way).
export function classifyVerifyResponse(status: number, body: any): VerifyResult {
  if (status < 200 || status >= 300) {
    const raw = body?.mfa_error
    const mfaError: 'blocked' | 'expired' | undefined =
      raw === 'blocked' || raw === 'expired' ? raw : undefined
    if (status === 400 && mfaError) {
      return {
        kind: 'error',
        message: TERMINAL_MESSAGES[mfaError],
        retryable: false,
        mfaError,
      }
    }
    return { kind: 'error', message: VERIFY_FAILED, retryable: true }
  }
  const session = readSession(body)
  if (session) return { kind: 'session', session }
  return { kind: 'error', message: VERIFY_FAILED, retryable: true }
}

export function isValidCode(code: string): boolean {
  return /^(?:[0-9]{6}|[a-fA-F0-9]{32})$/.test(code.trim())
}

function endpoint(apiBase: string, path: string): string {
  const base = String(apiBase || '').replace(/\/+$/, '')
  if (!base) return path
  const url = new URL(base + path)
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) {
    throw new Error('Invalid API server')
  }
  return url.href
}

interface HttpResponse {
  status: number
  body: any
}

async function postJson(
  path: string,
  payload: any,
  deps: AccountLoginDeps,
  headers: Record<string, string> = {}
): Promise<HttpResponse> {
  const fetchImpl = deps.fetch ?? globalThis.fetch.bind(globalThis)
  const url = endpoint((deps.apiBase ?? apiBase)(), path)
  const controller = new AbortController()
  const timeout = setTimeout(() => controller.abort(), 20000)
  try {
    const response = await fetchImpl(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...headers },
      credentials: 'omit',
      cache: 'no-store',
      redirect: 'error',
      signal: controller.signal,
      body: payload === undefined ? undefined : JSON.stringify(payload),
    })
    let body: any = null
    try {
      body = await response.json()
    } catch {
      body = null
    }
    return { status: response.status, body }
  } finally {
    clearTimeout(timeout)
  }
}

function defaultRefreshServerConf(token: string, apiBase: string): void {
  // Imported lazily so the login module (and its node tests) do not pull the
  // core bundle; the alias resolves normally in Vite.
  void import('@core/server-conf')
    .then(({ fetchServerConf }) => fetchServerConf(token, apiBase, { reloadOnNewPeers: false }))
    .catch(() => {})
}

function persistSession(session: AccountSession, deps: AccountLoginDeps): void {
  const storage = deps.storage ?? browserStorage()
  storage.setItem('access_token', session.token)
  storage.setItem('user_info', JSON.stringify(session.user))
  const refresh = deps.refreshServerConf ?? defaultRefreshServerConf
  refresh(session.token, (deps.apiBase ?? apiBase)())
}

export async function login(
  username: string,
  password: string,
  deps: AccountLoginDeps = {}
): Promise<LoginResult> {
  let result: LoginResult
  try {
    const { body } = await postJson('/api/login', { username, password }, deps)
    result = classifyLoginResponse(body)
  } catch {
    return { kind: 'error', message: LOGIN_FAILED, retryable: true }
  }
  if (result.kind === 'challenge') {
    pendingSecret = result.secret
  } else if (result.kind === 'session') {
    pendingSecret = ''
    persistSession(result.session, deps)
  } else {
    // A failed first factor retires any challenge from an earlier attempt.
    pendingSecret = ''
  }
  return result
}

export async function verifyCode(
  code: string,
  deps: AccountLoginDeps = {}
): Promise<VerifyResult> {
  const value = code.trim()
  if (!isValidCode(value)) {
    return { kind: 'error', message: VERIFY_FAILED, retryable: true }
  }
  if (!pendingSecret) {
    return { kind: 'error', message: INVALID_RESPONSE, retryable: true }
  }
  let result: VerifyResult
  try {
    const { status, body } = await postJson(
      '/api/login',
      { type: 'email_code', tfaCode: value, secret: pendingSecret },
      deps
    )
    result = classifyVerifyResponse(status, body)
  } catch {
    return { kind: 'error', message: VERIFY_FAILED, retryable: true }
  }
  if (result.kind === 'session') {
    pendingSecret = ''
    persistSession(result.session, deps)
  } else if (!result.retryable) {
    pendingSecret = ''
  }
  return result
}

export async function logout(deps: AccountLoginDeps = {}): Promise<void> {
  const storage = deps.storage ?? browserStorage()
  const token = storage.getItem('access_token')
  try {
    if (token) {
      await postJson('/api/logout', undefined, deps, { Authorization: `Bearer ${token}` })
    }
  } catch {
    // Local session is cleared even when the server cannot be reached.
  } finally {
    storage.removeItem('access_token')
    storage.removeItem('user_info')
  }
}
