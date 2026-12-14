import request from '@/utils/request'
import { historyRangeParams } from '@/utils/historyRange.mjs'

export function list (params) {
  return request({
    url: '/login_log/list',
    params: historyRangeParams(params),
  })
}

export function remove (data) {
  return request({
    url: '/login_log/delete',
    method: 'post',
    data,
  })
}

export function batchDelete (data) {
  return request({
    url: '/login_log/batchDelete',
    method: 'post',
    data,
  })
}
