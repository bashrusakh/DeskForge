import test from 'node:test'
import assert from 'node:assert/strict'
import { parseDecodePath } from '../src/session/decode-path.ts'

test('keeps every codec the WebCodecs path carries', () => {
  assert.deepEqual(parseDecodePath('webcodecs:av1+vp9'), {
    kind: 'webcodecs',
    codecs: ['av1', 'vp9'],
  })
  assert.deepEqual(parseDecodePath('webcodecs:h264'), { kind: 'webcodecs', codecs: ['h264'] })
})

test('the OGV-only path reports its VP9 fallback', () => {
  assert.deepEqual(parseDecodePath('ogv-vp9'), { kind: 'ogv', codecs: ['vp9'] })
})

test('empty or malformed values degrade to unknown', () => {
  assert.equal(parseDecodePath(''), null)
  assert.equal(parseDecodePath(null), null)
  assert.equal(parseDecodePath(undefined), null)
  assert.equal(parseDecodePath('webcodecs:'), null)
})
