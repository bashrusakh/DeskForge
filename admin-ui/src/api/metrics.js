import request from '@/utils/request'

// Admin-only observability snapshot: API protection counters, database pool
// state and the parsed HBBS/HBBR metrics documents. The Prometheus text form
// is intentionally not consumed by the admin UI.
export function metrics () {
  return request({
    url: '/metrics',
    method: 'get',
    skipErrorMessage: true,
    useServerErrorMessage: true,
  })
}
