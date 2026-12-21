import test from 'node:test'
import assert from 'node:assert/strict'
import {
  MAX_RECONNECT_ATTEMPTS,
  RECONNECT_BASE_DELAY_MS,
  ReconnectBudget,
  reconnectDelay,
} from '../../api/resources/web/js/src/reconnect-budget.ts'

test('the reconnect budget is small and backs off exponentially', () => {
  assert.equal(MAX_RECONNECT_ATTEMPTS, 3)
  assert.equal(RECONNECT_BASE_DELAY_MS, 1000)
  assert.deepEqual([1, 2, 3, 4].map(reconnectDelay), [1000, 2000, 4000, 8000])
  // A defensive clamp for callers that pass an already elapsed attempt.
  assert.equal(reconnectDelay(0), 1000)
})

test('each scheduled retry waits its own backoff delay and runs once', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const budget = new ReconnectBudget()
  const runs = []
  assert.equal(budget.schedule(() => runs.push(1)), true)
  assert.equal(budget.pending, true)
  assert.equal(budget.attempts, 1)
  t.mock.timers.tick(999)
  assert.deepEqual(runs, [])
  t.mock.timers.tick(1)
  assert.deepEqual(runs, [1])
  assert.equal(budget.pending, false)

  assert.equal(budget.schedule(() => runs.push(2)), true)
  t.mock.timers.tick(1999)
  assert.deepEqual(runs, [1])
  t.mock.timers.tick(1)
  assert.deepEqual(runs, [1, 2])
})

test('the budget is exhausted after the maximum number of retries', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const budget = new ReconnectBudget()
  let runs = 0
  for (let attempt = 1; attempt <= MAX_RECONNECT_ATTEMPTS; attempt++) {
    assert.equal(budget.schedule(() => runs++), true, 'retry ' + attempt)
    t.mock.timers.tick(reconnectDelay(attempt))
    assert.equal(runs, attempt)
  }
  assert.equal(budget.exhausted, true)
  assert.equal(budget.schedule(() => runs++), false, 'no retry beyond the bound')
  t.mock.timers.tick(100_000)
  assert.equal(runs, MAX_RECONNECT_ATTEMPTS)
})

test('a terminal failure blocks further retries and cancels a pending one', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const budget = new ReconnectBudget()
  let runs = 0
  budget.schedule(() => runs++)
  budget.block()
  assert.equal(budget.blocked, true)
  assert.equal(budget.pending, false)
  t.mock.timers.tick(100_000)
  assert.equal(runs, 0)
  assert.equal(budget.schedule(() => runs++), false)
  // Only a reset clears a terminal verdict.
  budget.reset()
  assert.equal(budget.blocked, false)
  assert.equal(budget.schedule(() => runs++), true)
})

test('cancel stops a pending retry without refunding the consumed attempt', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const budget = new ReconnectBudget()
  let runs = 0
  budget.schedule(() => runs++)
  budget.cancel()
  assert.equal(budget.pending, false)
  t.mock.timers.tick(100_000)
  assert.equal(runs, 0)
  assert.equal(budget.attempts, 1, 'the cancelled attempt stays consumed')
  budget.schedule(() => runs++)
  t.mock.timers.tick(2000)
  assert.equal(runs, 1, 'the next retry keeps the exponential schedule')
})

test('reset clears attempts, the terminal verdict and a pending retry', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const budget = new ReconnectBudget()
  let runs = 0
  budget.schedule(() => runs++)
  budget.schedule(() => runs++)
  budget.reset()
  assert.equal(budget.attempts, 0)
  assert.equal(budget.exhausted, false)
  assert.equal(budget.pending, false)
  t.mock.timers.tick(100_000)
  assert.equal(runs, 0)
  budget.schedule(() => runs++)
  t.mock.timers.tick(1000)
  assert.equal(runs, 1, 'a fresh budget starts at the base delay')
})
