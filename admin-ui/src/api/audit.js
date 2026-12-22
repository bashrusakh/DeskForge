import request from '@/utils/request'
import { pinia } from '@/store'
import { useAppStore } from '@/store/app'
import { historyRangeParams } from '@/utils/historyRange.mjs'

function serverTimeZone () {
  const serverTime = useAppStore(pinia).setting.serverTime
  return serverTime?.state === 'ready' ? serverTime.zone : null
}

function historyRequest (url, params) {
  let query
  try {
    query = historyRangeParams(params, serverTimeZone())
  } catch (error) {
    return Promise.reject(error)
  }
  return request({ url, params: query })
}

export function list (params) {
  return historyRequest('/audit_conn/list', params)
}

export function remove (data) {
  return request({
    url: '/audit_conn/delete',
    method: 'post',
    data,
  })
}

export function batchDelete (data) {
  return request({
    url: '/audit_conn/batchDelete',
    method: 'post',
    data,
  })
}

export function fileList (params) {
  return historyRequest('/audit_file/list', params)
}

export function fileRemove (data) {
  return request({
    url: '/audit_file/delete',
    method: 'post',
    data,
  })
}

export function fileBatchDelete (data) {
  return request({
    url: '/audit_file/batchDelete',
    method: 'post',
    data,
  })
}
