import request from '@/utils/request'

export function list (params, options = {}) {
  return request({
    ...options,
    url: '/rustdesk/cmdList',
    params,
  })
}

export function create (data, options = {}) {
  return request({
    ...options,
    url: '/rustdesk/cmdCreate',
    method: 'post',
    data,
  })
}

export function update (data, options = {}) {
  return request({
    ...options,
    url: '/rustdesk/cmdUpdate',
    method: 'post',
    data,
  })
}

export function remove (data, options = {}) {
  return request({
    ...options,
    url: '/rustdesk/cmdDelete',
    method: 'post',
    data,
  })
}

export function sendCmd (data, options = {}) {
  return request({
    ...options,
    url: '/rustdesk/sendCmd',
    method: 'post',
    data,
  })
}
