import test from 'node:test'
import assert from 'node:assert/strict'
import { jsonToCsv, parseCsvRows } from '../src/utils/csv.mjs'

test('empty data produces an empty blob instead of accessing an undefined row', () => {
  assert.equal(jsonToCsv([]).size, 0)
})

test('UTF-8 BOM, CRLF and comma-delimited quoted records round trip', async () => {
  const blob = jsonToCsv([{ id: '00123', alias: 'Рабочий, "ПК"', note: 'first\nsecond', platform: ' 中文 ' }])
  const bytes = new Uint8Array(await blob.arrayBuffer())
  assert.deepEqual([...bytes.slice(0,3)], [239,187,191])
  const text = new TextDecoder('utf-8', { ignoreBOM: true }).decode(bytes)
  assert.ok(text.includes('\r\n'))
  assert.deepEqual(parseCsvRows(text), [
    ['id','alias','note','platform'], ['00123','Рабочий, "ПК"','first\nsecond',' 中文 '],
  ])
})

test('BOM inside quoted values is not stripped', () => {
  assert.deepEqual(parseCsvRows('\uFEFFid,alias\r\n1,"\uFEFFvalue"\r\n'), [['id','alias'],['1','\uFEFFvalue']])
})
