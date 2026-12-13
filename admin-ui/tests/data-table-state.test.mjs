import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

// Exercise the actual table data binding; the error/retry slot only renders
// when Element Plus receives an empty data array.
const source = readFileSync(new URL('../src/components/ui/DataTable.vue', import.meta.url), 'utf8')
const binding = source.match(/<el-table\b[\s\S]*?\s:data="([^"]+)"/)?.[1]

test('failed table refresh hides stale rows so the retry state is visible', () => {
  assert.ok(binding, 'missing table data binding')
  const data = [{ id: 1 }]
  const evaluate = error => vm.runInNewContext(binding, { data, error })
  assert.equal(evaluate(false), data)
  assert.equal(evaluate(true).length, 0)
  assert.match(source, /v-else-if="error" role="alert"/)
  assert.match(source, /\$emit\('retry'\)/)
})
