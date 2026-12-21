import request from '@/utils/request'

/**
 * @typedef {Object} AccessPolicy
 * @property {string} unassigned - any, logged_in, admin_only or '' when unset
 * @property {boolean} switch_bypass - read-only in the admin UI
 * @property {boolean} require_deployment
 * @property {boolean} configured - false while unassigned is empty or unknown
 */

/**
 * @typedef {Object} AccessReport
 * @property {boolean} must_login - live HBBS MUST_LOGIN value
 * @property {string} unassigned - stored mode or the would-be initialization mode
 * @property {boolean} configured
 * @property {{total:number, assigned_verified:number, assigned_unverified:number,
 *   group_assigned:number, unassigned:number, hbbs_disabled:number}} counts
 * @property {{list:Array<Object>, page:number, page_size:number, total:number}} unverified
 */

/** @returns {Promise<{code:number, data:AccessPolicy}>} */
export function policy () {
  return request({ url: '/access/policy' })
}

/** @param {{unassigned:string, require_deployment:boolean}} data */
export function updatePolicy (data) {
  return request({ url: '/access/policy', method: 'post', data })
}

/** @param {{page?:number, page_size?:number, from_group_id?:number, to_group_id?:number}} params */
export function userGroupRuleList (params) {
  return request({ url: '/access/user_group_rule/list', params })
}

/** @param {{from_group_id:number, to_group_id:number}} data */
export function userGroupRuleCreate (data) {
  return request({ url: '/access/user_group_rule/create', method: 'post', data })
}

/** @param {number} id */
export function userGroupRuleDelete (id) {
  return request({ url: '/access/user_group_rule/delete', method: 'post', data: { id } })
}

/** @param {{page?:number, page_size?:number, device_group_id?:number, grantee_type?:string, grantee_id?:number}} params */
export function deviceGroupGrantList (params) {
  return request({ url: '/access/device_group_grant/list', params })
}

/** @param {{device_group_id:number, grantee_type:'user'|'group', grantee_id:number}} data */
export function deviceGroupGrantCreate (data) {
  return request({ url: '/access/device_group_grant/create', method: 'post', data })
}

/** @param {number} id */
export function deviceGroupGrantDelete (id) {
  return request({ url: '/access/device_group_grant/delete', method: 'post', data: { id } })
}

/**
 * The HBBS MUST_LOGIN read can fail with HTTP 503; the caller must render an
 * error state, never a zero-filled report.
 * @param {{page?:number, page_size?:number}} params
 * @returns {Promise<{code:number, data:AccessReport}>}
 */
export function report (params) {
  return request({ url: '/access/report', params, useServerErrorMessage: true })
}
