import request from '@/utils/request'
import { pinia } from '@/store'
import { useAppStore } from '@/store/app'
import { historyRangeParams } from '@/utils/historyRange.mjs'

function serverTimeZone () {
  const serverTime = useAppStore(pinia).setting.serverTime
  return serverTime?.state === 'ready' ? serverTime.zone : null
}

export function list (params) {
  let query
  try {
    query = historyRangeParams(params, serverTimeZone())
  } catch (error) {
    return Promise.reject(error)
  }
  return request({
    url: '/share_record/list',
    params: query,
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
