import request from '@/utils/request'

export function list (params, options = {}) {
  return request({
    url: '/peer/list',
    params,
    ...options,
  })
}

export function detail (id) {
  return request({
    url: `/peer/detail/${id}`,
  })
}

export function update (data) {
  return request({
    url: '/peer/update',
    method: 'post',
    data,
  })
}

export function remove (data) {
  return request({
    url: '/peer/delete',
    method: 'post',
    data,
  })
}

export function batchRemove (data) {
  return request({
    url: '/peer/batchDelete',
    method: 'post',
    data,
  })
}

export function setStatus (data) {
  return request({
    url: '/peer/status',
    method: 'post',
    data,
  })
}

export function assign (data) {
  return request({
    url: '/peer/assign',
    method: 'post',
    data,
  })
}

export function importPeers (data) {
  return request({
    url: '/peer/import',
    method: 'post',
    data,
  })
}

export function simpleData (data) {
  return request({
    url: '/peer/simpleData',
    method: 'post',
    data,
  })
}
