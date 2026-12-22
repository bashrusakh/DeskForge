import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import {
  HistoryRangeError,
  isHistoryRangeError,
  historyRangeField,
  historyRangeParams,
  validateHistoryRange,
} from '../src/utils/historyRange.mjs'
import { createLatestListLoader } from '../src/utils/serverSort.mjs'
import { formatServerCsvRows } from '../src/utils/serverTime.mjs'

const iso = value => new Date(value).toISOString()

function withBrowserZone (zone, fn) {
  const previous = process.env.TZ
  try {
    process.env.TZ = zone
    return fn()
  } finally {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  }
}

test('range converts dates and explicit instants to UTC without changing paging or other filters', () => {
  const q = { page: 2, user_id: 7, createdRange: [new Date('2026-10-25T01:00:00+02:00'), new Date('2026-10-25T03:00:00+01:00')] }
  assert.deepEqual(historyRangeParams(q), { page: 2, user_id: 7, created_from: '2026-10-24T23:00:00.000Z', created_to: '2026-10-25T02:00:00.000Z' })
  assert.equal(q.createdRange.length, 2)
  assert.deepEqual(
    historyRangeParams({ page: 1, createdRange: ['2026-10-25T01:00:00+02:00', '2026-10-25T03:00:00+01:00'] }),
    { page: 1, created_from: '2026-10-24T23:00:00.000Z', created_to: '2026-10-25T02:00:00.000Z' },
  )
  assert.deepEqual(
    historyRangeParams({ createdRange: [Date.UTC(2026, 0, 10, 9), Date.UTC(2026, 0, 10, 10)] }),
    { created_from: '2026-01-10T09:00:00.000Z', created_to: '2026-01-10T10:00:00.000Z' },
  )
})

test('reset omits range and invalid or reversed range is rejected', () => {
  assert.deepEqual(historyRangeParams({ page: 1, createdRange: null }), { page: 1 })
  assert.deepEqual(historyRangeParams({ createdRange: [] }), {})
  for (const range of [
    ['bad', 'bad'], [null, new Date()], [new Date(2), new Date(1)], [new Date(1), new Date(1)],
    ['2026-01-10', '2026-01-11'], ['2026-01-10T09:00:00', '2026-01-10T10:00:00'], [true, false],
  ]) {
    assert.throws(() => historyRangeParams({ createdRange: range }), /Invalid history range/, JSON.stringify(range))
  }
})

test('naive wall-clock strings convert in the server time zone', () => {
  const cases = [
    ['UTC', ['2026-01-10 09:30', '2026-01-10 11:00:00'], '2026-01-10T09:30:00.000Z', '2026-01-10T11:00:00.000Z'],
    ['Europe/Moscow', ['2026-01-10 12:30:00', '2026-01-10 14:30'], '2026-01-10T09:30:00.000Z', '2026-01-10T11:30:00.000Z'],
    ['America/New_York', ['2026-01-15 07:00', '2026-01-15 08:30:00'], '2026-01-15T12:00:00.000Z', '2026-01-15T13:30:00.000Z'],
    ['America/New_York', ['2026-07-15 07:00', '2026-07-15 08:30'], '2026-07-15T11:00:00.000Z', '2026-07-15T12:30:00.000Z'],
  ]
  for (const [zone, range, from, to] of cases) {
    assert.deepEqual(historyRangeParams({ page: 3, createdRange: range }, zone), {
      page: 3, created_from: from, created_to: to,
    }, `${zone} ${range.join(' .. ')}`)
  }
  assert.deepEqual(
    historyRangeParams({ createdRange: ['2026-01-10 12:00:00', '2026-01-10T11:00:00Z'] }, 'Europe/Moscow'),
    { created_from: '2026-01-10T09:00:00.000Z', created_to: '2026-01-10T11:00:00.000Z' },
  )
})

test('DST gaps fail explicitly and ambiguous wall times select the first instant', () => {
  assert.throws(
    () => historyRangeParams({ createdRange: ['2026-03-08 02:30', '2026-03-08 04:00'] }, 'America/New_York'),
    /Invalid history range: nonexistent local time/,
  )
  const ambiguous = historyRangeParams(
    { createdRange: ['2026-11-01 01:30', '2026-11-01 02:30'] },
    'America/New_York',
  )
  // 01:30 occurs first as EDT (UTC-4); 02:30 is EST (UTC-5).
  assert.equal(ambiguous.created_from, '2026-11-01T05:30:00.000Z')
  assert.equal(ambiguous.created_to, '2026-11-01T07:30:00.000Z')
  assert.throws(
    () => historyRangeParams({ createdRange: ['2026-02-30 09:00', '2026-03-01 09:00'] }, 'UTC'),
    error => error instanceof Error && error.message === 'Invalid history range',
  )
})

