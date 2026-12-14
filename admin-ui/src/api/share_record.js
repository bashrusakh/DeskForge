import request from '@/utils/request'
import { historyRangeParams } from '@/utils/historyRange.mjs'

export function list (params) {
  return request({
    url: '/share_record/list',
    params: historyRangeParams(params),
  })
}

export function remove (data) {
  return request({
    url: '/share_record/delete',
    method: 'post',
    data,
  })
}

export function batchDelete (data) {
  return request({
    url: '/share_record/batchDelete',
    method: 'post',
    data,
  })
}
