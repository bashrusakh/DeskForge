import request from '@/utils/request'

// Commercial activation API. Every endpoint is admin-only; the status payload
// is secret-free (no artifact, signature or public keys).
export function status () {
  return request({ url: '/license/status', skipErrorMessage: true, useServerErrorMessage: true })
}

export function importLicense (artifact) {
  return request({
    url: '/license/import',
    method: 'post',
    data: { artifact },
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })
}

export function updateProfile (profile, confirm = false) {
  return request({
    url: '/license/profile',
    method: 'post',
    data: { profile, confirm },
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })
}

export function revokeLicense () {
  return request({
    url: '/license/revoke',
    method: 'post',
    data: { confirm: true },
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })
}

// Lowers the persisted clock watermark after a forward clock error. The UI
// asks for confirmation first; the license itself is never changed.
export function resetClock () {
  return request({
    url: '/license/reset-clock',
    method: 'post',
    data: { confirm: true },
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })
}