test('naive wall-clock range requires a ready server time zone', () => {
  for (const zone of [undefined, null, '', 'Mars/Olympus', '+03:00']) {
    assert.throws(
      () => historyRangeParams({ createdRange: ['2026-01-10 09:00', '2026-01-10 10:00'] }, zone),
      /Invalid history range: server time zone is unavailable/,
      String(zone),
    )
  }
  // Explicit instants stay compatible without a time zone.
  assert.deepEqual(
    historyRangeParams({ createdRange: ['2026-01-10T09:00:00Z', new Date('2026-01-10T10:00:00Z')] }),
    { created_from: '2026-01-10T09:00:00.000Z', created_to: '2026-01-10T10:00:00.000Z' },
  )
})

test('history range preserves other parameters and does not mutate the query', () => {
  const range = ['2026-01-10 12:00:00', '2026-01-10 13:00:00']
  const q = { page: 2, sort_by: 'created_at', createdRange: range }
  const result = historyRangeParams(q, 'Europe/Moscow')
  assert.deepEqual(result, {
    page: 2,
    sort_by: 'created_at',
    created_from: iso(Date.UTC(2026, 0, 10, 9)),
    created_to: iso(Date.UTC(2026, 0, 10, 10)),
  })
  assert.deepEqual(q, { page: 2, sort_by: 'created_at', createdRange: ['2026-01-10 12:00:00', '2026-01-10 13:00:00'] })
  assert.equal('createdRange' in result, false)
})

test('naive range conversion is independent of the browser DST zone', () => {
  for (const browserZone of ['UTC', 'America/New_York', 'Europe/Berlin', 'Asia/Tokyo']) {
    withBrowserZone(browserZone, () => {
      assert.deepEqual(
        historyRangeParams({ createdRange: ['2026-03-08 02:30', '2026-03-08 03:30'] }, 'Europe/Moscow'),
        {
          created_from: '2026-03-07T23:30:00.000Z',
          created_to: '2026-03-08T00:30:00.000Z',
        },
        browserZone,
      )
      assert.throws(
        () => historyRangeParams({ createdRange: ['2026-03-08 02:30', '2026-03-08 04:00'] }, 'America/New_York'),
        error => error instanceof HistoryRangeError && error.code === 'nonexistent',
        browserZone,
      )
      assert.equal(
        historyRangeParams({ createdRange: ['2026-11-01 01:30', '2026-11-01 02:30'] }, 'America/New_York').created_from,
        '2026-11-01T05:30:00.000Z',
        browserZone,
      )
    })
  }
})

test('validateHistoryRange reports localized field error keys for each conversion failure', () => {
  const ok = validateHistoryRange({ page: 1, createdRange: ['2026-01-10 12:00:00', '2026-01-10 13:00:00'] }, 'Europe/Moscow')
  assert.equal(ok.ok, true)
  assert.equal(ok.params.created_from, '2026-01-10T09:00:00.000Z')

  const invalid = validateHistoryRange({ createdRange: ['not a date', '2026-01-10 10:00'] }, 'UTC')
  assert.deepEqual(invalid, { ok: false, code: 'invalid', key: 'HistoryRangeInvalid' })
  const order = validateHistoryRange({ createdRange: ['2026-01-10 11:00', '2026-01-10 10:00'] }, 'UTC')
  assert.deepEqual(order, { ok: false, code: 'order', key: 'HistoryRangeOrder' })
  const nonexistent = validateHistoryRange(
    { createdRange: ['2026-03-08 02:30', '2026-03-08 04:00'] },
    'America/New_York',
  )
  assert.deepEqual(nonexistent, { ok: false, code: 'nonexistent', key: 'HistoryRangeNonexistent' })
  const unsupported = validateHistoryRange({ createdRange: ['2026-01-10 09:00', '2026-01-10 10:00'] }, null)
  assert.deepEqual(unsupported, { ok: false, code: 'unsupported', key: 'HistoryRangeTimezoneUnavailable' })

  for (const [range, zone, code, key] of [
    [['bad', 'bad'], 'UTC', 'invalid', 'HistoryRangeInvalid'],
    [['2026-01-10 11:00', '2026-01-10 10:00'], 'UTC', 'order', 'HistoryRangeOrder'],
    [['2026-03-08 02:30', '2026-03-08 04:00'], 'America/New_York', 'nonexistent', 'HistoryRangeNonexistent'],
    [['2026-01-10 09:00', '2026-01-10 10:00'], null, 'unsupported', 'HistoryRangeTimezoneUnavailable'],
  ]) {
    assert.throws(
      () => historyRangeParams({ createdRange: range }, zone),
      error => error instanceof HistoryRangeError && isHistoryRangeError(error) &&
        error.code === code && error.key === key,
      `${code} ${key}`,
    )
  }
})

test('history range field renders the shared server date-time picker', () => {
  const field = historyRangeField(key => key)
  assert.equal(field.key, 'createdRange')
  assert.equal(field.component, 'ServerDateTimePicker')
  assert.equal(field.span, 2)
  assert.equal(field.style, undefined)
  assert.equal(field.label, 'HistoryCreatedRange')
  assert.equal(field.props.type, 'datetimerange')
  assert.equal(field.props.label, 'HistoryCreatedRange')
  assert.equal(field.props.startPlaceholder, 'HistoryRangeFrom')
  assert.equal(field.props.endPlaceholder, 'HistoryRangeTo')
  assert.equal('format' in field.props, false)
  assert.equal('valueFormat' in field.props, false)
  assert.equal('showNow' in field.props, false)
})

