const TokenKey = 'access_token'
const OidcCode = 'oidc_code'
const OidcCodeExpiry = 'oidc_code_expiry';
const OidcRedirect = 'oidc_redirect';

export function getToken (): string | null {
  return localStorage.getItem(TokenKey)
}

export function setToken (token: string) {
  return localStorage.setItem(TokenKey, token)
}

export function removeToken () {
  return localStorage.removeItem(TokenKey)
}

// 设置 code，并存储当前时间戳（单位：毫秒）
export function setCode(code: string) {
  const now = Date.now(); // 当前时间戳（毫秒）
  const expiry = now + 60 * 1000; // 60 秒后过期

  localStorage.setItem(OidcCode, code); // 存储 code
  localStorage.setItem(OidcCodeExpiry, String(expiry)); // 存储过期时间戳
}

// 获取 code，如果已过期则删除并返回 null
export function getCode (): string | null {
  const expiry = localStorage.getItem(OidcCodeExpiry); // 获取过期时间戳
  const now = Date.now(); // 当前时间戳

  if (expiry && now > parseInt(expiry)) {
    // 如果已过期，删除 code 和过期时间
    removeCode();
    return null;
  }
  return localStorage.getItem(OidcCode); // 返回 code（如果未过期）
}

// 删除 code 和过期时间
export function removeCode() {
  localStorage.removeItem(OidcCode);
  localStorage.removeItem(OidcCodeExpiry);
}

export function setOidcRedirect (redirect: string) {
  localStorage.setItem(OidcRedirect, redirect)
}

export function getOidcRedirect (): string | null {
  return localStorage.getItem(OidcRedirect)
}

export function consumeOidcRedirect (): string | null {
  const value = localStorage.getItem(OidcRedirect)
  localStorage.removeItem(OidcRedirect)
  return value
}

export function removeOidcRedirect () {
  localStorage.removeItem(OidcRedirect)
}
