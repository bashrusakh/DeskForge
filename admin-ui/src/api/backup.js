import request from '@/utils/request'

// The backup page renders one scoped status for every outcome, so the shared
// interceptor toast is suppressed. A 403 here means a recent full login is
// required, not that the session is invalid: the page explains it inline and
// must not be reloaded to the login screen.
//
// No request timeout: the archive can hold every upload and build artifact,
// and a healthy export of a large deployment easily outlives the default.
const backupRequest = config => request({
  responseType: 'blob',
  skipErrorMessage: true,
  skipAuthRedirect: true,
  timeout: 0,
  ...config,
})

export function download () {
  return backupRequest({ url: '/backup', method: 'get' })
}

export function downloadEncrypted (password) {
  return backupRequest({ url: '/backup', method: 'post', data: { password } })
}
