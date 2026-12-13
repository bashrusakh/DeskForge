import test from 'node:test'
import assert from 'node:assert/strict'
import { countActiveFilters, resetDeclaredFilters } from '../src/components/ui/filterState.mjs'

test('filter state ignores pagination, sort and fixed scope', () => {
  const query = { page: 3, page_size: 20, sort_by: 'name', owner: 7, name: '', status: null }
  const fields = [{ key: 'name' }, { key: 'status' }]
  assert.equal(countActiveFilters(query, fields), 0)
  query.name = 'Alice'
  query.status = 0
  assert.equal(countActiveFilters(query, fields), 2)
  resetDeclaredFilters(query, fields)
  assert.deepEqual(query, { page: 3, page_size: 20, sort_by: 'name', owner: 7, name: null, status: null })
})

test('false and zero are active; empty arrays are not; explicit reset values are retained', () => {
  const fields = [{ key: 'enabled' }, { key: 'group', resetValue: '' }, { key: 'tags', resetValue: [] }]
  const query = { enabled: false, group: 0, tags: [] }
  assert.equal(countActiveFilters(query, fields), 2)
  resetDeclaredFilters(query, fields)
  assert.deepEqual(query, { enabled: null, group: '', tags: [] })
})