test('history repositories reject a bad range with field feedback before the list loader runs', async () => {
  const source = readFileSync(new URL('../src/views/login/log.js', import.meta.url), 'utf8')
  const script = source
    .replace(/^import[\s\S]*?from ['"][^'"]+['"]\s*$/gm, '')
    .replace(/^export /gm, '')
  const calls = []
  const errors = []
  const downloads = []
  const serverTime = {
    state: { value: 'ready' },
    zone: { value: 'America/New_York' },
    ready: { value: true },
  }
  const context = {
    reactive: value => value,
    ref: value => ({ value }),
    watch: () => {},
    createLatestListLoader,
    validateHistoryRange,
    historyRangeParams,
    isHistoryRangeError,
    formatServerCsvRows,
    admin_fetchPeers: async () => ({ data: { list: [] } }),
    my_fetchPeers: async () => ({ data: { list: [] } }),
    admin_batchDelete: async () => ({ code: 0 }),
    admin_remove: async () => ({ code: 0 }),
    my_batchDelete: async () => ({ code: 0 }),
    my_remove: async () => ({ code: 0 }),
    admin_list: params => {
      calls.push(historyRangeParams(params, serverTime.zone.value))
      return Promise.resolve({ code: 0, data: { list: [], total: 0 } })
    },
    my_list: async () => ({ code: 0, data: { list: [], total: 0 } }),
    ElMessage: {
      error: key => errors.push(key),
      success: () => {},
      warning: () => {},
    },
    ElMessageBox: { confirm: async () => true },
    T: key => key,
    csvResponseRows: response => response?.code === 0 ? response.data.list : null,
    downloadCsvRows: (rows, filename) => downloads.push(filename),
    useBatchRemove: () => ({ confirmAndRemove: async () => {} }),
    useServerTime: () => serverTime,
    serverTimeStateKey: () => 'ServerTimeUnavailable',
  }
  vm.createContext(context)
  vm.runInContext(script + '\n globalThis.repo = useRepositories(\'admin\');', context)
  const repo = context.repo
  repo.listRes.list = [{ id: 99 }]
  repo.listRes.total = 1

  repo.listQuery.createdRange = ['2026-03-08 02:30', '2026-03-08 04:00']
  assert.equal(repo.handlerQuery(), false)
  assert.equal(calls.length, 0)
  assert.equal(repo.rangeError.value, 'HistoryRangeNonexistent')
  assert.equal(repo.listRes.error, false)
  assert.equal(repo.listRes.loading, false)
  assert.deepEqual(repo.listRes.list, [{ id: 99 }])

  assert.equal(await repo.toExport(), false)
  assert.equal(calls.length, 0)
  assert.equal(downloads.length, 0)
  assert.equal(errors.at(-1), 'HistoryRangeNonexistent')
  assert.equal(repo.rangeError.value, 'HistoryRangeNonexistent')

  serverTime.zone.value = 'Europe/Moscow'
  repo.listQuery.createdRange = ['2026-03-08 02:30', '2026-03-08 03:30']
  assert.equal(repo.handlerQuery(), true)
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(calls.length, 1)
  assert.equal(calls[0].created_from, '2026-03-07T23:30:00.000Z')
  assert.equal(calls[0].created_to, '2026-03-08T00:30:00.000Z')
  assert.equal(repo.rangeError.value, '')
  assert.equal(repo.listRes.error, false)
})

test('audit and share history repositories guard every request with the range validation', () => {
  for (const path of [
    'views/audit/reponsitories.js',
    'views/login/log.js',
    'views/share_record/index.js',
  ]) {
    const repo = readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
    assert.match(repo, /import \{[^}]*validateHistoryRange[^}]*\} from '@\/utils\/historyRange\.mjs'/, path)
    assert.match(repo, /const rangeError = ref\(''\)/, path)
    assert.match(repo, /const result = validateHistoryRange\(listQuery, serverTime\.zone\.value\)/, path)
    assert.match(repo, /if \(!result\.ok\) return Promise\.resolve\(\)/, path)
    assert.match(repo, /if \(!result\.ok\) return false/, path)
    assert.match(repo, /rangeError,/, path)
  }
  const audit = readFileSync(new URL('../src/views/audit/reponsitories.js', import.meta.url), 'utf8')
  const login = readFileSync(new URL('../src/views/login/log.js', import.meta.url), 'utf8')
  for (const repo of [audit, login]) {
    assert.match(repo, /if \(!result\.ok\) \{\s*ElMessage\.error\(T\(result\.key\)\)\s*return false/)
    assert.match(repo, /if \(isHistoryRangeError\(error\)\)/)
  }
})
