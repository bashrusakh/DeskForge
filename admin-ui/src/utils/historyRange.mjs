// Date-picker values use the browser timezone; send unambiguous UTC instants.
export function historyRangeParams(query) {
  const { createdRange, ...params } = query
  if (createdRange == null || (Array.isArray(createdRange) && createdRange.length === 0)) return params
  if (!Array.isArray(createdRange) || createdRange.length !== 2 ||
      createdRange.some(value => value == null || value === '')) throw new Error('Invalid history range')
  const [from, to] = createdRange.map(value => new Date(value))
  if (!Number.isFinite(from.getTime()) || !Number.isFinite(to.getTime()) || from >= to) {
    throw new Error('Invalid history range')
  }
  return { ...params, created_from: from.toISOString(), created_to: to.toISOString() }
}

export function historyRangeField(T) {
  return {
    key: 'createdRange',
    get label() { return T('HistoryCreatedRange') },
    component: 'el-date-picker',
    style: 'width: 360px; max-width: 100%',
    props: {
      type: 'datetimerange',
      get startPlaceholder() { return T('HistoryRangeFrom') },
      get endPlaceholder() { return T('HistoryRangeTo') },
    },
  }
}
