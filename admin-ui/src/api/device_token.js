import request from '@/utils/request'

/**
 * @typedef {Object} DeviceToken
 * @property {number} id
 * @property {string} name
 * @property {string} scopes - canonical comma-separated scope list
 * @property {number} created_by_user_id
 * @property {number} expires_at - Unix seconds, 0 for no expiry
 * @property {number} revoked_at - Unix seconds, 0 while active
 * @property {number} last_used_at - Unix seconds, 0 when never used
 */

/**
 * @typedef {Object} DeviceTokenCreated
 * @property {DeviceToken} token
 * @property {string} secret - plaintext secret, returned exactly once
 */

/** @param {{page?:number, page_size?:number}} params */
export function list (params) {
  return request({ url: '/device_token/list', params })
}

/**
 * The response carries the only copy of the secret; it is never stored.
 * @param {{name:string, scopes:string[], expires_at:number}} data
 * @returns {Promise<{code:number, data:DeviceTokenCreated}>}
 */
export function create (data) {
  return request({ url: '/device_token/create', method: 'post', data })
}

/** @param {number} id */
export function revoke (id) {
  return request({ url: '/device_token/revoke', method: 'post', data: { id } })
}
