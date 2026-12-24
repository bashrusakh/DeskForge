// Date-picker values always use the browser-local time zone regardless of the
// manual display time-zone preference; send unambiguous UTC instants.
export function historyRangeParams<T extends object> (
  query: T,
): Omit<T, 'createdRange'> & { created_from?: string; created_to?: string } {
  const { createdRange, ...params } = query as T & { createdRange?: unknown }
  if (createdRange == null || (Array.isArray(createdRange) && createdRange.length === 0)) return params
  if (!Array.isArray(createdRange) || createdRange.length !== 2 ||
      createdRange.some(value => value == null || value === '')) throw new Error('Invalid history range')
  const [from, to] = createdRange.map(value => new Date(value))
  if (!Number.isFinite(from.getTime()) || !Number.isFinite(to.getTime()) || from >= to) {
    throw new Error('Invalid history range')
  }
  return { ...params, created_from: from.toISOString(), created_to: to.toISOString() }
}

export function historyRangeField (T: (key: string) => string) {
  return {
    key: 'createdRange',
    get label() { return T('HistoryCreatedRange') },
    component: 'el-date-picker',
    span: 2,
    props: {
      type: 'datetimerange',
      get startPlaceholder() { return T('HistoryRangeFrom') },
      get endPlaceholder() { return T('HistoryRangeTo') },
    },
  }
}
