import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createClockTicker } from '../src/composables/clockTicker.ts'
import { sessionExpiry } from '../src/utils/sessionExpiry.ts'
import { shareExpiry } from '../src/utils/shareExpiry.ts'
import { shareDurationParts, formatShareDuration, formatShareDurationSeconds } from '../src/utils/shareDuration.ts'

test('one ticker transitions both expiry kinds and stops when inactive', () => {
  let now = 1700000000000
  let callback, starts = 0, stops = 0
  const published = []
  const ticker = createClockTicker(value => published.push(value), 1000, {
    now: () => now,
    schedule: fn => { starts++; callback = fn; return 0 },
    cancel: id => { assert.equal(id, 0); stops++ },
  })
  const share = { expire: 3600, expires_at: 1700000000 }
  ticker.start()
  ticker.start()
  assert.equal(starts, 1)
  assert.equal(sessionExpiry(1700000000, published.at(-1)).kind, 'current')
  assert.equal(shareExpiry(share, published.at(-1)).kind, 'active')
  now += 1000
  callback()
  assert.equal(sessionExpiry(1700000000, published.at(-1)).kind, 'expired')
  assert.equal(shareExpiry(share, published.at(-1)).kind, 'expired')
  ticker.stop()
  ticker.stop()
  assert.equal(stops, 1)
  now += 30000
  ticker.start()
  assert.equal(published.at(-1), now)
  assert.equal(starts, 2)
  ticker.stop()
})

test('default clock invokes browser timers with the global receiver', () => {
  const originalSetInterval = globalThis.setInterval
  const originalClearInterval = globalThis.clearInterval
  const calls = []
  let timerCallback
  try {
    globalThis.setInterval = function (callback, ms) {
      if (this !== globalThis) throw new TypeError('Illegal invocation')
      timerCallback = callback
      calls.push(['schedule', ms])
      return 17
    }
    globalThis.clearInterval = function (id) {
      if (this !== globalThis) throw new TypeError('Illegal invocation')
      calls.push(['cancel', id])
    }
    const published = []
    const before = Date.now()
    const ticker = createClockTicker(value => published.push(value))
    ticker.start()
    assert.equal(published.length, 1)
    assert.ok(published[0] >= before && published[0] <= Date.now())
    assert.deepEqual(calls, [['schedule', 1000]])
    timerCallback()
    assert.equal(published.length, 2)
    ticker.stop()
    assert.deepEqual(calls, [['schedule', 1000], ['cancel', 17]])
  } finally {
    globalThis.setInterval = originalSetInterval
    globalThis.clearInterval = originalClearInterval
  }
})

test('duration formatting preserves all nonzero units and rejects invalid values', () => {
  assert.deepEqual(shareDurationParts(90061), [
    { unit: 'day', value: 1 }, { unit: 'hour', value: 1 },
    { unit: 'minute', value: 1 }, { unit: 'second', value: 1 },
  ])
  assert.deepEqual(shareDurationParts(2592000), [{ unit: 'day', value: 30 }])
  for (const value of [0, -1, null, '60', NaN, 1.1, 9223372037]) assert.equal(shareDurationParts(value), null)
  for (const locale of ['en', 'ru', 'zh-CN']) {
    assert.equal(typeof formatShareDuration(90061, locale), 'string')
    assert.ok(formatShareDuration(2592000, locale).includes('30'))
  }
})

test('expiry views depend on the reactive clock and lifecycle stops hidden timers', () => {
  const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
  assert.match(src('views/user/token.vue'), /sessionExpiry\(row.expired_at, now.value\)/)
  assert.match(src('views/user/token.vue'), /prop: 'expired_at'[^\n]*minWidth: 200/)
  assert.match(src('views/share_record/index.ts'), /useDisplayTime\(\)/)
  assert.match(src('views/share_record/index.ts'), /shareExpiry\(row, now\.value, \{[\s\S]*?timeZone: display\.timeZone\.value/)
  for (const path of ['views/share_record/index.vue', 'views/my/share_record/index.vue']) {
    assert.match(src(path), /T\(expiryStatusKey\(row\)\)/)
    assert.match(src(path), /durationLabel\(row\)/)
  }
  const clock = src('composables/useReactiveNow.ts')
  assert.match(clock, /onDeactivated\(deactivate\)/)
  assert.match(clock, /onBeforeUnmount\(deactivate\)/)
  assert.match(clock, /!document.hidden/)
  assert.doesNotMatch(clock, /getList|fetch\(/)
})

test('invalid persisted locale cannot crash duration cells and detail retains exact seconds', () => {
  assert.equal(formatShareDuration(61, 'invalid_locale'), formatShareDuration(61, 'en'))
  assert.equal(formatShareDurationSeconds(61, 'invalid_locale'), '61 seconds')
  assert.equal(formatShareDurationSeconds(9223372037, 'en'), undefined)
})
