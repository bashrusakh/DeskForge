import { readFile } from 'node:fs/promises'
import { test } from 'node:test'
import assert from 'node:assert/strict'

// The Vite project uses ESM source without setting package.json type=module.
const source = await readFile(new URL('../src/utils/dashboardState.ts', import.meta.url), 'utf8')
const script = new Bun.Transpiler({ loader: 'ts' }).transformSync(source)
const { knownNumber, probeStatus, probeLabel, featureState, healthLabel } = await import('data:text/javascript;base64,' + Buffer.from(script).toString('base64'))

test('known zero is distinct from absent or malformed data', () => {
  assert.equal(knownNumber(0), 0)
  assert.equal(knownNumber(12.5), 12.5)
  for (const value of [undefined, null, '', '0', false, -1, NaN, Infinity]) assert.equal(knownNumber(value), null)
})

test('probe states distinguish failure from missing measurement', () => {
  assert.equal(probeStatus(true), 'online')
  assert.equal(probeStatus(false), 'offline')
  assert.equal(probeStatus(null), 'unknown')
  assert.equal(probeLabel(undefined), 'DashboardUnknown')
})

test('feature flags are unknown until a valid value is provided', () => {
  for (const value of [true, 1]) assert.equal(featureState(value), 'Available')
  for (const value of [false, 0]) assert.equal(featureState(value), 'NotAvailable')
  for (const value of [null, undefined, '0', '1', 2]) assert.equal(featureState(value), 'DashboardUnknown')
})

test('health labels distinguish reachable, unreachable and unknown', () => {
  assert.equal(healthLabel(true), 'DashboardHealthReachable')
  assert.equal(healthLabel(false), 'DashboardHealthUnreachable')
  for (const value of [null, undefined, 0, 'true']) assert.equal(healthLabel(value), 'DashboardUnknown')
})
